// Package mcpserver exposes memdock's compact, token-efficient MCP tool surface using the official Go MCP SDK.
package mcpserver

import (
	"context"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/kb"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
)

func clipText(s string, maxChars int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= maxChars {
		return string(r)
	}
	return string(r[:maxChars]) + "…"
}

// NewServer constructs an MCP server with memdock's compact tools registered.
// Pass an optional pipeline.Worker via NewServerWithWorker to enable async embedding on writes.
func NewServer(store domain.Store, engine *retrieval.Engine) *mcp.Server {
	return NewServerWithWorker(store, engine, nil)
}

// NewServerWithWorker constructs an MCP server wired to an optional async embedding worker.
func NewServerWithWorker(store domain.Store, engine *retrieval.Engine, worker *pipeline.Worker) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{
		Name:    "memdock",
		Version: "0.1.0",
	}, nil)

	// 1. remember
	type rememberIn struct {
		Content      string         `json:"content" jsonschema:"Memory text"`
		Type         string         `json:"type,omitempty" jsonschema:"semantic|episodic|procedural"`
		Namespace    string         `json:"namespace,omitempty" jsonschema:"Namespace"`
		User         string         `json:"user,omitempty" jsonschema:"User scope"`
		Project      string         `json:"project,omitempty" jsonschema:"Project scope"`
		Agent        string         `json:"agent,omitempty" jsonschema:"Agent scope"`
		Run          string         `json:"run,omitempty" jsonschema:"Run scope"`
		Categories   []string       `json:"categories,omitempty" jsonschema:"Tags"`
		Metadata     map[string]any `json:"metadata,omitempty" jsonschema:"Metadata"`
		Immutable    bool           `json:"immutable,omitempty" jsonschema:"Lock memory"`
		Importance   float64        `json:"importance,omitempty" jsonschema:"0.1-1.0"`
		SupersedesID string         `json:"supersedes_id,omitempty" jsonschema:"Old memory ID to replace"`
	}
	type rememberOut struct {
		ID           string `json:"id"`
		Deduplicated bool   `json:"deduplicated,omitempty"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "remember",
		Description: "Save a fact, event, or rule.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in rememberIn) (*mcp.CallToolResult, rememberOut, error) {
		mem, dedup, err := store.AddMemory(ctx, domain.Memory{
			Scope: domain.Scope{
				Namespace: in.Namespace,
				User:      in.User,
				Project:   in.Project,
				Agent:     in.Agent,
				Run:       in.Run,
			},
			Type:       domain.MemoryType(in.Type),
			Content:    in.Content,
			Categories: in.Categories,
			Metadata:   in.Metadata,
			Immutable:  in.Immutable,
			Importance: in.Importance,
		}, in.SupersedesID)
		if err != nil {
			return nil, rememberOut{}, err
		}
		if !dedup && worker != nil {
			worker.EnqueueEmbed(mem)
			if in.SupersedesID != "" {
				worker.EnqueueDelete(in.SupersedesID)
			}
		}
		return nil, rememberOut{ID: mem.ID, Deduplicated: dedup}, nil
	})

	// 2. recall (compact token-saving output)
	type recallIn struct {
		Query     string         `json:"query" jsonschema:"Search query"`
		Namespace string         `json:"namespace,omitempty" jsonschema:"Namespace"`
		User      string         `json:"user,omitempty" jsonschema:"User scope"`
		Project   string         `json:"project,omitempty" jsonschema:"Project scope"`
		Agent     string         `json:"agent,omitempty" jsonschema:"Agent scope"`
		Run       string         `json:"run,omitempty" jsonschema:"Run scope"`
		Type      string         `json:"type,omitempty" jsonschema:"semantic|episodic|procedural"`
		Category  string         `json:"category,omitempty" jsonschema:"Tag filter"`
		Filters   map[string]any `json:"filters,omitempty" jsonschema:"Metadata filter"`
		MinScore  float64        `json:"min_score,omitempty" jsonschema:"Min score"`
		AsOf      string         `json:"as_of,omitempty" jsonschema:"RFC3339 time-travel"`
		Limit     int            `json:"limit,omitempty" jsonschema:"Max hits (default 5)"`
	}
	type compactHit struct {
		ID         string   `json:"id"`
		Type       string   `json:"type"`
		Content    string   `json:"content"`
		Categories []string `json:"categories,omitempty"`
		Score      float64  `json:"score"`
	}
	type recallOut struct {
		Results []compactHit `json:"results"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "recall",
		Description: "Search relevant memories.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in recallIn) (*mcp.CallToolResult, recallOut, error) {
		var asOf *time.Time
		if in.AsOf != "" {
			t, err := time.Parse(time.RFC3339, in.AsOf)
			if err != nil {
				return nil, recallOut{}, fmt.Errorf("invalid as_of RFC3339 timestamp: %w", err)
			}
			asOf = &t
		}
		limit := in.Limit
		if limit <= 0 {
			limit = 5
		}
		results, err := engine.Recall(ctx, domain.RecallQuery{
			Query: in.Query,
			Scope: domain.Scope{
				Namespace: in.Namespace,
				User:      in.User,
				Project:   in.Project,
				Agent:     in.Agent,
				Run:       in.Run,
			},
			Type:      domain.MemoryType(in.Type),
			Category:  in.Category,
			Filters:   in.Filters,
			MinScore:  in.MinScore,
			AsOf:      asOf,
			Limit:     limit,
			Reinforce: true,
		})
		if err != nil {
			return nil, recallOut{}, err
		}
		out := make([]compactHit, 0, len(results))
		for _, r := range results {
			out = append(out, compactHit{
				ID:         r.Memory.ID,
				Type:       string(r.Memory.Type),
				Content:    clipText(r.Memory.Content, 500),
				Categories: r.Memory.Categories,
				Score:      math.Round(r.Score.FinalScore*1000) / 1000,
			})
		}
		return nil, recallOut{Results: out}, nil
	})

	// 3. forget
	type forgetIn struct {
		ID    string `json:"id" jsonschema:"Memory ID"`
		Actor string `json:"actor,omitempty" jsonschema:"Actor"`
	}
	type forgetOut struct {
		Forgotten string `json:"forgotten"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "forget",
		Description: "Expire a memory by ID.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in forgetIn) (*mcp.CallToolResult, forgetOut, error) {
		if err := store.ForgetMemory(ctx, in.ID, in.Actor); err != nil {
			return nil, forgetOut{}, err
		}
		if worker != nil {
			worker.EnqueueDelete(in.ID)
		}
		return nil, forgetOut{Forgotten: in.ID}, nil
	})

	// 4. block_get
	type blockGetIn struct {
		Label     string `json:"label,omitempty" jsonschema:"Block label (empty = list all)"`
		Namespace string `json:"namespace,omitempty" jsonschema:"Namespace"`
		User      string `json:"user,omitempty" jsonschema:"User scope"`
		Project   string `json:"project,omitempty" jsonschema:"Project scope"`
		Agent     string `json:"agent,omitempty" jsonschema:"Agent scope"`
		Run       string `json:"run,omitempty" jsonschema:"Run scope"`
	}
	type compactBlock struct {
		Label   string `json:"label"`
		Content string `json:"content"`
		Version int    `json:"version"`
	}
	type blockGetOut struct {
		Blocks []compactBlock `json:"blocks"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "block_get",
		Description: "Read pinned working blocks.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in blockGetIn) (*mcp.CallToolResult, blockGetOut, error) {
		scope := domain.Scope{Namespace: in.Namespace, User: in.User, Project: in.Project, Agent: in.Agent, Run: in.Run}
		if in.Label != "" {
			b, err := store.GetBlock(ctx, scope, in.Label)
			if err != nil {
				return nil, blockGetOut{}, err
			}
			return nil, blockGetOut{Blocks: []compactBlock{{Label: b.Label, Content: b.Content, Version: b.Version}}}, nil
		}
		blocks, err := store.ListBlocks(ctx, scope)
		if err != nil {
			return nil, blockGetOut{}, err
		}
		out := make([]compactBlock, 0, len(blocks))
		for _, b := range blocks {
			out = append(out, compactBlock{Label: b.Label, Content: b.Content, Version: b.Version})
		}
		return nil, blockGetOut{Blocks: out}, nil
	})

	// 5. block_set
	type blockSetIn struct {
		Label           string `json:"label" jsonschema:"Block label"`
		Content         string `json:"content" jsonschema:"Block content"`
		Namespace       string `json:"namespace,omitempty" jsonschema:"Namespace"`
		User            string `json:"user,omitempty" jsonschema:"User scope"`
		Project         string `json:"project,omitempty" jsonschema:"Project scope"`
		Agent           string `json:"agent,omitempty" jsonschema:"Agent scope"`
		Run             string `json:"run,omitempty" jsonschema:"Run scope"`
		MaxChars        int    `json:"max_chars,omitempty" jsonschema:"Char cap"`
		ExpectedVersion int    `json:"expected_version,omitempty" jsonschema:"Version check"`
	}
	type blockSetOut struct {
		Label   string `json:"label"`
		Version int    `json:"version"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "block_set",
		Description: "Set a pinned working block.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in blockSetIn) (*mcp.CallToolResult, blockSetOut, error) {
		scope := domain.Scope{Namespace: in.Namespace, User: in.User, Project: in.Project, Agent: in.Agent, Run: in.Run}
		b, err := store.SetBlock(ctx, scope, in.Label, in.Content, in.MaxChars, in.ExpectedVersion)
		if err != nil {
			return nil, blockSetOut{}, err
		}
		return nil, blockSetOut{Label: b.Label, Version: b.Version}, nil
	})

	// 6. graph_link
	type graphLinkIn struct {
		Namespace      string  `json:"namespace,omitempty" jsonschema:"Namespace"`
		Source         string  `json:"source" jsonschema:"Source entity"`
		SourceType     string  `json:"source_type,omitempty" jsonschema:"Entity type"`
		Relation       string  `json:"relation" jsonschema:"Relation label"`
		Target         string  `json:"target" jsonschema:"Target entity"`
		TargetType     string  `json:"target_type,omitempty" jsonschema:"Entity type"`
		FactText       string  `json:"fact_text,omitempty" jsonschema:"Short fact"`
		SourceMemoryID string  `json:"source_memory_id,omitempty" jsonschema:"Backing memory ID"`
		Weight         float64 `json:"weight,omitempty" jsonschema:"Edge weight"`
	}
	type graphLinkOut struct {
		EdgeID string `json:"edge_id"`
		Link   string `json:"link"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "graph_link",
		Description: "Link two graph entities.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in graphLinkIn) (*mcp.CallToolResult, graphLinkOut, error) {
		if strings.TrimSpace(in.Source) == "" || strings.TrimSpace(in.Target) == "" || strings.TrimSpace(in.Relation) == "" {
			return nil, graphLinkOut{}, fmt.Errorf("%w: source, target, and relation are required", domain.ErrInvalidInput)
		}
		ns := in.Namespace
		if ns == "" {
			ns = "default"
		}
		src, err := store.UpsertEntity(ctx, domain.Entity{Namespace: ns, Name: in.Source, Type: in.SourceType})
		if err != nil {
			return nil, graphLinkOut{}, err
		}
		dst, err := store.UpsertEntity(ctx, domain.Entity{Namespace: ns, Name: in.Target, Type: in.TargetType})
		if err != nil {
			return nil, graphLinkOut{}, err
		}
		ed, err := store.AddEdge(ctx, domain.Edge{
			Namespace:      ns,
			SourceEntityID: src.ID,
			TargetEntityID: dst.ID,
			Relation:       in.Relation,
			FactText:       in.FactText,
			SourceMemoryID: in.SourceMemoryID,
			Weight:         in.Weight,
		})
		if err != nil {
			return nil, graphLinkOut{}, err
		}
		return nil, graphLinkOut{EdgeID: ed.ID, Link: fmt.Sprintf("%s -[%s]-> %s", src.Name, ed.Relation, dst.Name)}, nil
	})

	// 7. graph_query (compact resolved edge list)
	type graphQueryIn struct {
		Namespace string `json:"namespace,omitempty" jsonschema:"Namespace"`
		AsOf      string `json:"as_of,omitempty" jsonschema:"RFC3339 snapshot"`
	}
	type compactEdge struct {
		ID       string `json:"id"`
		Source   string `json:"source"`
		Relation string `json:"relation"`
		Target   string `json:"target"`
		Fact     string `json:"fact,omitempty"`
	}
	type graphQueryOut struct {
		Edges []compactEdge `json:"edges"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "graph_query",
		Description: "List active graph edges.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in graphQueryIn) (*mcp.CallToolResult, graphQueryOut, error) {
		var asOf *time.Time
		if in.AsOf != "" {
			t, err := time.Parse(time.RFC3339, in.AsOf)
			if err != nil {
				return nil, graphQueryOut{}, fmt.Errorf("invalid as_of RFC3339 timestamp: %w", err)
			}
			asOf = &t
		}
		entities, edges, err := store.QueryGraph(ctx, in.Namespace, asOf)
		if err != nil {
			return nil, graphQueryOut{}, err
		}
		names := make(map[string]string, len(entities))
		for _, e := range entities {
			names[e.ID] = e.Name
		}
		out := make([]compactEdge, 0, len(edges))
		for _, ed := range edges {
			out = append(out, compactEdge{
				ID:       ed.ID,
				Source:   names[ed.SourceEntityID],
				Relation: ed.Relation,
				Target:   names[ed.TargetEntityID],
				Fact:     clipText(ed.FactText, 200),
			})
		}
		return nil, graphQueryOut{Edges: out}, nil
	})

	// 8. ingest_episode
	type ingestIn struct {
		Transcript string `json:"transcript" jsonschema:"Episode text"`
		Namespace  string `json:"namespace,omitempty" jsonschema:"Namespace"`
		User       string `json:"user,omitempty" jsonschema:"User scope"`
		Project    string `json:"project,omitempty" jsonschema:"Project scope"`
		Agent      string `json:"agent,omitempty" jsonschema:"Agent scope"`
		Run        string `json:"run,omitempty" jsonschema:"Run scope"`
		SourceRef  string `json:"source_ref,omitempty" jsonschema:"Session ref"`
	}
	type ingestOut struct {
		MemoryID string `json:"memory_id"`
		Mode     string `json:"mode"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "ingest_episode",
		Description: "Ingest raw episode transcript.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in ingestIn) (*mcp.CallToolResult, ingestOut, error) {
		mem, dedup, err := store.AddMemory(ctx, domain.Memory{
			Scope:      domain.Scope{Namespace: in.Namespace, User: in.User, Project: in.Project, Agent: in.Agent, Run: in.Run},
			Type:       domain.MemoryEpisodic,
			Content:    in.Transcript,
			SourceType: "transcript",
			SourceRef:  in.SourceRef,
		}, "")
		if err != nil {
			return nil, ingestOut{}, err
		}
		mode := "tier0_stored"
		if !dedup && worker != nil {
			worker.EnqueueEmbed(mem)
			if worker.LLMEnabled() {
				worker.EnqueueExtract(mem)
				mode = "tier2_queued"
			}
		}
		return nil, ingestOut{MemoryID: mem.ID, Mode: mode}, nil
	})

	// 9. kb_search (compact snippets, default limit 5)
	type kbSearchIn struct {
		Query     string `json:"query" jsonschema:"Search query"`
		Namespace string `json:"namespace,omitempty" jsonschema:"Namespace"`
		Limit     int    `json:"limit,omitempty" jsonschema:"Max hits (default 5)"`
	}
	type compactKBHit struct {
		Path    string  `json:"path"`
		Heading string  `json:"heading,omitempty"`
		Text    string  `json:"text"`
		Score   float64 `json:"score"`
	}
	type kbSearchOut struct {
		Hits []compactKBHit `json:"hits"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_search",
		Description: "Search indexed local docs.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in kbSearchIn) (*mcp.CallToolResult, kbSearchOut, error) {
		limit := in.Limit
		if limit <= 0 {
			limit = 5
		}
		hits, err := kb.NewIndexer(store).Search(ctx, in.Namespace, in.Query, limit)
		if err != nil {
			return nil, kbSearchOut{}, err
		}
		out := make([]compactKBHit, 0, len(hits))
		for _, h := range hits {
			out = append(out, compactKBHit{
				Path:    h.SourcePath,
				Heading: h.Heading,
				Text:    clipText(h.Text, 600),
				Score:   math.Round(h.Score*1000) / 1000,
			})
		}
		return nil, kbSearchOut{Hits: out}, nil
	})

	// 10. update_memory
	type updateMemoryIn struct {
		ID         string         `json:"id" jsonschema:"Memory ID"`
		Content    string         `json:"content,omitempty" jsonschema:"Updated text"`
		Categories []string       `json:"categories,omitempty" jsonschema:"Tags"`
		Metadata   map[string]any `json:"metadata,omitempty" jsonschema:"Metadata"`
		Actor      string         `json:"actor,omitempty" jsonschema:"Actor"`
	}
	type updateMemoryOut struct {
		ID      string `json:"id"`
		Content string `json:"content"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "update_memory",
		Description: "Update a memory in place.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateMemoryIn) (*mcp.CallToolResult, updateMemoryOut, error) {
		var patch domain.MemoryPatch
		if strings.TrimSpace(in.Content) != "" {
			c := in.Content
			patch.Content = &c
		}
		if in.Categories != nil {
			patch.Categories = in.Categories
		}
		if in.Metadata != nil {
			patch.Metadata = in.Metadata
		}
		updated, err := store.UpdateMemory(ctx, in.ID, patch, in.Actor)
		if err != nil {
			return nil, updateMemoryOut{}, err
		}
		if worker != nil && patch.Content != nil {
			worker.EnqueueEmbed(updated)
		}
		return nil, updateMemoryOut{ID: updated.ID, Content: updated.Content}, nil
	})

	// 11. memory_history
	type memoryHistoryIn struct {
		ID    string `json:"id" jsonschema:"Memory ID"`
		Limit int    `json:"limit,omitempty" jsonschema:"Max events (default 10)"`
	}
	type compactEvent struct {
		Action    string `json:"action"`
		CreatedAt string `json:"created_at"`
		Detail    string `json:"detail,omitempty"`
	}
	type memoryHistoryOut struct {
		Events []compactEvent `json:"events"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_history",
		Description: "View memory change history.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in memoryHistoryIn) (*mcp.CallToolResult, memoryHistoryOut, error) {
		limit := in.Limit
		if limit <= 0 {
			limit = 10
		}
		evs, err := store.ListEvents(ctx, in.ID, limit)
		if err != nil {
			return nil, memoryHistoryOut{}, err
		}
		out := make([]compactEvent, 0, len(evs))
		for _, ev := range evs {
			out = append(out, compactEvent{
				Action:    ev.Action,
				CreatedAt: ev.CreatedAt.UTC().Format(time.RFC3339),
				Detail:    clipText(ev.DetailJSON, 240),
			})
		}
		return nil, memoryHistoryOut{Events: out}, nil
	})

	return srv
}
