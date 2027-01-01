package mcpserver_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	mcpserver "github.com/fakhrulfaiz/agent-memory/internal/mcp"
	"github.com/fakhrulfaiz/agent-memory/internal/retrieval"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func TestMCPToolsEndToEnd(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "mcp.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	srv := mcpserver.NewServer(db, retrieval.NewEngine(db))
	serverTransport, clientTransport := mcp.NewInMemoryTransports()

	serverSession, err := srv.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer serverSession.Close()

	client := mcp.NewClient(&mcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	clientSession, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer clientSession.Close()

	// 1. Verify all compact tools are registered.
	listed, err := clientSession.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
	}
	for _, want := range []string{"remember", "recall", "forget", "block_get", "block_set", "graph_link", "graph_query", "ingest_episode"} {
		if !names[want] {
			t.Fatalf("expected MCP tool %q to be registered, got %v", want, names)
		}
	}

	// 2. Call remember
	res, err := clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "remember",
		Arguments: map[string]any{
			"content":   "Alice uses Go for memcore",
			"namespace": "default",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("remember failed: err=%v res=%+v", err, res)
	}
	var remOut struct {
		ID string `json:"id"`
	}
	raw, _ := json.Marshal(res.StructuredContent)
	_ = json.Unmarshal(raw, &remOut)
	if remOut.ID == "" {
		t.Fatalf("expected memory ID from remember, got %+v", res.StructuredContent)
	}

	// 3. Call block_set & block_get
	res, err = clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "block_set",
		Arguments: map[string]any{
			"label":   "user_profile",
			"content": "Building memcore in Go",
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("block_set failed: err=%v res=%+v", err, res)
	}

	res, err = clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "block_get",
		Arguments: map[string]any{"label": "user_profile"},
	})
	if err != nil || res.IsError {
		t.Fatalf("block_get failed: err=%v res=%+v", err, res)
	}

	// 4. Call graph_link & graph_query
	res, err = clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name: "graph_link",
		Arguments: map[string]any{
			"source":           "Alice",
			"relation":         "builds",
			"target":           "memcore",
			"source_memory_id": remOut.ID,
		},
	})
	if err != nil || res.IsError {
		t.Fatalf("graph_link failed: err=%v res=%+v", err, res)
	}

	res, err = clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "graph_query",
		Arguments: map[string]any{"namespace": "default"},
	})
	if err != nil || res.IsError {
		t.Fatalf("graph_query failed: err=%v res=%+v", err, res)
	}

	// 5. Call recall
	res, err = clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "recall",
		Arguments: map[string]any{"query": "Alice"},
	})
	if err != nil || res.IsError {
		t.Fatalf("recall failed: err=%v res=%+v", err, res)
	}

	// 6. Call forget
	res, err = clientSession.CallTool(ctx, &mcp.CallToolParams{
		Name:      "forget",
		Arguments: map[string]any{"id": remOut.ID},
	})
	if err != nil || res.IsError {
		t.Fatalf("forget failed: err=%v res=%+v", err, res)
	}
}
