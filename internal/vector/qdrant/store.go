// Package qdrant implements vector.Store against an external Qdrant server using pure net/http (zero gRPC bloat).
package qdrant

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/vector"
)

var _ vector.Store = (*Store)(nil)

// Store talks to Qdrant's REST API (/collections/{name}/points...).
type Store struct {
	baseURL    string
	apiKey     string
	collection string
	client     *http.Client

	mu      sync.RWMutex
	dim     int
	ensured bool
}

// New creates a Qdrant REST VectorStore adapter.
func New(baseURL, apiKey, collection string) *Store {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = "http://127.0.0.1:6333"
	}
	if collection == "" {
		collection = "memdock_memories"
	}
	return &Store{
		baseURL:    baseURL,
		apiKey:     apiKey,
		collection: collection,
		client:     &http.Client{Timeout: 30 * time.Second},
	}
}

func (s *Store) BackendName() string { return "qdrant" }
func (s *Store) Close() error        { return nil }

// pointUUID derives a deterministic RFC-4122-shaped UUID string from a memdock ID
// (Qdrant point IDs require unsigned int64 or UUID).
func pointUUID(id string) string {
	sum := sha256.Sum256([]byte(id))
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

func (s *Store) doJSON(ctx context.Context, method, path string, body any, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, s.baseURL+path, reader)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.apiKey != "" {
		req.Header.Set("api-key", s.apiKey)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return 0, fmt.Errorf("qdrant %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		if out != nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, out); err != nil {
				return resp.StatusCode, fmt.Errorf("decode qdrant response: %w", err)
			}
		}
		return resp.StatusCode, nil
	}
	return resp.StatusCode, fmt.Errorf("qdrant %s %s HTTP %d: %s", method, path, resp.StatusCode, strings.TrimSpace(string(raw)))
}

func (s *Store) EnsureModel(ctx context.Context, info embedder.Info) error {
	if info.Dim <= 0 {
		return nil
	}
	s.mu.RLock()
	if s.ensured && s.dim == info.Dim {
		s.mu.RUnlock()
		return nil
	}
	s.mu.RUnlock()

	var existing struct {
		Result struct {
			Config struct {
				Params struct {
					Vectors struct {
						Size int `json:"size"`
					} `json:"vectors"`
				} `json:"params"`
			} `json:"config"`
		} `json:"result"`
	}
	status, err := s.doJSON(ctx, http.MethodGet, "/collections/"+s.collection, nil, &existing)
	if status == http.StatusNotFound {
		_, err = s.doJSON(ctx, http.MethodPut, "/collections/"+s.collection, map[string]any{
			"vectors": map[string]any{
				"size":     info.Dim,
				"distance": "Cosine",
			},
		}, nil)
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.dim = info.Dim
		s.ensured = true
		s.mu.Unlock()
		return nil
	}
	if err != nil {
		return err
	}
	gotDim := existing.Result.Config.Params.Vectors.Size
	if gotDim > 0 && gotDim != info.Dim {
		return fmt.Errorf("%w: qdrant collection %q has %d-dim, configured %d-dim",
			vector.ErrDimensionMismatch, s.collection, gotDim, info.Dim)
	}
	s.mu.Lock()
	s.dim = info.Dim
	s.ensured = true
	s.mu.Unlock()
	return nil
}

func (s *Store) Reset(ctx context.Context, info embedder.Info) error {
	status, err := s.doJSON(ctx, http.MethodDelete, "/collections/"+s.collection, nil, nil)
	if err != nil && status != http.StatusNotFound {
		return fmt.Errorf("delete qdrant collection: %w", err)
	}
	s.mu.Lock()
	s.ensured = false
	s.dim = 0
	s.mu.Unlock()
	return s.EnsureModel(ctx, info)
}

func (s *Store) Upsert(ctx context.Context, id string, vec []float32, meta vector.Metadata) error {
	meta.Scope = meta.Scope.Normalize()
	_, err := s.doJSON(ctx, http.MethodPut, "/collections/"+s.collection+"/points?wait=true", map[string]any{
		"points": []map[string]any{
			{
				"id":     pointUUID(id),
				"vector": vec,
				"payload": map[string]any{
					"memory_id":     id,
					"namespace":     meta.Scope.Namespace,
					"scope_user":    meta.Scope.User,
					"scope_project": meta.Scope.Project,
					"scope_agent":   meta.Scope.Agent,
					"scope_run":     meta.Scope.Run,
				},
			},
		},
	}, nil)
	return err
}

func (s *Store) Delete(ctx context.Context, id string) error {
	_, err := s.doJSON(ctx, http.MethodPost, "/collections/"+s.collection+"/points/delete?wait=true", map[string]any{
		"points": []string{pointUUID(id)},
	}, nil)
	return err
}

func (s *Store) Search(ctx context.Context, vec []float32, filter vector.Filter, k int) ([]vector.ScoredID, error) {
	if len(vec) == 0 || k <= 0 {
		return nil, nil
	}
	scope := filter.Scope.Normalize()
	must := []map[string]any{
		{"key": "namespace", "match": map[string]any{"value": scope.Namespace}},
	}
	if scope.User != "" {
		must = append(must, map[string]any{"key": "scope_user", "match": map[string]any{"value": scope.User}})
	}
	if scope.Project != "" {
		must = append(must, map[string]any{"key": "scope_project", "match": map[string]any{"value": scope.Project}})
	}
	if scope.Agent != "" {
		must = append(must, map[string]any{"key": "scope_agent", "match": map[string]any{"value": scope.Agent}})
	}
	if scope.Run != "" {
		must = append(must, map[string]any{"key": "scope_run", "match": map[string]any{"value": scope.Run}})
	}

	var out struct {
		Result []struct {
			Score   float64        `json:"score"`
			Payload map[string]any `json:"payload"`
		} `json:"result"`
	}
	_, err := s.doJSON(ctx, http.MethodPost, "/collections/"+s.collection+"/points/search", map[string]any{
		"vector":       vec,
		"limit":        k,
		"with_payload": true,
		"filter":       map[string]any{"must": must},
	}, &out)
	if err != nil {
		return nil, err
	}

	hits := make([]vector.ScoredID, 0, len(out.Result))
	for _, r := range out.Result {
		if id, ok := r.Payload["memory_id"].(string); ok && id != "" {
			hits = append(hits, vector.ScoredID{ID: id, Score: r.Score})
		}
	}
	return hits, nil
}
