package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

const maxJSONBodyBytes = 1 << 20 // 1 MiB

func decodeJSON(w http.ResponseWriter, r *http.Request, dst any, allowEmpty bool) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	err := json.NewDecoder(r.Body).Decode(dst)
	if allowEmpty && errors.Is(err, io.EOF) {
		return nil
	}
	return err
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

func writeDomainError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, domain.ErrVersionConflict), errors.Is(err, domain.ErrImmutable), errors.Is(err, vector.ErrDimensionMismatch):
		writeError(w, http.StatusConflict, err.Error())
	case errors.Is(err, domain.ErrBlockTooLarge), errors.Is(err, domain.ErrInvalidInput):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, err.Error())
	}
}

func scopeFromQuery(r *http.Request) domain.Scope {
	q := r.URL.Query()
	return domain.Scope{
		Namespace: q.Get("namespace"),
		User:      q.Get("user"),
		Project:   q.Get("project"),
		Agent:     q.Get("agent"),
		Run:       q.Get("run"),
	}.Normalize()
}

func parseLimit(r *http.Request, def int) int {
	if s := r.URL.Query().Get("limit"); s != "" {
		if n, err := strconv.Atoi(s); err == nil && n > 0 && n <= 500 {
			return n
		}
	}
	return def
}

type addMemoryReq struct {
	Content      string            `json:"content"`
	Type         domain.MemoryType `json:"type"`
	Summary      string            `json:"summary"`
	Scope        domain.Scope      `json:"scope"`
	SourceType   string            `json:"source_type"`
	SourceRef    string            `json:"source_ref"`
	Metadata     map[string]any    `json:"metadata"`
	Categories   []string          `json:"categories"`
	Immutable    bool              `json:"immutable"`
	ExpiresAt    *time.Time        `json:"expires_at"`
	Importance   float64           `json:"importance"`
	Confidence   float64           `json:"confidence"`
	Stability    float64           `json:"stability"`
	SupersedesID string            `json:"supersedes_id"`
}

func (s *server) handleStatus(w http.ResponseWriter, _ *http.Request) {
	tier := "tier0"
	if s.opts.Worker != nil && s.opts.Worker.LLMEnabled() {
		tier = "tier2_llm"
	} else if s.opts.Worker != nil && s.opts.Worker.Enabled() {
		tier = "tier1_vector"
	}
	vecBackend := s.opts.VectorBackend
	if vecBackend == "" {
		vecBackend = "none"
	}
	var embInfo *embedder.Info
	if s.opts.Embedder != nil {
		info := s.opts.Embedder.Info()
		embInfo = &info
	}
	var llmInfo *llm.Info
	if s.opts.LLM != nil {
		info := s.opts.LLM.Info()
		llmInfo = &info
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"tier":           tier,
		"vector_backend": vecBackend,
		"embedder":       embInfo,
		"llm":            llmInfo,
	})
}

type ingestEpisodeReq struct {
	Transcript   string         `json:"transcript"`
	Scope        domain.Scope   `json:"scope"`
	SourceRef    string         `json:"source_ref"`
	CustomPrompt string         `json:"custom_prompt"`
	Metadata     map[string]any `json:"metadata"`
	Categories   []string       `json:"categories"`
	Immutable    bool           `json:"immutable"`
	ExpiresAt    *time.Time     `json:"expires_at"`
	Wait         bool           `json:"wait"`
}

func (s *server) handleIngestEpisode(w http.ResponseWriter, r *http.Request) {
	var req ingestEpisodeReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	mem, dedup, err := s.store.AddMemory(r.Context(), domain.Memory{
		Scope:      req.Scope,
		Type:       domain.MemoryEpisodic,
		Content:    req.Transcript,
		SourceType: "transcript",
		SourceRef:  req.SourceRef,
		Metadata:   req.Metadata,
		Categories: req.Categories,
		Immutable:  req.Immutable,
		ExpiresAt:  req.ExpiresAt,
	}, "")
	if err != nil {
		writeDomainError(w, err)
		return
	}
	opts := pipeline.ExtractOptions{
		CustomPrompt: req.CustomPrompt,
		Metadata:     req.Metadata,
		Categories:   req.Categories,
		Immutable:    req.Immutable,
		ExpiresAt:    req.ExpiresAt,
	}
	wait := req.Wait || r.URL.Query().Get("wait") == "true"
	mode := "tier0_stored"
	if !dedup && s.opts.Worker != nil {
		s.opts.Worker.EnqueueEmbed(mem)
		if s.opts.Worker.LLMEnabled() {
			if wait {
				extractRes, err := s.opts.Worker.ExtractEpisodeWithOptions(r.Context(), mem, opts)
				if err != nil {
					writeDomainError(w, err)
					return
				}
				writeJSON(w, http.StatusCreated, map[string]any{"memory": mem, "mode": "tier2_extracted", "extraction": extractRes})
				return
			}
			s.opts.Worker.EnqueueExtractWithOptions(mem, opts)
			mode = "tier2_queued"
		}
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"memory": mem, "mode": mode})
}

