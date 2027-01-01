package pipeline_test

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/embedder"
	"github.com/fakhrulfaiz/agent-memory/internal/pipeline"
	"github.com/fakhrulfaiz/agent-memory/internal/retrieval"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
	"github.com/fakhrulfaiz/agent-memory/internal/vector/embedded"
)

type fakeEmbedder struct{}

func (fakeEmbedder) Info() embedder.Info {
	return embedder.Info{Provider: "fake", Model: "test-3d", Dim: 3}
}

func (fakeEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i, t := range texts {
		low := strings.ToLower(t)
		switch {
		case strings.Contains(low, "database") || strings.Contains(low, "postgres") || strings.Contains(low, "sql"):
			out[i] = []float32{1, 0, 0}
		case strings.Contains(low, "frontend") || strings.Contains(low, "css"):
			out[i] = []float32{0, 1, 0}
		default:
			out[i] = []float32{0, 0, 1}
		}
	}
	return out, nil
}

func TestReindexAndThreeWayHybridRecall(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "hybrid.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	// Semantic-only hit: query "database" does NOT share any word with "Postgres storage layer"!
	m1, _, _ := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "default"},
		Content: "Postgres storage layer handles billing",
	}, "")
	_, _, _ = db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "default"},
		Content: "Frontend CSS tokens use dark theme",
	}, "")

	vs, err := embedded.New(db.SQL())
	if err != nil {
		t.Fatalf("embedded store: %v", err)
	}

	w := pipeline.NewWorker(db, fakeEmbedder{}, vs)
	n, err := w.ReindexAll(ctx)
	if err != nil || n != 2 {
		t.Fatalf("ReindexAll: n=%d err=%v", n, err)
	}

	eng := retrieval.NewEngine(db).WithVector(fakeEmbedder{}, vs)
	results, err := eng.Recall(ctx, domain.RecallQuery{
		Query: "database",
		Scope: domain.Scope{Namespace: "default"},
		Limit: 5,
	})
	if err != nil || len(results) == 0 {
		t.Fatalf("expected vector recall hit for 'database', got %+v err=%v", results, err)
	}
	if results[0].Memory.ID != m1.ID || results[0].Score.VectorRank != 1 {
		t.Fatalf("expected m1 ranked #1 by VectorRank, got %+v", results[0])
	}
}
