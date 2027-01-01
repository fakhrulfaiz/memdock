// Package playground implements a focused, pure-Go memory tool-calling loop for testing memdock live in the UI.
package playground

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/kb"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
)

const maxToolSteps = 6

// TraceEvent records a single live memory/KB tool invocation during a Playground turn.
type TraceEvent struct {
	Tool       string `json:"tool"`
	Arguments  string `json:"arguments"`
	Result     string `json:"result"`
	DurationMs int64  `json:"duration_ms"`
	Error      string `json:"error,omitempty"`
}

// RunResult is returned to the UI with the assistant's reply and live memory activity trace.
type RunResult struct {
	Reply          string                `json:"reply"`
	BlocksInjected []domain.WorkingBlock `json:"blocks_injected"`
	AutoRecalled   []domain.RecallResult `json:"auto_recalled,omitempty"`
	Trace          []TraceEvent          `json:"trace"`
}

// RunOptions configures a single Playground turn.
type RunOptions struct {
	AutoRecall bool
}

// Agent runs a multi-step tool-calling loop wired directly to memdock's Store, Retrieval Engine, and KB.
type Agent struct {
	store    domain.Store
	engine   *retrieval.Engine
	worker   *pipeline.Worker
	embedder embedder.Embedder
}

// NewAgent creates a Playground Agent.
func NewAgent(store domain.Store, engine *retrieval.Engine, worker *pipeline.Worker, emb embedder.Embedder) *Agent {
	return &Agent{store: store, engine: engine, worker: worker, embedder: emb}
}

// Run executes one user turn (with conversation history), automatically injecting Working Blocks
// (and optional AutoRecall hits) and executing memdock tool calls until the LLM produces a final response.
func (a *Agent) Run(ctx context.Context, client llm.ToolClient, scope domain.Scope, history []llm.ChatMessage, opts ...RunOptions) (RunResult, error) {
	var opt RunOptions
	if len(opts) > 0 {
		opt = opts[0]
	}
	scope = scope.Normalize()
	blocks, err := a.store.ListBlocks(ctx, scope)
	if err != nil {
		return RunResult{}, fmt.Errorf("load working blocks: %w", err)
	}
	if blocks == nil {
		blocks = []domain.WorkingBlock{}
	}

	var autoRecalled []domain.RecallResult
	if opt.AutoRecall && len(history) > 0 {
		for i := len(history) - 1; i >= 0; i-- {
			if history[i].Role == "user" && strings.TrimSpace(history[i].Content) != "" {
				if hits, err := a.engine.Recall(ctx, domain.RecallQuery{
					Query:     history[i].Content,
					Scope:     scope,
					Limit:     5,
					Reinforce: true,
				}); err == nil {
					autoRecalled = hits
				}
				break
			}
		}
	}

	var sys strings.Builder
	sys.WriteString("You are a helpful AI assistant connected to memdock, a persistent memory and knowledge engine.\n")
	sys.WriteString("Guidelines:\n")
	sys.WriteString("- Reply naturally and concisely. NEVER mention internal memory IDs (like mem_... or edg_...) or tool names in your reply to the user.\n")
	sys.WriteString("- Call `recall` if you need more past facts, people, projects, or preferences beyond what is already provided.\n")
	sys.WriteString("- Call `kb_search` when the user asks about local indexed documentation or code.\n")
	sys.WriteString("- When the user shares a lasting preference, decision, or update, call `remember` (passing `supersedes_id` if replacing an older memory) and `graph_link` for entity relationships.\n")
	sys.WriteString("- Use `block_set` to update pinned working blocks like `user_profile` or `project_rules`.\n")
	if len(blocks) > 0 {
		sys.WriteString("\nPINNED WORKING BLOCKS:\n")
		for _, b := range blocks {
			fmt.Fprintf(&sys, "[%s] (v%d): %s\n", b.Label, b.Version, b.Content)
		}
	}
	if len(autoRecalled) > 0 {
		sys.WriteString("\nAUTO-RECALLED MEMORIES (relevant to this message):\n")
		for _, r := range autoRecalled {
			fmt.Fprintf(&sys, "- [%s] (%s) %s\n", r.Memory.ID, r.Memory.Type, r.Memory.Content)
		}
	}

	msgs := make([]llm.ChatMessage, 0, len(history)+1)
	msgs = append(msgs, llm.ChatMessage{Role: "system", Content: sys.String()})
	msgs = append(msgs, history...)

	tools := playgroundTools()
	var trace []TraceEvent

	for step := 0; step < maxToolSteps; step++ {
		reply, err := client.ChatWithTools(ctx, msgs, tools)
		if err != nil {
			return RunResult{BlocksInjected: blocks, AutoRecalled: autoRecalled, Trace: trace}, err
		}
		msgs = append(msgs, reply)

		if len(reply.ToolCalls) == 0 {
			if trace == nil {
				trace = []TraceEvent{}
			}
			return RunResult{
				Reply:          reply.Content,
				BlocksInjected: blocks,
				AutoRecalled:   autoRecalled,
				Trace:          trace,
			}, nil
		}

		for _, tc := range reply.ToolCalls {
			start := time.Now()
			out, execErr := a.execTool(ctx, scope, tc)
			ev := TraceEvent{
				Tool:       tc.Name,
				Arguments:  tc.Arguments,
				Result:     out,
				DurationMs: time.Since(start).Milliseconds(),
			}
			if execErr != nil {
				ev.Error = execErr.Error()
				out = fmt.Sprintf(`{"error":%q}`, execErr.Error())
			}
			trace = append(trace, ev)
			msgs = append(msgs, llm.ChatMessage{
				Role:       "tool",
				ToolCallID: tc.ID,
				Content:    out,
			})
		}
	}

	return RunResult{
		Reply:          "(reached max tool steps)",
		BlocksInjected: blocks,
		Trace:          trace,
	}, nil
}

