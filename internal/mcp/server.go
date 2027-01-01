// Package mcpserver exposes memdock's compact MCP tool surface using the official Go MCP SDK.
package mcpserver

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/kb"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
)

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
		Content      string         `json:"content" jsonschema:"The fact, event, or procedural rule to remember"`
		Type         string         `json:"type,omitempty" jsonschema:"Memory type: semantic, episodic, or procedural (default: semantic)"`
		Namespace    string         `json:"namespace,omitempty" jsonschema:"Namespace for isolation (default: default)"`
		User         string         `json:"user,omitempty" jsonschema:"Optional user scope"`
		Project      string         `json:"project,omitempty" jsonschema:"Optional project scope"`
		Agent        string         `json:"agent,omitempty" jsonschema:"Optional agent scope"`
		Run          string         `json:"run,omitempty" jsonschema:"Optional run/session scope"`
		Categories   []string       `json:"categories,omitempty" jsonschema:"Optional category tags (e.g. preferences, architecture)"`
		Metadata     map[string]any `json:"metadata,omitempty" jsonschema:"Optional arbitrary key/value metadata"`
		Immutable    bool           `json:"immutable,omitempty" jsonschema:"If true, prevents updates or deletion"`
		Importance   float64        `json:"importance,omitempty" jsonschema:"Importance from 0.1 to 1.0 (default: 0.5)"`
		SupersedesID string         `json:"supersedes_id,omitempty" jsonschema:"Optional ID of an older memory this supersedes"`
	}
	type rememberOut struct {
		ID           string `json:"id"`
		Deduplicated bool   `json:"deduplicated"`
		Type         string `json:"type"`
		Namespace    string `json:"namespace"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "remember",
		Description: "Store a semantic fact, episodic event, or procedural rule with SHA-256 deduplication, metadata/categories, and optional superseding.",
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
		return nil, rememberOut{
			ID:           mem.ID,
			Deduplicated: dedup,
			Type:         string(mem.Type),
			Namespace:    mem.Scope.Namespace,
		}, nil
	})

	// 2. recall
	type recallIn struct {
		Query     string         `json:"query" jsonschema:"Search query"`
		Namespace string         `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		User      string         `json:"user,omitempty" jsonschema:"Optional user scope filter"`
		Project   string         `json:"project,omitempty" jsonschema:"Optional project scope filter"`
		Agent     string         `json:"agent,omitempty" jsonschema:"Optional agent scope filter"`
		Run       string         `json:"run,omitempty" jsonschema:"Optional run/session scope filter"`
		Type      string         `json:"type,omitempty" jsonschema:"Optional memory type filter"`
		Category  string         `json:"category,omitempty" jsonschema:"Optional category tag filter"`
		Filters   map[string]any `json:"filters,omitempty" jsonschema:"Optional metadata filter map (exact or $in/$ne/$contains)"`
		MinScore  float64        `json:"min_score,omitempty" jsonschema:"Optional minimum score cutoff"`
		AsOf      string         `json:"as_of,omitempty" jsonschema:"Optional RFC3339 timestamp for bi-temporal time-travel recall"`
		Limit     int            `json:"limit,omitempty" jsonschema:"Maximum results (default: 10)"`
	}
	type recallOut struct {
		Results []domain.RecallResult `json:"results"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "recall",
		Description: "Hybrid memory recall fusing lexical FTS5 BM25, semantic vectors, and bi-temporal Graph PPR with metadata filtering and Ebbinghaus decay.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in recallIn) (*mcp.CallToolResult, recallOut, error) {
		var asOf *time.Time
		if in.AsOf != "" {
			t, err := time.Parse(time.RFC3339, in.AsOf)
			if err != nil {
				return nil, recallOut{}, fmt.Errorf("invalid as_of RFC3339 timestamp: %w", err)
			}
			asOf = &t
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
			Limit:     in.Limit,
			Reinforce: true,
		})
		if err != nil {
			return nil, recallOut{}, err
		}
		if results == nil {
			results = []domain.RecallResult{}
		}
		return nil, recallOut{Results: results}, nil
	})

	// 3. forget
	type forgetIn struct {
		ID    string `json:"id" jsonschema:"Memory ID to soft-expire"`
		Actor string `json:"actor,omitempty" jsonschema:"Optional actor name for the audit log"`
	}
	type forgetOut struct {
		Forgotten string `json:"forgotten"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "forget",
		Description: "Soft-expire a memory by ID while preserving its audit trail.",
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
		Label     string `json:"label,omitempty" jsonschema:"Working block label (leave empty to list all blocks in scope)"`
		Namespace string `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		User      string `json:"user,omitempty" jsonschema:"Optional user scope"`
		Project   string `json:"project,omitempty" jsonschema:"Optional project scope"`
		Agent     string `json:"agent,omitempty" jsonschema:"Optional agent scope"`
		Run       string `json:"run,omitempty" jsonschema:"Optional run/session scope"`
	}
	type blockGetOut struct {
		Blocks []domain.WorkingBlock `json:"blocks"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "block_get",
		Description: "Read one pinned Working Block by label, or list all Working Blocks in scope.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in blockGetIn) (*mcp.CallToolResult, blockGetOut, error) {
		scope := domain.Scope{Namespace: in.Namespace, User: in.User, Project: in.Project, Agent: in.Agent, Run: in.Run}
		if in.Label != "" {
			b, err := store.GetBlock(ctx, scope, in.Label)
			if err != nil {
				return nil, blockGetOut{}, err
			}
			return nil, blockGetOut{Blocks: []domain.WorkingBlock{b}}, nil
		}
		blocks, err := store.ListBlocks(ctx, scope)
		if err != nil {
			return nil, blockGetOut{}, err
		}
		if blocks == nil {
			blocks = []domain.WorkingBlock{}
		}
		return nil, blockGetOut{Blocks: blocks}, nil
	})

	// 5. block_set
	type blockSetIn struct {
		Label           string `json:"label" jsonschema:"Working block label (e.g. user_profile, project_rules)"`
		Content         string `json:"content" jsonschema:"Block content"`
		Namespace       string `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		User            string `json:"user,omitempty" jsonschema:"Optional user scope"`
		Project         string `json:"project,omitempty" jsonschema:"Optional project scope"`
		Agent           string `json:"agent,omitempty" jsonschema:"Optional agent scope"`
		Run             string `json:"run,omitempty" jsonschema:"Optional run/session scope"`
		MaxChars        int    `json:"max_chars,omitempty" jsonschema:"Maximum character limit (default: 4000)"`
		ExpectedVersion int    `json:"expected_version,omitempty" jsonschema:"Optional optimistic concurrency version check"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "block_set",
		Description: "Create or update a pinned Working Block with length cap and optional optimistic version check.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in blockSetIn) (*mcp.CallToolResult, domain.WorkingBlock, error) {
		scope := domain.Scope{Namespace: in.Namespace, User: in.User, Project: in.Project, Agent: in.Agent, Run: in.Run}
		b, err := store.SetBlock(ctx, scope, in.Label, in.Content, in.MaxChars, in.ExpectedVersion)
		if err != nil {
			return nil, domain.WorkingBlock{}, err
		}
		return nil, b, nil
	})

	// 6. graph_link
	type graphLinkIn struct {
		Namespace      string  `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		Source         string  `json:"source" jsonschema:"Source entity name"`
		SourceType     string  `json:"source_type,omitempty" jsonschema:"Source entity type (person, project, tool, concept, file)"`
		Relation       string  `json:"relation" jsonschema:"Directed relation label (e.g. uses, maintains, lives_in)"`
		Target         string  `json:"target" jsonschema:"Target entity name"`
		TargetType     string  `json:"target_type,omitempty" jsonschema:"Target entity type"`
		FactText       string  `json:"fact_text,omitempty" jsonschema:"Optional human-readable fact"`
		SourceMemoryID string  `json:"source_memory_id,omitempty" jsonschema:"Optional backing memory ID for PPR retrieval"`
		Weight         float64 `json:"weight,omitempty" jsonschema:"Edge weight (default: 1.0)"`
	}
	type graphLinkOut struct {
		Source domain.Entity `json:"source"`
		Target domain.Entity `json:"target"`
		Edge   domain.Edge   `json:"edge"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "graph_link",
		Description: "Upsert two entities and connect them with a bi-temporal knowledge graph edge.",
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
		return nil, graphLinkOut{Source: src, Target: dst, Edge: ed}, nil
	})

	// 7. graph_query
	type graphQueryIn struct {
		Namespace string `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		AsOf      string `json:"as_of,omitempty" jsonschema:"Optional RFC3339 timestamp for bi-temporal graph snapshot"`
	}
	type graphQueryOut struct {
		Entities []domain.Entity `json:"entities"`
		Edges    []domain.Edge   `json:"edges"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "graph_query",
		Description: "Inspect entities and active (or historical as_of) edges in the bi-temporal knowledge graph.",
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
		if entities == nil {
			entities = []domain.Entity{}
		}
		if edges == nil {
			edges = []domain.Edge{}
		}
		return nil, graphQueryOut{Entities: entities, Edges: edges}, nil
	})

	// 8. ingest_episode (Tier-0 raw episodic storage; Tier-2 async LLM extraction plugs in here)
	type ingestIn struct {
		Transcript string `json:"transcript" jsonschema:"Raw conversation or episode transcript to store"`
		Namespace  string `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		User       string `json:"user,omitempty" jsonschema:"Optional user scope"`
		Project    string `json:"project,omitempty" jsonschema:"Optional project scope"`
		Agent      string `json:"agent,omitempty" jsonschema:"Optional agent scope"`
		Run        string `json:"run,omitempty" jsonschema:"Optional run/session scope"`
		SourceRef  string `json:"source_ref,omitempty" jsonschema:"Optional session or turn reference"`
	}
	type ingestOut struct {
		MemoryID string `json:"memory_id"`
		Mode     string `json:"mode"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "ingest_episode",
		Description: "Ingest a raw episode/transcript into episodic memory (Tier-0 stores immediately; Tier-2 LLM extraction enriches asynchronously).",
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

	// 9. kb_search (strictly separated Knowledge Base search)
	type kbSearchIn struct {
		Query     string `json:"query" jsonschema:"Search query for indexed local documents and code"`
		Namespace string `json:"namespace,omitempty" jsonschema:"Namespace (default: default)"`
		Limit     int    `json:"limit,omitempty" jsonschema:"Maximum hits (default: 10)"`
	}
	type kbSearchOut struct {
		Hits []domain.KBSearchHit `json:"hits"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "kb_search",
		Description: "Search indexed local Knowledge Base documents/code (strictly separated from agent memories).",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in kbSearchIn) (*mcp.CallToolResult, kbSearchOut, error) {
		hits, err := kb.NewIndexer(store).Search(ctx, in.Namespace, in.Query, in.Limit)
		if err != nil {
			return nil, kbSearchOut{}, err
		}
		return nil, kbSearchOut{Hits: hits}, nil
	})

	// 10. update_memory
	type updateMemoryIn struct {
		ID         string         `json:"id" jsonschema:"Memory ID to update in place"`
		Content    string         `json:"content,omitempty" jsonschema:"New memory text"`
		Categories []string       `json:"categories,omitempty" jsonschema:"Replacement category tags"`
		Metadata   map[string]any `json:"metadata,omitempty" jsonschema:"Replacement metadata object"`
		Actor      string         `json:"actor,omitempty" jsonschema:"Optional actor name for audit history"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "update_memory",
		Description: "Update an existing non-immutable memory in place while recording its old/new diff in audit history.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in updateMemoryIn) (*mcp.CallToolResult, domain.Memory, error) {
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
			return nil, domain.Memory{}, err
		}
		if worker != nil && patch.Content != nil {
			worker.EnqueueEmbed(updated)
		}
		return nil, updated, nil
	})

	// 11. memory_history
	type memoryHistoryIn struct {
		ID    string `json:"id" jsonschema:"Memory ID to inspect history for"`
		Limit int    `json:"limit,omitempty" jsonschema:"Maximum history events (default: 50)"`
	}
	type memoryHistoryOut struct {
		Events []domain.MemoryEvent `json:"events"`
	}
	mcp.AddTool(srv, &mcp.Tool{
		Name:        "memory_history",
		Description: "Inspect the immutable ADD/UPDATE/SUPERSEDE/EXPIRE audit history of a memory.",
	}, func(ctx context.Context, _ *mcp.CallToolRequest, in memoryHistoryIn) (*mcp.CallToolResult, memoryHistoryOut, error) {
		evs, err := store.ListEvents(ctx, in.ID, in.Limit)
		if err != nil {
			return nil, memoryHistoryOut{}, err
		}
		if evs == nil {
			evs = []domain.MemoryEvent{}
		}
		return nil, memoryHistoryOut{Events: evs}, nil
	})

	return srv
}
