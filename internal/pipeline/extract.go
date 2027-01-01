package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
)

const extractSystemPrompt = `You are a memory extraction and reconciliation engine for AI agents.
Given an incoming episode/transcript plus existing memories and active graph edges in the same scope, extract ONLY durable, high-signal facts and entity relationships. Skip transient chatter.

For each fact, decide the exact reconciliation action against EXISTING MEMORIES:
- "ADD": brand new durable fact not already captured.
- "UPDATE": refines or corrects an existing memory in-place (set target_id to the existing memory's ID and content to the updated text).
- "SUPERSEDE": replaces a fact that changed over time and needs historical time-travel (set target_id to the old memory's ID).
- "DELETE": the new episode explicitly retracts or invalidates an existing memory (set target_id).
- "NONE": already captured with no change needed.

If a new relationship replaces an active edge (e.g. someone moved cities or changed tools), set supersedes_edge_id to the old edge's ID.

Return strict JSON matching:
{
  "operations": [
    {"action": "ADD|UPDATE|SUPERSEDE|DELETE|NONE", "target_id": "", "content": "...", "type": "semantic|episodic|procedural", "importance": 0.7, "categories": ["preferences"]}
  ],
  "edges": [
    {"source": "Alice", "source_type": "person", "relation": "lives_in", "target": "Austin", "target_type": "concept", "fact_text": "...", "supersedes_edge_id": ""}
  ]
}`

const reflectSystemPrompt = `You are a reflective memory synthesizer (Hindsight-style).
Given recent episodic and semantic memories, synthesize 1 to 3 concise, durable higher-level insights, patterns, or procedural rules. Avoid repeating raw facts verbatim.

Return strict JSON matching:
{
  "insights": [
    {"content": "...", "type": "semantic|procedural", "importance": 0.85}
  ]
}`

type extractedOperation struct {
	Action     string   `json:"action"`
	TargetID   string   `json:"target_id"`
	Content    string   `json:"content"`
	Type       string   `json:"type"`
	Importance float64  `json:"importance"`
	Categories []string `json:"categories"`
}

type extractedFact struct {
	Content      string   `json:"content"`
	Type         string   `json:"type"`
	Importance   float64  `json:"importance"`
	SupersedesID string   `json:"supersedes_id"`
	Categories   []string `json:"categories"`
}

type extractedEdge struct {
	Source           string `json:"source"`
	SourceType       string `json:"source_type"`
	Relation         string `json:"relation"`
	Target           string `json:"target"`
	TargetType       string `json:"target_type"`
	FactText         string `json:"fact_text"`
	SupersedesEdgeID string `json:"supersedes_edge_id"`
}

type extractResponse struct {
	Operations []extractedOperation `json:"operations"`
	Facts      []extractedFact      `json:"facts"` // backward-compatible fallback
	Edges      []extractedEdge      `json:"edges"`
}

// ExtractOptions customizes a Tier-2 extraction pass (Mem0 custom_prompt, metadata, categories, TTL).
type ExtractOptions struct {
	CustomPrompt string
	Metadata     map[string]any
	Categories   []string
	Immutable    bool
	ExpiresAt    *time.Time
}

// ExtractAction describes one reconciled memory operation emitted by ExtractEpisode.
type ExtractAction struct {
	ID     string `json:"id"`
	Memory string `json:"memory"`
	Event  string `json:"event"` // ADD | UPDATE | SUPERSEDE | DELETE | NONE
}

// ExtractResult summarizes what an LLM extraction pass wrote.
type ExtractResult struct {
	FactsAdded      int             `json:"facts_added"`
	FactsUpdated    int             `json:"facts_updated"`
	FactsDeleted    int             `json:"facts_deleted"`
	FactsSuperseded int             `json:"facts_superseded"`
	EdgesAdded      int             `json:"edges_added"`
	EdgesExpired    int             `json:"edges_expired"`
	Actions         []ExtractAction `json:"actions,omitempty"`
}