type reflectReq struct {
	Scope domain.Scope `json:"scope"`
	Limit int          `json:"limit"`
}

func (s *server) handleReflect(w http.ResponseWriter, r *http.Request) {
	if s.opts.Worker == nil || !s.opts.Worker.LLMEnabled() {
		writeError(w, http.StatusNotImplemented, "reflection requires an LLM (--llm openai|ollama)")
		return
	}
	var req reflectReq
	if err := decodeJSON(w, r, &req, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	qScope := scopeFromQuery(r)
	if req.Scope.Namespace == "" {
		req.Scope.Namespace = qScope.Namespace
	}
	if req.Scope.User == "" {
		req.Scope.User = qScope.User
	}
	if req.Scope.Project == "" {
		req.Scope.Project = qScope.Project
	}
	if req.Scope.Agent == "" {
		req.Scope.Agent = qScope.Agent
	}
	if req.Scope.Run == "" {
		req.Scope.Run = qScope.Run
	}
	if req.Limit > 100 {
		req.Limit = 100
	}
	insights, err := s.opts.Worker.Reflect(r.Context(), req.Scope, req.Limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"insights": insights})
}

func (s *server) handleAddMemory(w http.ResponseWriter, r *http.Request) {
	var req addMemoryReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	// Optional Tier-1 cosine near-duplicate guard (when --dedup-threshold > 0 and embedder is enabled).
	if s.opts.DedupThreshold > 0 && req.SupersedesID == "" && s.opts.Worker != nil && s.opts.Worker.Enabled() {
		wantScope := req.Scope.Normalize()
		if dupID, _, err := s.opts.Worker.FindNearDuplicate(r.Context(), wantScope, req.Content, s.opts.DedupThreshold); err == nil && dupID != "" {
			if existing, err := s.store.GetMemory(r.Context(), dupID); err == nil &&
				existing.Scope == wantScope &&
				existing.ExpiredAt == nil &&
				(existing.ExpiresAt == nil || existing.ExpiresAt.After(time.Now().UTC())) {
				writeJSON(w, http.StatusOK, map[string]any{"memory": existing, "deduplicated": true, "near_duplicate": true})
				return
			}
		}
	}
	mem, dedup, err := s.store.AddMemory(r.Context(), domain.Memory{
		Scope:      req.Scope,
		Type:       req.Type,
		Content:    req.Content,
		Summary:    req.Summary,
		SourceType: req.SourceType,
		SourceRef:  req.SourceRef,
		Metadata:   req.Metadata,
		Categories: req.Categories,
		Immutable:  req.Immutable,
		ExpiresAt:  req.ExpiresAt,
		Importance: req.Importance,
		Confidence: req.Confidence,
		Stability:  req.Stability,
	}, req.SupersedesID)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if !dedup {
		if s.opts.Worker != nil {
			s.opts.Worker.EnqueueEmbed(mem)
			if req.SupersedesID != "" {
				s.opts.Worker.EnqueueDelete(req.SupersedesID)
			}
		}
		if b, err := json.Marshal(map[string]any{"event": "memory.added", "id": mem.ID, "namespace": mem.Scope.Namespace}); err == nil {
			s.hub.publish(b)
		}
	}
	writeJSON(w, http.StatusCreated, map[string]any{"memory": mem, "deduplicated": dedup})
}

