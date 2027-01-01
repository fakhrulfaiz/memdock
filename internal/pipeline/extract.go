package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

const extractSystemPrompt = `You are a memory extraction engine for AI agents.
Given an incoming episode/transcript plus existing memories and active graph edges in the same scope, extract ONLY durable, high-signal facts and entity relationships. Skip transient chatter.
If a new fact contradicts or updates an existing memory, set supersedes_id to the old memory's ID.
If a new relationship replaces an active edge (e.g. someone moved cities or changed tools), set supersedes_edge_id to the old edge's ID.

Return strict JSON matching:
{
  "facts": [
    {"content": "...", "type": "semantic|episodic|procedural", "importance": 0.7, "supersedes_id": ""}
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

type extractedFact struct {
	Content      string  `json:"content"`
	Type         string  `json:"type"`
	Importance   float64 `json:"importance"`
	SupersedesID string  `json:"supersedes_id"`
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
	Facts []extractedFact `json:"facts"`
	Edges []extractedEdge `json:"edges"`
}

// ExtractResult summarizes what an LLM extraction pass wrote.
type ExtractResult struct {
	FactsAdded      int `json:"facts_added"`
	FactsSuperseded int `json:"facts_superseded"`
	EdgesAdded      int `json:"edges_added"`
	EdgesExpired    int `json:"edges_expired"`
}

// ExtractEpisode runs Mem0/Graphiti-style fact & entity extraction with bi-temporal contradiction superseding.
func (w *Worker) ExtractEpisode(ctx context.Context, episode domain.Memory) (ExtractResult, error) {
	if !w.LLMEnabled() {
		return ExtractResult{}, fmt.Errorf("llm client is not configured")
	}
	scope := episode.Scope.Normalize()

	// Gather existing scope context so the LLM can detect duplicates and contradictions.
	existingMems, err := w.store.ListMemories(ctx, domain.MemoryFilter{Scope: scope, Limit: 30})
	if err != nil {
		return ExtractResult{}, fmt.Errorf("list existing memories: %w", err)
	}
	entities, edges, err := w.store.QueryGraph(ctx, scope.Namespace, nil)
	if err != nil {
		return ExtractResult{}, fmt.Errorf("query existing graph: %w", err)
	}

	entName := make(map[string]string, len(entities))
	for _, e := range entities {
		entName[e.ID] = e.Name
	}
	activeEdgeIDs := make(map[string]struct{}, len(edges))
	for _, ed := range edges {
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
	for _, ed := range edges {
		fmt.Fprintf(&prompt, "- [%s] %s -[%s]-> %s\n", ed.ID, entName[ed.SourceEntityID], ed.Relation, entName[ed.TargetEntityID])
	}

	raw, err := w.llm.CompleteJSON(ctx, extractSystemPrompt, prompt.String())
	if err != nil {
		return ExtractResult{}, fmt.Errorf("llm extract: %w", err)
	}

	var parsed extractResponse
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		return ExtractResult{}, fmt.Errorf("parse extract JSON: %w", err)
	}

	var res ExtractResult
	var lastFactID string
	now := time.Now().UTC()

	for _, f := range parsed.Facts {
		content := strings.TrimSpace(f.Content)
		if content == "" {
			continue
		}
		mType := domain.MemoryType(strings.TrimSpace(f.Type))
		if !mType.Valid() {
			mType = domain.MemorySemantic
		}
		mem, dedup, err := w.store.AddMemory(ctx, domain.Memory{
			Scope:      scope,
			Type:       mType,
			Content:    content,
			SourceType: "llm_extract",
			SourceRef:  episode.ID,
			Importance: f.Importance,
		}, strings.TrimSpace(f.SupersedesID))
		if err != nil {
			// If LLM hallucinated a supersedes_id, retry as a fresh add rather than losing the fact.
			if f.SupersedesID != "" {
				mem, dedup, err = w.store.AddMemory(ctx, domain.Memory{
					Scope:      scope,
					Type:       mType,
					Content:    content,
					SourceType: "llm_extract",
					SourceRef:  episode.ID,
					Importance: f.Importance,
				}, "")
			}
			if err != nil {
				continue
			}
		} else if strings.TrimSpace(f.SupersedesID) != "" && !dedup {
			res.FactsSuperseded++
			w.EnqueueDelete(strings.TrimSpace(f.SupersedesID))
		}
		lastFactID = mem.ID
		if !dedup {
			res.FactsAdded++
			w.EnqueueEmbed(mem)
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