// ExtractEpisode runs Mem0/Graphiti-style fact & entity extraction with bi-temporal contradiction superseding.
func (w *Worker) ExtractEpisode(ctx context.Context, episode domain.Memory) (ExtractResult, error) {
	return w.ExtractEpisodeWithOptions(ctx, episode, ExtractOptions{
		Metadata:   episode.Metadata,
		Categories: episode.Categories,
		Immutable:  episode.Immutable,
		ExpiresAt:  episode.ExpiresAt,
	})
}

// ExtractEpisodeWithOptions runs full ADD/UPDATE/SUPERSEDE/DELETE/NONE reconciliation with optional custom instructions.
func (w *Worker) ExtractEpisodeWithOptions(ctx context.Context, episode domain.Memory, opts ExtractOptions) (ExtractResult, error) {
	if !w.LLMEnabled() {
		return ExtractResult{}, fmt.Errorf("llm client is not configured")
	}
	scope := episode.Scope.Normalize()

	// Gather existing scope context so the LLM can detect duplicates, updates, deletions, and contradictions.
	existingMems, err := w.store.ListMemories(ctx, domain.MemoryFilter{Scope: scope, Limit: 30})
	if err != nil {
		return ExtractResult{}, fmt.Errorf("list existing memories: %w", err)
	}
	entities, edges, err := w.store.QueryGraph(ctx, scope.Namespace, nil)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("query existing graph: %w", err)
	}

	existingIDs := make(map[string]domain.Memory, len(existingMems))
	for _, m := range existingMems {
		if m.ID != episode.ID {
			existingIDs[m.ID] = m
		}
	}
	entName := make(map[string]string, len(entities))
	for _, e := range entities {
		entName[e.ID] = e.Name
	}
	isSubScoped := scope.User != "" || scope.Project != "" || scope.Agent != "" || scope.Run != ""
	var scopedEdges []domain.Edge
	activeEdgeIDs := make(map[string]struct{}, len(edges))
	for _, ed := range edges {
		// Prevent cross-user/agent/run graph leakage when a namespace is shared by sub-scopes:
		// only expose/allow expiring edges backed by an in-scope memory.
		if isSubScoped {
			if ed.SourceMemoryID == "" {
				continue
			}
			if _, ok := existingIDs[ed.SourceMemoryID]; !ok {
				continue
			}
		}
		scopedEdges = append(scopedEdges, ed)
		activeEdgeIDs[ed.ID] = struct{}{}
	}

	var prompt strings.Builder
	prompt.WriteString("EPISODE:\n")
	prompt.WriteString(episode.Content)
	prompt.WriteString("\n\nEXISTING MEMORIES:\n")
	for _, m := range existingMems {
		if m.ID == episode.ID {
			continue
		}
		fmt.Fprintf(&prompt, "- [%s] (%s) %s\n", m.ID, m.Type, m.Content)
	}
	prompt.WriteString("\nACTIVE GRAPH EDGES:\n")
	for _, ed := range scopedEdges {
		fmt.Fprintf(&prompt, "- [%s] %s -[%s]-> %s\n", ed.ID, entName[ed.SourceEntityID], ed.Relation, entName[ed.TargetEntityID])
	}

	sysPrompt := extractSystemPrompt
	if cp := strings.TrimSpace(opts.CustomPrompt); cp != "" {
		sysPrompt = sysPrompt + "\n\nADDITIONAL USER EXTRACTION INSTRUCTIONS:\n" + cp
	}

	raw, err := w.llm.CompleteJSON(ctx, sysPrompt, prompt.String())
	if err != nil {
		return ExtractResult{}, fmt.Errorf("llm extract: %w", err)
	}

	var parsed extractResponse
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return ExtractResult{}, fmt.Errorf("parse extract JSON: %w", err)
	}

	// Normalize legacy "facts" format into "operations" so both prompt formats work seamlessly.
	ops := parsed.Operations
	for _, f := range parsed.Facts {
		act := "ADD"
		if strings.TrimSpace(f.SupersedesID) != "" {
			act = "SUPERSEDE"
		}
		ops = append(ops, extractedOperation{
			Action:     act,
			TargetID:   f.SupersedesID,
			Content:    f.Content,
			Type:       f.Type,
			Importance: f.Importance,
			Categories: f.Categories,
		})
	}

	var res ExtractResult
	var lastFactID string
	now := time.Now().UTC()

	mergeCats := func(opCats []string) []string {
		if len(opts.Categories) == 0 {
			return domain.NormalizeCategories(opCats)
		}
		combined := make([]string, 0, len(opts.Categories)+len(opCats))
		combined = append(combined, opts.Categories...)
		combined = append(combined, opCats...)
		return domain.NormalizeCategories(combined)
	}

	for _, op := range ops {
		action := strings.ToUpper(strings.TrimSpace(op.Action))
		if action == "" {
			action = "ADD"
		}
		targetID := strings.TrimSpace(op.TargetID)
		content := strings.TrimSpace(op.Content)

		switch action {
		case "NONE":
			if targetID != "" {
				if prev, ok := existingIDs[targetID]; ok {
					res.Actions = append(res.Actions, ExtractAction{ID: prev.ID, Memory: prev.Content, Event: "NONE"})
				}
			}
			continue

		case "DELETE":
			// Guard against cross-scope prompt injection: only delete IDs in existingIDs.
			if prev, inScope := existingIDs[targetID]; inScope {
				if err := w.store.ForgetMemory(ctx, targetID, "llm_extract"); err == nil {
					delete(existingIDs, targetID)
					res.FactsDeleted++
					w.EnqueueDelete(targetID)
					res.Actions = append(res.Actions, ExtractAction{ID: targetID, Memory: prev.Content, Event: "DELETE"})
				}
			}
			continue

		case "UPDATE":
			if content == "" {
				continue
			}
			if prev, inScope := existingIDs[targetID]; inScope {
				patch := domain.MemoryPatch{Content: &content, ExpiresAt: opts.ExpiresAt}
				if cats := mergeCats(append(append([]string{}, prev.Categories...), op.Categories...)); len(cats) > 0 {
					patch.Categories = cats
				}
				if len(opts.Metadata) > 0 {
					mergedMeta := make(map[string]any, len(prev.Metadata)+len(opts.Metadata))
					for k, v := range prev.Metadata {
						mergedMeta[k] = v
					}
					for k, v := range opts.Metadata {
						mergedMeta[k] = v
					}
					patch.Metadata = mergedMeta
				}
				if updated, err := w.store.UpdateMemory(ctx, targetID, patch, "llm_extract"); err == nil {
					existingIDs[targetID] = updated
					res.FactsUpdated++
					lastFactID = updated.ID
					w.EnqueueEmbed(updated)
					res.Actions = append(res.Actions, ExtractAction{ID: updated.ID, Memory: updated.Content, Event: "UPDATE"})
					continue
				}
			}
			// If target_id was invalid/hallucinated or immutable, fall through to ADD.
			targetID = ""
			action = "ADD"
		}

		// ADD or SUPERSEDE
		if content == "" {
			continue
		}
		mType := domain.MemoryType(strings.TrimSpace(op.Type))
		if !mType.Valid() {
			mType = domain.MemorySemantic
		}
		supersedesID := ""
		if action == "SUPERSEDE" && targetID != "" {
			if _, inScope := existingIDs[targetID]; inScope {
				supersedesID = targetID
			}
		}
		newMem := domain.Memory{
			Scope:      scope,
			Type:       mType,
			Content:    content,
			SourceType: "llm_extract",
			SourceRef:  episode.ID,
			Metadata:   opts.Metadata,
			Categories: mergeCats(op.Categories),
			Immutable:  opts.Immutable,
			ExpiresAt:  opts.ExpiresAt,
			Importance: op.Importance,
		}
		mem, dedup, err := w.store.AddMemory(ctx, newMem, supersedesID)
		if err != nil {
			if supersedesID != "" {
				mem, dedup, err = w.store.AddMemory(ctx, newMem, "")
				supersedesID = ""
			}
			if err != nil {
				continue
			}
		} else if supersedesID != "" && !dedup {
			delete(existingIDs, supersedesID)
			res.FactsSuperseded++
			w.EnqueueDelete(supersedesID)
		}
		lastFactID = mem.ID
		if !dedup {
			res.FactsAdded++
			w.EnqueueEmbed(mem)
			ev := "ADD"
			if supersedesID != "" {
				ev = "SUPERSEDE"
			}
			res.Actions = append(res.Actions, ExtractAction{ID: mem.ID, Memory: mem.Content, Event: ev})
		} else {
			res.Actions = append(res.Actions, ExtractAction{ID: mem.ID, Memory: mem.Content, Event: "NONE"})
		}
	}

	for _, ed := range parsed.Edges {
		srcName := strings.TrimSpace(ed.Source)
		dstName := strings.TrimSpace(ed.Target)
		rel := strings.TrimSpace(ed.Relation)
		if srcName == "" || dstName == "" || rel == "" {
			continue
		}
		src, err := w.store.UpsertEntity(ctx, domain.Entity{Namespace: scope.Namespace, Name: srcName, Type: ed.SourceType})
		if err != nil {
			continue
		}
		dst, err := w.store.UpsertEntity(ctx, domain.Entity{Namespace: scope.Namespace, Name: dstName, Type: ed.TargetType})
		if err != nil {
			continue
		}
		backingMem := lastFactID
		if backingMem == "" {
			backingMem = episode.ID
		}
		if _, err := w.store.AddEdge(ctx, domain.Edge{
			Namespace:      scope.Namespace,
			SourceEntityID: src.ID,
			TargetEntityID: dst.ID,
			Relation:       rel,
			FactText:       ed.FactText,
			SourceMemoryID: backingMem,
			ValidFrom:      now,
		}); err != nil {
			continue
		}
		res.EdgesAdded++

		// Guard against prompt-injected cross-namespace edge expiration: only expire edges
		// present in the in-scope activeEdgeIDs set, and only after the replacement edge succeeds.
		if oldEdgeID := strings.TrimSpace(ed.SupersedesEdgeID); oldEdgeID != "" {
			if _, inScope := activeEdgeIDs[oldEdgeID]; inScope {
				if err := w.store.ExpireEdge(ctx, oldEdgeID, now); err == nil {
					res.EdgesExpired++
				}
			}
		}
	}

	return res, nil
}

