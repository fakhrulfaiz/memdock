package api

import (
	"net/http"
	"strings"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/kb"
)

func (s *server) handleListKBDocs(w http.ResponseWriter, r *http.Request) {
	ns := r.URL.Query().Get("namespace")
	if ns == "" {
		ns = "default"
	}
	docs, err := s.store.ListKBDocuments(r.Context(), ns, parseLimit(r, 100))
	if err != nil {
		writeDomainError(w, err)
		return
	}
	if docs == nil {
		docs = []domain.KBDocument{}
	}
	writeJSON(w, http.StatusOK, map[string]any{"documents": docs})
}

func (s *server) handleIndexKB(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Namespace string `json:"namespace"`
		Path      string `json:"path"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeError(w, http.StatusBadRequest, "path is required")
		return
	}
	if len(s.opts.KBRoots) == 0 {
		writeError(w, http.StatusForbidden, "HTTP KB indexing is disabled; start memdock serve with --kb-root <dir> or use 'memdock kb index'")
		return
	}
	safePath, ok := kb.IsWithinRoots(req.Path, s.opts.KBRoots)
	if !ok {
		writeError(w, http.StatusForbidden, "path is outside configured --kb-root allow-list")
		return
	}
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	stats, err := kb.NewIndexer(s.store).WithEmbedder(s.opts.Embedder).IndexPath(r.Context(), req.Namespace, safePath)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, stats)
}

func (s *server) handleSearchKB(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Namespace string `json:"namespace"`
		Query     string `json:"query"`
		Limit     int    `json:"limit"`
	}
	if err := decodeJSON(w, r, &req, false); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON body")
		return
	}
	if req.Namespace == "" {
		req.Namespace = "default"
	}
	hits, err := kb.NewIndexer(s.store).WithEmbedder(s.opts.Embedder).Search(r.Context(), req.Namespace, req.Query, req.Limit)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"hits": hits})
}

func (s *server) handleDeleteKBDoc(w http.ResponseWriter, r *http.Request) {
	if err := s.store.DeleteKBDocument(r.Context(), r.PathValue("id")); err != nil {
		writeDomainError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"deleted": r.PathValue("id")})
}
