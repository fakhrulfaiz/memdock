package embedded_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/embedder"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
	"github.com/fakhrulfaiz/agent-memory/internal/vector"
	"github.com/fakhrulfaiz/agent-memory/internal/vector/embedded"
)

func TestEmbeddedVectorStoreLifecycleAndDimensionGuard(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "vec.db")
	db, err := sqlite.Open(dbPath)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	m1, _, _ := db.AddMemory(ctx, domain.Memory{Scope: domain.Scope{Namespace: "work"}, Content: "Go services"}, "")
	m2, _, _ := db.AddMemory(ctx, domain.Memory{Scope: domain.Scope{Namespace: "work"}, Content: "SQLite WAL"}, "")
	m3, _, _ := db.AddMemory(ctx, domain.Memory{Scope: domain.Scope{Namespace: "personal"}, Content: "Go hobbies"}, "")

	vs, err := embedded.New(db.SQL())
	if err != nil {
		t.Fatalf("new embedded store: %v", err)
	}
	if err := vs.EnsureModel(ctx, embedder.Info{Provider: "ollama", Model: "nomic", Dim: 3}); err != nil {
		t.Fatalf("EnsureModel: %v", err)
	}

	_ = vs.Upsert(ctx, m1.ID, []float32{1, 0, 0}, vector.Metadata{Scope: m1.Scope})
	_ = vs.Upsert(ctx, m2.ID, []float32{0, 1, 0}, vector.Metadata{Scope: m2.Scope})
	_ = vs.Upsert(ctx, m3.ID, []float32{1, 0, 0}, vector.Metadata{Scope: m3.Scope})

	// Scope-filtered search returns m1 first and excludes m3 (personal namespace).
	hits, err := vs.Search(ctx, []float32{0.9, 0.1, 0}, vector.Filter{Scope: domain.Scope{Namespace: "work"}}, 5)
	if err != nil || len(hits) != 2 || hits[0].ID != m1.ID {
		t.Fatalf("expected [m1, m2] in work namespace, got %+v err=%v", hits, err)
	}

	// Dimension mismatch fails loudly.
	if err := vs.EnsureModel(ctx, embedder.Info{Provider: "openai", Model: "text-3", Dim: 1536}); !errors.Is(err, vector.ErrDimensionMismatch) {
		t.Fatalf("expected ErrDimensionMismatch, got %v", err)
	}

	// Reopening reloads persisted BLOBs cleanly.
	vs2, err := embedded.New(db.SQL())
	if err != nil {
		t.Fatalf("reload embedded store: %v", err)
	}
	hits2, err := vs2.Search(ctx, []float32{0, 1, 0}, vector.Filter{Scope: domain.Scope{Namespace: "work"}}, 1)
	if err != nil || len(hits2) != 1 || hits2[0].ID != m2.ID {
		t.Fatalf("expected m2 after reload, got %+v err=%v", hits2, err)
	}

	// Reset allows switching dimensions cleanly.
	if err := vs2.Reset(ctx, embedder.Info{Provider: "openai", Model: "text-3", Dim: 4}); err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if err := vs2.Upsert(ctx, m1.ID, []float32{1, 0, 0, 0}, vector.Metadata{Scope: m1.Scope}); err != nil {
		t.Fatalf("Upsert after reset: %v", err)
	}
}
