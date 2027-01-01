package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
)

type mem0Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type mem0AddReq struct {
	Messages       []mem0Message  `json:"messages"`
	UserID         string         `json:"user_id"`
	AgentID        string         `json:"agent_id"`
	RunID          string         `json:"run_id"`
	Namespace      string         `json:"namespace"`
	Metadata       map[string]any `json:"metadata"`
	Categories     []string       `json:"categories"`
	Infer          *bool          `json:"infer"`
	CustomPrompt   string         `json:"custom_prompt"`
	Immutable      bool           `json:"immutable"`
	ExpirationDate string         `json:"expiration_date"`
}

func parseExpirationDate(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		u := t.UTC()
		return &u, nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		u := t.UTC().Add(24*time.Hour - time.Nanosecond)
		return &u, nil
	}
	return nil, fmt.Errorf("invalid expiration_date %q (expected RFC3339 or YYYY-MM-DD)", raw)
}

func formatMem0Memory(m domain.Memory) map[string]any {
	out := map[string]any{
		"id":         m.ID,
		"memory":     m.Content,
		"hash":       m.ContentHash,
		"created_at": m.CreatedAt.UTC().Format(time.RFC3339),
		"updated_at": m.LastAccessedAt.UTC().Format(time.RFC3339),
		"immutable":  m.Immutable,
	}
	if m.Scope.User != "" {
		out["user_id"] = m.Scope.User
	}
	if m.Scope.Agent != "" {
		out["agent_id"] = m.Scope.Agent
	}
	if m.Scope.Run != "" {
		out["run_id"] = m.Scope.Run
	}
	if len(m.Metadata) > 0 {
		out["metadata"] = m.Metadata
	}
	if len(m.Categories) > 0 {
		out["categories"] = m.Categories
	}
	if m.ExpiresAt != nil {
		out["expiration_date"] = m.ExpiresAt.UTC().Format(time.RFC3339)
	}
	return out
}

// handleMem0Add provides Mem0 v1-compatible write + optional synchronous LLM reconciliation (POST /v1/mem0/memories).
func (s *server) handleMem0Add(w http.ResponseWriter, r *http.Request) {
	var req mem0AddReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	expiresAt, err := parseExpirationDate(req.ExpirationDate)
	if err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	scope := domain.Scope{
		Namespace: req.Namespace,
		User:      req.UserID,
		Agent:     req.AgentID,
		Run:       req.RunID,
	}.Normalize()

	infer := true
	if req.Infer != nil {
		infer = *req.Infer
	}

	// Synchronous Mem0-style LLM reconciliation when infer=true and Tier-2 LLM is enabled.
	if infer && s.opts.Worker != nil && s.opts.Worker.LLMEnabled() {
		var transcript strings.Builder
		for _, msg := range req.Messages {
			c := strings.TrimSpace(msg.Content)
			if c == "" {
				continue
			}
			role := strings.TrimSpace(msg.Role)
			if role == "" {
				role = "user"
			}
			fmt.Fprintf(&transcript, "%s: %s\n", role, c)
		}
		if transcript.Len() == 0 {
			writeJSON(w, http.StatusCreated, map[string]any{"results": []map[string]any{}})
			return
		}
		episode := domain.Memory{
			Scope:      scope,
			Type:       domain.MemoryEpisodic,
			Content:    transcript.String(),
			SourceType: "mem0_shim",
			Metadata:   req.Metadata,
			Categories: req.Categories,
			Immutable:  req.Immutable,
			ExpiresAt:  expiresAt,
		}
		extractRes, err := s.opts.Worker.ExtractEpisodeWithOptions(r.Context(), episode, pipeline.ExtractOptions{
			CustomPrompt: req.CustomPrompt,
			Metadata:     req.Metadata,
			Categories:   req.Categories,
			Immutable:    req.Immutable,
			ExpiresAt:    expiresAt,
		})
		if err != nil {
			writeDomainError(w, err)
			return
		}
		results := make([]map[string]any, 0, len(extractRes.Actions))
		for _, a := range extractRes.Actions {
			results = append(results, map[string]any{
				"id":     a.ID,
				"memory": a.Memory,
				"event":  a.Event,
			})
		}
		writeJSON(w, http.StatusCreated, map[string]any{"results": results})
		return
	}

	// Raw mode (infer=false or Tier-0/Tier-1 without LLM).
	var results []map[string]any
	for _, msg := range req.Messages {
		content := strings.TrimSpace(msg.Content)
		if content == "" {
			continue
		}
		mem, dedup, err := s.store.AddMemory(r.Context(), domain.Memory{
			Scope:      scope,
			Type:       domain.MemoryEpisodic,
			Content:    content,
			SourceType: "mem0_shim",
			SourceRef:  msg.Role,
			Metadata:   req.Metadata,
			Categories: req.Categories,
			Immutable:  req.Immutable,
			ExpiresAt:  expiresAt,
		}, "")
		if err != nil {
			writeDomainError(w, err)
			return
		}
		event := "ADD"
		if dedup {
			event = "NONE"
		} else if s.opts.Worker != nil {
			s.opts.Worker.EnqueueEmbed(mem)
		}
		results = append(results, map[string]any{
			"id":     mem.ID,
			"memory": mem.Content,
			"event":  event,
		})
	}
	if results == nil {
		results = []map[string]any{}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"results": results})
}