func (a *Agent) execTool(ctx context.Context, scope domain.Scope, tc llm.ToolCall) (string, error) {
	switch tc.Name {
	case "recall":
		var in struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &in); err != nil {
			return "", err
		}
		res, err := a.engine.Recall(ctx, domain.RecallQuery{
			Query:     in.Query,
			Scope:     scope,
			Limit:     in.Limit,
			Reinforce: true,
		})
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(res)
		return string(b), nil

	case "remember":
		var in struct {
			Content      string  `json:"content"`
			Type         string  `json:"type"`
			Importance   float64 `json:"importance"`
			SupersedesID string  `json:"supersedes_id"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &in); err != nil {
			return "", err
		}
		mem, dedup, err := a.store.AddMemory(ctx, domain.Memory{
			Scope:      scope,
			Type:       domain.MemoryType(in.Type),
			Content:    in.Content,
			SourceType: "playground",
			Importance: in.Importance,
		}, in.SupersedesID)
		if err != nil {
			return "", err
		}
		if !dedup && a.worker != nil {
			a.worker.EnqueueEmbed(mem)
			if in.SupersedesID != "" {
				a.worker.EnqueueDelete(in.SupersedesID)
			}
		}
		b, _ := json.Marshal(map[string]any{"id": mem.ID, "deduplicated": dedup})
		return string(b), nil

	case "forget":
		var in struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &in); err != nil {
			return "", err
		}
		if err := a.store.ForgetMemory(ctx, in.ID, "playground"); err != nil {
			return "", err
		}
		if a.worker != nil {
			a.worker.EnqueueDelete(in.ID)
		}
		return fmt.Sprintf(`{"forgotten":%q}`, in.ID), nil

	case "block_set":
		var in struct {
			Label   string `json:"label"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &in); err != nil {
			return "", err
		}
		blk, err := a.store.SetBlock(ctx, scope, in.Label, in.Content, 0, 0)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(blk)
		return string(b), nil

	case "graph_link":
		var in struct {
			Source         string `json:"source"`
			Relation       string `json:"relation"`
			Target         string `json:"target"`
			SourceMemoryID string `json:"source_memory_id"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &in); err != nil {
			return "", err
		}
		src, err := a.store.UpsertEntity(ctx, domain.Entity{Namespace: scope.Namespace, Name: in.Source})
		if err != nil {
			return "", err
		}
		dst, err := a.store.UpsertEntity(ctx, domain.Entity{Namespace: scope.Namespace, Name: in.Target})
		if err != nil {
			return "", err
		}
		ed, err := a.store.AddEdge(ctx, domain.Edge{
			Namespace:      scope.Namespace,
			SourceEntityID: src.ID,
			TargetEntityID: dst.ID,
			Relation:       in.Relation,
			SourceMemoryID: in.SourceMemoryID,
		})
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(ed)
		return string(b), nil

	case "kb_search":
		var in struct {
			Query string `json:"query"`
			Limit int    `json:"limit"`
		}
		if err := json.Unmarshal([]byte(tc.Arguments), &in); err != nil {
			return "", err
		}
		hits, err := kb.NewIndexer(a.store).WithEmbedder(a.embedder).Search(ctx, scope.Namespace, in.Query, in.Limit)
		if err != nil {
			return "", err
		}
		b, _ := json.Marshal(hits)
		return string(b), nil

	default:
		return "", fmt.Errorf("unknown tool %q", tc.Name)
	}
}

func playgroundTools() []llm.ToolDef {
	return []llm.ToolDef{
		{
			Name:        "recall",
			Description: "Search agent memories using hybrid BM25 + Vector + Bi-Temporal Graph PPR.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string", "description": "Search query"},
					"limit": map[string]any{"type": "integer", "description": "Max results (default 5)"},
				},
				"required": []string{"query"},
			},
		},
		{
			Name:        "remember",
			Description: "Store a durable semantic, episodic, or procedural memory.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"content":       map[string]any{"type": "string"},
					"type":          map[string]any{"type": "string", "enum": []string{"semantic", "episodic", "procedural"}},
					"importance":    map[string]any{"type": "number"},
					"supersedes_id": map[string]any{"type": "string"},
				},
				"required": []string{"content"},
			},
		},
		{
			Name:        "forget",
			Description: "Soft-expire an outdated memory by ID.",
			Parameters: map[string]any{
				"type":       "object",
				"properties": map[string]any{"id": map[string]any{"type": "string"}},
				"required":   []string{"id"},
			},
		},
		{
			Name:        "block_set",
			Description: "Create or update a pinned Working Block (e.g. user_profile, project_rules).",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"label":   map[string]any{"type": "string"},
					"content": map[string]any{"type": "string"},
				},
				"required": []string{"label", "content"},
			},
		},
		{
			Name:        "graph_link",
			Description: "Link two entities with a directed bi-temporal knowledge graph edge.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"source":           map[string]any{"type": "string"},
					"relation":         map[string]any{"type": "string"},
					"target":           map[string]any{"type": "string"},
					"source_memory_id": map[string]any{"type": "string"},
				},
				"required": []string{"source", "relation", "target"},
			},
		},
		{
			Name:        "kb_search",
			Description: "Search local indexed Knowledge Base documents and code.",
			Parameters: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"query": map[string]any{"type": "string"},
					"limit": map[string]any{"type": "integer"},
				},
				"required": []string{"query"},
			},
		},
	}
}