func (s *server) handleListMemories(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	list, err := s.store.ListMemories(r.Context(), domain.MemoryFilter{
		Scope:          scopeFromQuery(r),
		Type:           domain.MemoryType(q.Get("type")),
		Category:       q.Get("category"),
		IncludeExpired: q.Get("include_expired") == "true",
		Limit:          parseLimit(r, 50),
	})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if list == nil {
		list = []domain.Memory{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"memories": list})
}

type updateMemoryReq struct {
	Content    *string        `json:"content"`
	Summary    *string        `json:"summary"`
	Metadata   map[string]any `json:"metadata"`
	Categories []string       `json:"categories"`
	Importance *float64       `json:"importance"`
	ExpiresAt  *time.Time     `json:"expires_at"`
	ClearTTL   bool           `json:"clear_ttl"`
	Actor      string         `json:"actor"`
}

func (s *server) handleUpdateMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req updateMemoryReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	updated, err := s.store.UpdateMemory(r.Context(), id, domain.MemoryPatch{
		Content:    req.Content,
		Summary:    req.Summary,
		Metadata:   req.Metadata,
		Categories: req.Categories,
		Importance: req.Importance,
		ExpiresAt:  req.ExpiresAt,
		ClearTTL:   req.ClearTTL,
	}, req.Actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if s.opts.Worker != nil && req.Content != nil {
		s.opts.Worker.EnqueueEmbed(updated)
	}
	if b, err := json.Marshal(map[string]any{"event": "memory.updated", "id": updated.ID, "namespace": updated.Scope.Namespace}); err == nil {
		s.hub.publish(b)
	}
	writeJSON(w, http.StatusOK, map[string]any{"memory": updated})
}

func (s *server) handleDeleteAllMemories(w http.ResponseWriter, r *http.Request) {
	sc := scopeFromQuery(r)
	confirmAll := r.URL.Query().Get("confirm") == "all"
	if sc.User == "" && sc.Project == "" && sc.Agent == "" && sc.Run == "" && !confirmAll {
		writeError(w, http.StatusBadRequest, "refusing unscoped delete_all: specify user, project, agent, or run (or pass ?confirm=all)")
		return
	}
	actor := r.URL.Query().Get("actor")
	ids, err := s.store.DeleteMemoriesByScope(r.Context(), sc, actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if s.opts.Worker != nil {
		for _, id := range ids {
			s.opts.Worker.EnqueueDelete(id)
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{"deleted_count": len(ids), "deleted_ids": ids})
}

func (s *server) handleMemoryHistory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	events, err := s.store.ListEvents(r.Context(), id, parseLimit(r, 100))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if events == nil {
		events = []domain.MemoryEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"memory_id": id, "history": events})
}

func (s *server) handleGetMemory(w http.ResponseWriter, r *http.Request) {
	m, err := s.store.GetMemory(r.Context(), r.PathValue("id"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, m)
}

func (s *server) handleForgetMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	actor := r.URL.Query().Get("actor")
	if err := s.store.ForgetMemory(r.Context(), id, actor); err != nil {
		writeDomainError(w, err)
		return
	}
	if s.opts.Worker != nil {
		s.opts.Worker.EnqueueDelete(id)
	}
	if b, err := json.Marshal(map[string]any{"event": "memory.forgotten", "id": id}); err == nil {
		s.hub.publish(b)
	}
	writeJSON(w, http.StatusOK, map[string]any{"forgotten": id})
}

