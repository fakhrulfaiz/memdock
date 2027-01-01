package api

import (
	"net/http"
	"strings"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

type mem0Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type mem0AddReq struct {
	Messages  []mem0Message `json:"messages"`
	UserID    string        `json:"user_id"`
	AgentID   string        `json:"agent_id"`
	Namespace string        `json:"namespace"`
}

// handleMem0Add provides a thin Mem0-compatible write shim (/v1/mem0/memories).
func (s *server) handleMem0Add(w http.ResponseWriter, r *http.Request) {
	var req mem0AddReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	scope := domain.Scope{
		Namespace: req.Namespace,
		User:      req.UserID,
		Agent:     req.AgentID,
	}.Normalize()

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
			if s.opts.Worker.LLMEnabled() {
				s.opts.Worker.EnqueueExtract(mem)
			}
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
	Query     string `json:"query"`
	UserID    string `json:"user_id"`
	AgentID   string `json:"agent_id"`
	Namespace string `json:"namespace"`
	Limit     int    `json:"limit"`
}

// handleMem0Search provides a thin Mem0-compatible search shim (/v1/mem0/memories/search).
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
		},
		Limit:     req.Limit,
		Reinforce: true,
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	results := make([]map[string]any, 0, len(hits))
	for _, h := range hits {
		results = append(results, map[string]any{
			"id":     h.Memory.ID,
			"memory": h.Memory.Content,
			"score":  h.Score.FinalScore,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}