// Reflect synthesizes durable higher-level insights from recent memories in scope (Hindsight-style).
func (w *Worker) Reflect(ctx context.Context, scope domain.Scope, limit int) ([]domain.Memory, error) {
	if !w.LLMEnabled() {
		return nil, fmt.Errorf("llm client is not configured")
	}
	scope = scope.Normalize()
	if limit <= 0 {
		limit = 30
	}

	mems, err := w.store.ListMemories(ctx, domain.MemoryFilter{Scope: scope, Limit: limit})
	if err != nil {
		return nil, err
	}
	if len(mems) == 0 {
		return []domain.Memory{}, nil
	}

	var prompt strings.Builder
	prompt.WriteString("RECENT MEMORIES:\n")
	for _, m := range mems {
		fmt.Fprintf(&prompt, "- [%s] (%s) %s\n", m.ID, m.Type, m.Content)
	}

	raw, err := w.llm.CompleteJSON(ctx, reflectSystemPrompt, prompt.String())
	if err != nil {
		return nil, fmt.Errorf("llm reflect: %w", err)
	}

	var parsed struct {
		Insights []struct {
			Content    string  `json:"content"`
			Type       string  `json:"type"`
			Importance float64 `json:"importance"`
		} `json:"insights"`
	}
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return nil, fmt.Errorf("parse reflect JSON: %w", err)
	}

	created := make([]domain.Memory, 0, len(parsed.Insights))
	for _, ins := range parsed.Insights {
		content := strings.TrimSpace(ins.Content)
		if content == "" {
			continue
		}
		mType := domain.MemoryType(strings.TrimSpace(ins.Type))
		if !mType.Valid() {
			mType = domain.MemoryProcedural
		}
		imp := ins.Importance
		if imp <= 0 {
			imp = 0.85
		}
		mem, dedup, err := w.store.AddMemory(ctx, domain.Memory{
			Scope:      scope,
			Type:       mType,
			Content:    content,
			SourceType: "reflection",
			Importance: imp,
		}, "")
		if err != nil {
			continue
		}
		if !dedup {
			w.EnqueueEmbed(mem)
			created = append(created, mem)
		}
	}
	return created, nil
}
