// Package api exposes memdock's native REST API, thin Mem0-compat shim, SSE live events, and embedded Inspector UI.
package api

import (
	"crypto/subtle"
	"net/http"
	"strings"
	"sync"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/ui"
)

// Options configures the HTTP handler.
type Options struct {
	// APIKey, when non-empty, requires "Authorization: Bearer <APIKey>" on /v1/* routes.
	APIKey string
	// MCPHandler, when non-nil, is mounted at /mcp (Streamable HTTP MCP).
	MCPHandler http.Handler
	// Worker, when non-nil, asynchronously embeds new memories, deletes forgotten vectors, and runs Tier-2 extraction.
	Worker *pipeline.Worker
	// Embedder, LLM, and VectorBackend are surfaced dynamically at GET /v1/status for the Inspector UI.
	Embedder      embedder.Embedder
	LLM           llm.Client
	VectorBackend string
	// KBRoots restricts POST /v1/kb/index to explicit allowed directories (empty disables HTTP path indexing).
	KBRoots []string
	// DedupThreshold, when > 0 (e.g. 0.92) and Tier-1 is enabled, rejects/dedups near-duplicate memories by cosine similarity.
	DedupThreshold float64
}

type sseHub struct {
	mu      sync.Mutex
	clients map[chan []byte]struct{}
}

func newSSEHub() *sseHub {
	return &sseHub{clients: make(map[chan []byte]struct{})}
}

func (h *sseHub) subscribe() chan []byte {
	ch := make(chan []byte, 16)
	h.mu.Lock()
	h.clients[ch] = struct{}{}
	h.mu.Unlock()
	return ch
}

func (h *sseHub) unsubscribe(ch chan []byte) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
	close(ch)
}

func (h *sseHub) publish(payload []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.clients {
		select {
		case ch <- payload:
		default: // drop slow subscriber rather than blocking writes
		}
	}
}

type server struct {
	store  domain.Store
	engine *retrieval.Engine
	opts   Options
	hub    *sseHub
}

// NewHandler wires all HTTP routes (UI, native REST, Mem0 shim, SSE, and optional /mcp) onto a Go 1.22+ ServeMux.
func NewHandler(store domain.Store, engine *retrieval.Engine, opts Options) http.Handler {
	s := &server{
		store:  store,
		engine: engine,
		opts:   opts,
		hub:    newSSEHub(),
	}

	mux := http.NewServeMux()

	// Embedded Inspector UI & static assets
	uiHandler := ui.Handler()
	mux.Handle("GET /{$}", uiHandler)
	mux.Handle("GET /static/", uiHandler)

	// Health check (always public)
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	// Native REST API (/v1/*)
	apiMux := http.NewServeMux()
	apiMux.HandleFunc("GET /v1/status", s.handleStatus)
	apiMux.HandleFunc("POST /v1/memories", s.handleAddMemory)
	apiMux.HandleFunc("GET /v1/memories", s.handleListMemories)
	apiMux.HandleFunc("DELETE /v1/memories", s.handleDeleteAllMemories)
	apiMux.HandleFunc("GET /v1/memories/{id}", s.handleGetMemory)
	apiMux.HandleFunc("PATCH /v1/memories/{id}", s.handleUpdateMemory)
	apiMux.HandleFunc("DELETE /v1/memories/{id}", s.handleForgetMemory)
	apiMux.HandleFunc("GET /v1/memories/{id}/history", s.handleMemoryHistory)

	apiMux.HandleFunc("POST /v1/recall", s.handleRecall)
	apiMux.HandleFunc("POST /v1/episodes", s.handleIngestEpisode)
	apiMux.HandleFunc("POST /v1/reflect", s.handleReflect)

	apiMux.HandleFunc("GET /v1/blocks", s.handleListBlocks)
	apiMux.HandleFunc("GET /v1/blocks/{label}", s.handleGetBlock)
	apiMux.HandleFunc("PUT /v1/blocks/{label}", s.handleSetBlock)
	apiMux.HandleFunc("DELETE /v1/blocks/{label}", s.handleDeleteBlock)

	apiMux.HandleFunc("POST /v1/graph/link", s.handleGraphLink)
	apiMux.HandleFunc("POST /v1/graph/edges/{id}/expire", s.handleExpireEdge)
	apiMux.HandleFunc("GET /v1/graph", s.handleQueryGraph)

	apiMux.HandleFunc("GET /v1/events", s.handleListEvents)
	apiMux.HandleFunc("GET /v1/events/stream", s.handleEventsSSE)

	// Knowledge Base (strictly separated from Memory)
	apiMux.HandleFunc("GET /v1/kb/documents", s.handleListKBDocs)
	apiMux.HandleFunc("POST /v1/kb/index", s.handleIndexKB)
	apiMux.HandleFunc("POST /v1/kb/search", s.handleSearchKB)
	apiMux.HandleFunc("DELETE /v1/kb/documents/{id}", s.handleDeleteKBDoc)
	apiMux.HandleFunc("POST /v1/bench", s.handleRunBench)
	apiMux.HandleFunc("POST /v1/playground/chat", s.handlePlaygroundChat)

	// Mem0 v1-compatible shim
	apiMux.HandleFunc("POST /v1/mem0/memories", s.handleMem0Add)
	apiMux.HandleFunc("GET /v1/mem0/memories", s.handleMem0List)
	apiMux.HandleFunc("DELETE /v1/mem0/memories", s.handleMem0DeleteAll)
	apiMux.HandleFunc("POST /v1/mem0/memories/search", s.handleMem0Search)
	apiMux.HandleFunc("GET /v1/mem0/memories/{id}", s.handleMem0Get)
	apiMux.HandleFunc("PUT /v1/mem0/memories/{id}", s.handleMem0Update)
	apiMux.HandleFunc("DELETE /v1/mem0/memories/{id}", s.handleMem0Delete)
	apiMux.HandleFunc("GET /v1/mem0/memories/{id}/history", s.handleMem0History)

	// Cross-origin protection (Go stdlib) prevents browser CSRF / simple-POST poisoning on localhost.
	csrf := http.NewCrossOriginProtection()
	mux.Handle("/v1/", csrf.Handler(s.authMiddleware(apiMux)))

	if opts.MCPHandler != nil {
		mux.Handle("/mcp", s.authMiddleware(opts.MCPHandler))
	}

	return mux
}

func (s *server) authMiddleware(next http.Handler) http.Handler {
	if s.opts.APIKey == "" {
		return next
	}
	want := []byte(s.opts.APIKey)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if got == r.Header.Get("Authorization") || subtle.ConstantTimeCompare([]byte(got), want) != 1 {
			writeError(w, http.StatusUnauthorized, "missing or invalid bearer token")
			return
		}
		next.ServeHTTP(w, r)
	})
}