func (s *server) handleRecall(w http.ResponseWriter, r *http.Request) {
	var q domain.RecallQuery
	if err := decodeJSON(w, r, &q, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	results, err := s.engine.Recall(r.Context(), q)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if results == nil {
		results = []domain.RecallResult{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"results": results})
}

func (s *server) handleListBlocks(w http.ResponseWriter, r *http.Request) {
	blocks, err := s.store.ListBlocks(r.Context(), scopeFromQuery(r))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if blocks == nil {
		blocks = []domain.WorkingBlock{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"blocks": blocks})
}

func (s *server) handleGetBlock(w http.ResponseWriter, r *http.Request) {
	b, err := s.store.GetBlock(r.Context(), scopeFromQuery(r), r.PathValue("label"))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

type setBlockReq struct {
	Scope           domain.Scope `json:"scope"`
	Content         string       `json:"content"`
	MaxChars        int          `json:"max_chars"`
	ExpectedVersion int          `json:"expected_version"`
}

func (s *server) handleSetBlock(w http.ResponseWriter, r *http.Request) {
	var req setBlockReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	qScope := scopeFromQuery(r)
	if req.Scope.Namespace == "" {
		req.Scope.Namespace = qScope.Namespace
	}
	if req.Scope.User == "" {
		req.Scope.User = qScope.User
	}
	if req.Scope.Project == "" {
		req.Scope.Project = qScope.Project
	}
	if req.Scope.Agent == "" {
		req.Scope.Agent = qScope.Agent
	}
	if req.Scope.Run == "" {
		req.Scope.Run = qScope.Run
	}
	b, err := s.store.SetBlock(r.Context(), req.Scope, r.PathValue("label"), req.Content, req.MaxChars, req.ExpectedVersion)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *server) handleDeleteBlock(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteBlock(r.Context(), scopeFromQuery(r), r.PathValue("label")); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": r.PathValue("label")})
}

type graphLinkReq struct {
	Namespace      string     `json:"namespace"`
	Source         string     `json:"source"`
	SourceType     string     `json:"source_type"`
	Target         string     `json:"target"`
	TargetType     string     `json:"target_type"`
	Relation       string     `json:"relation"`
	FactText       string     `json:"fact_text"`
	SourceMemoryID string     `json:"source_memory_id"`
	Weight         float64    `json:"weight"`
	ValidFrom      *time.Time `json:"valid_from"`
}

func (s *server) handleGraphLink(w http.ResponseWriter, r *http.Request) {
	var req graphLinkReq
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Target) == "" || strings.TrimSpace(req.Relation) == "" {
		writeError(w, http.StatusBadRequest, "source, target, and relation are required")
		return
	}
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	src, err := s.store.UpsertEntity(r.Context(), domain.Entity{Namespace: req.Namespace, Name: req.Source, Type: req.SourceType})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	dst, err := s.store.UpsertEntity(r.Context(), domain.Entity{Namespace: req.Namespace, Name: req.Target, Type: req.TargetType})
	if err != nil {
		writeDomainError(w, err)
		return
	}
	ed := domain.Edge{
		Namespace:      req.Namespace,
		SourceEntityID: src.ID,
		TargetEntityID: dst.ID,
		Relation:       req.Relation,
		FactText:       req.FactText,
		SourceMemoryID: req.SourceMemoryID,
		Weight:         req.Weight,
	}
	if req.ValidFrom != nil {
		ed.ValidFrom = *req.ValidFrom
	}
	created, err := s.store.AddEdge(r.Context(), ed)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"source": src, "target": dst, "edge": created})
}

func (s *server) handleExpireEdge(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ValidTo *time.Time `json:"valid_to"`
	}
	if err := decodeJSON(w, r, &body, true); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	vt := time.Now().UTC()
	if body.ValidTo != nil {
		vt = *body.ValidTo
	}
	if err := s.store.ExpireEdge(r.Context(), r.PathValue("id"), vt); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"expired": r.PathValue("id")})
}

func (s *server) handleQueryGraph(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	if ns == "" {
		ns = "default"
	}
	var asOf *time.Time
	if raw := r.URL.Query().Get("as_of"); raw != "" {
		t, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "as_of must be RFC3339 timestamp")
			return
		}
		asOf = &t
	}
	entities, edges, err := s.store.QueryGraph(r.Context(), ns, asOf)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if entities == nil {
		entities = []domain.Entity{}
	}
	if edges == nil {
		edges = []domain.Edge{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"entities": entities, "edges": edges})
}

func (s *server) handleListEvents(w http.ResponseWriter, r *http.Request) {
	events, err := s.store.ListEvents(r.Context(), r.URL.Query().Get("memory_id"), parseLimit(r, 50))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if events == nil {
		events = []domain.MemoryEvent{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *server) handleEventsSSE(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, http.StatusInternalServerError, "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	ch := s.hub.subscribe()
	defer s.hub.unsubscribe(ch)

	if _, err := fmt.Fprintf(w, "event: ready\ndata: {}\n\n"); err != nil {
		return
	}
	flusher.Flush()

	for {
		select {
		case <-r.Context().Done():
			return
		case msg := <-ch:
			if _, err := fmt.Fprintf(w, "data: %s\n\n", msg); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
