package playground_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/playground"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

type scriptedToolLLM struct {
	step int
}

func (s *scriptedToolLLM) Info() llm.Info { return llm.Info{Provider: "stub", Model: "scripted"} }
func (s *scriptedToolLLM) CompleteJSON(_ context.Context, _, _ string) (string, error) {
	return "{}", nil
}
func (s *scriptedToolLLM) ChatWithTools(_ context.Context, msgs []llm.ChatMessage, _ []llm.ToolDef) (llm.ChatMessage, error) {
	s.step++
	switch s.step {
	case 1:
		return llm.ChatMessage{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{
				{ID: "c1", Name: "remember", Arguments: `{"content":"Alice moved to Tokyo","type":"semantic","importance":0.9}`},
				{ID: "c2", Name: "graph_link", Arguments: `{"source":"Alice","relation":"lives_in","target":"Tokyo"}`},
			},
		}, nil
	default:
		return llm.ChatMessage{
			Role:    "assistant",
			Content: "Got it — I saved that Alice moved to Tokyo and updated the knowledge graph.",
		}, nil
	}
}

func TestPlaygroundAgentToolLoopAndWorkingBlocks(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "play.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	scope := domain.Scope{Namespace: "default"}
	_, _ = db.SetBlock(ctx, scope, "user_profile", "Prefers concise replies", 0, 0)

	agent := playground.NewAgent(db, retrieval.NewEngine(db), nil, nil)
	res, err := agent.Run(ctx, &scriptedToolLLM{}, scope, []llm.ChatMessage{
		{Role: "user", Content: "Alice moved to Tokyo today"},
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(res.BlocksInjected) != 1 || res.BlocksInjected[0].Label != "user_profile" {
		t.Fatalf("expected user_profile block injected, got %+v", res.BlocksInjected)
	}
	if len(res.Trace) != 2 || res.Trace[0].Tool != "remember" || res.Trace[1].Tool != "graph_link" {
		t.Fatalf("expected remember + graph_link trace, got %+v", res.Trace)
	}
	if !strings.Contains(res.Reply, "Tokyo") {
		t.Fatalf("unexpected reply: %q", res.Reply)
	}

	mems, _ := db.ListMemories(ctx, domain.MemoryFilter{Scope: scope})
	if len(mems) != 1 || !strings.Contains(mems[0].Content, "Tokyo") {
		t.Fatalf("expected Tokyo memory saved, got %+v", mems)
	}
}