type mem0SearchReq struct {
	Query     string         `json:"query"`
	UserID    string         `json:"user_id"`
	AgentID   string         `json:"agent_id"`
	RunID     string         `json:"run_id"`
	Namespace string         `json:"namespace"`
	Category  string         `json:"category"`
	Filters   map[string]any `json:"filters"`
	Threshold float64        `json:"threshold"`
	Limit     int            `json:"limit"`
}

// handleMem0Search provides Mem0 v1-compatible search (POST /v1/mem0/memories/search).
func (s *server) handleMem0Search(w http.ResponseWriter, r *http.Request) {
	var req mem0SearchReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	hits, err := s.engine.Recall(r.Context(), domain.RecallQuery{
		Query: req.Query,
		Scope: domain.Scope{
			Namespace: req.Namespace,
			User:      req.UserID,
			Agent:     req.AgentID,
			Run:       req.RunID,
		},
		Category:  req.Category,
		Filters:   req.Filters,
		MinScore:  req.Threshold,
		Limit:     req.Limit,
		Reinforce: true,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	results := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		item := formatMem0Memory(h.Memory)
		item["score"] = h.Score.FinalScore
		results = append(results, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func mem0ScopeFromQuery(r *http.Request) domain.Scope {
	q := r.URL.Query()
	return domain.Scope{
		Namespace: q.Get("namespace"),
		User:      q.Get("user_id"),
		Agent:     q.Get("agent_id"),
		Run:       q.Get("run_id"),
	}.Normalize()
}

// handleMem0List lists memories filtered by user_id/agent_id/run_id (GET /v1/mem0/memories).
func (s *server) handleMem0List(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListMemories(r.Context(), domain.MemoryFilter{
		Scope:    mem0ScopeFromQuery(r),
		Category: r.URL.Query().Get("category"),
		Limit:    parseLimit(r, 100),
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	results := make([]map[string]any, 0, len(list))
	for _, m := range list {
		results = append(results, formatMem0Memory(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

// handleMem0Get fetches one memory by ID (GET /v1/mem0/memories/{id}).
func (s *server) handleMem0Get(w http.ResponseWriter, r *http.Request) {
	m, err := s.store.GetMemory(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, formatMem0Memory(m))
}

// handleMem0Update updates a memory's text/metadata (PUT /v1/mem0/memories/{id}).
func (s *server) handleMem0Update(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Text       *string        `json:"text"`
		Data       *string        `json:"data"`
		Memory     *string        `json:"memory"`
		Metadata   map[string]any `json:"metadata"`
		Categories []string       `json:"categories"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	content := req.Text
	if content == nil {
		content = req.Data
	}
	if content == nil {
		content = req.Memory
	}
	updated, err := s.store.UpdateMemory(r.Context(), id, domain.MemoryPatch{
		Content:    content,
		Metadata:   req.Metadata,
		Categories: req.Categories,
	}, "mem0_shim")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if s.opts.Worker != nil && content != nil {
		s.opts.Worker.EnqueueEmbed(updated)
	}
	writeJSON(w, http.StatusOK, formatMem0Memory(updated))
}

// handleMem0Delete forgets one memory by ID (DELETE /v1/mem0/memories/{id}).
func (s *server) handleMem0Delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.store.ForgetMemory(r.Context(), id, "mem0_shim"); err != nil {
		writeDomainError(w, err)
		return
	}
	if s.opts.Worker != nil {
		s.opts.Worker.EnqueueDelete(id)
	}
	writeJSON(w, http.StatusOK, map[string]string{"message": "Memory deleted successfully", "id": id})
}

// handleMem0DeleteAll deletes all memories in a Mem0 scope (DELETE /v1/mem0/memories).
func (s *server) handleMem0DeleteAll(w http.ResponseWriter, r *http.Request) {
	sc := mem0ScopeFromQuery(r)
	if sc.User == "" && sc.Agent == "" && sc.Run == "" && r.URL.Query().Get("confirm") != "all" {
		writeError(w, http.StatusBadRequest, "specify user_id, agent_id, or run_id (or ?confirm=all)")
		return
	}
	ids, err := s.store.DeleteMemoriesByScope(r.Context(), sc, "mem0_shim")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if s.opts.Worker != nil {
		for _, id := range ids {
			s.opts.Worker.EnqueueDelete(id)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"message": "Memories deleted successfully", "deleted_count": len(ids)})
}

// handleMem0History returns Mem0-shaped change history for a memory (GET /v1/mem0/memories/{id}/history).
func (s *server) handleMem0History(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	events, err := s.store.ListEvents(r.Context(), id, parseLimit(r, 100))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	history := make([]map[string]any, 0, len(events))
	for _, ev := range events {
		var detail map[string]any
		_ = json.Unmarshal([]byte(ev.DetailJSON), &detail)
		item := map[string]any{
			"id":         fmt.Sprintf("ev_%d", ev.Seq),
			"memory_id":  ev.MemoryID,
			"event":      ev.Action,
			"actor":      ev.Actor,
			"created_at": ev.CreatedAt.UTC().Format(time.RFC3339),
		}
		if v, ok := detail["old_content"]; ok {
			item["old_memory"] = v
		}
		if v, ok := detail["new_content"]; ok {
			item["new_memory"] = v
		} else if v, ok := detail["content"]; ok {
			item["new_memory"] = v
		}
		history = append(history, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": history})
}
