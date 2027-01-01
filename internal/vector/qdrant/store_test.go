package qdrant_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/embedder"
	"github.com/fakhrulfaiz/agent-memory/internal/vector"
	"github.com/fakhrulfaiz/agent-memory/internal/vector/qdrant"
)

func TestQdrantStoreHTTPAdapter(t *testing.T) {
	created := false
	upserted := false

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("api-key") != "qkey" {
			t.Errorf("missing qdrant api-key")
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/collections/test_col":
			if !created {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": map[string]any{"config": map[string]any{"params": map[string]any{"vectors": map[string]any{"size": 3}}}},
			})
		case r.Method == http.MethodPut && r.URL.Path == "/collections/test_col":
			created = true
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true})
		case r.Method == http.MethodPut && r.URL.Path == "/collections/test_col/points":
			upserted = true
			_ = json.NewEncoder(w).Encode(map[string]any{"result": map[string]any{"status": "completed"}})
		case r.Method == http.MethodPost && r.URL.Path == "/collections/test_col/points/search":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"result": []map[string]any{
					{"score": 0.98, "payload": map[string]any{"memory_id": "mem_abc"}},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ts.Close()

	qs := qdrant.New(ts.URL, "qkey", "test_col")
	ctx := context.Background()

	if err := qs.EnsureModel(ctx, embedder.Info{Provider: "openai", Model: "small", Dim: 3}); err != nil {
		t.Fatalf("EnsureModel: %v", err)
	}
	if !created {
		t.Fatalf("expected collection to be auto-created")
	}
	if err := qs.Upsert(ctx, "mem_abc", []float32{1, 0, 0}, vector.Metadata{Scope: domain.Scope{Namespace: "work"}}); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if !upserted {
		t.Fatalf("expected point upsert")
	}
	hits, err := qs.Search(ctx, []float32{1, 0, 0}, vector.Filter{Scope: domain.Scope{Namespace: "work"}}, 5)
	if err != nil || len(hits) != 1 || hits[0].ID != "mem_abc" {
		t.Fatalf("expected mem_abc search hit, got %+v err=%v", hits, err)
	}
}
