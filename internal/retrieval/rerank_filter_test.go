package retrieval_test

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

type fakeReranker struct {
	prefer string
	fail   bool
}

func (f fakeReranker) Rerank(_ context.Context, _ string, docs []string) ([]float64, error) {
	if f.fail {
		return nil, errors.New("reranker unavailable")
	}
	scores := make([]float64, len(docs))
	for i, d := range docs {
		if strings.Contains(strings.ToLower(d), strings.ToLower(f.prefer)) {
			scores[i] = 0.95
		} else {
			scores[i] = 0.10
		}
	}
	return scores, nil
}

func TestRecallMetadataFilterTTLAndReranker(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "memdock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	past := time.Now().UTC().Add(-10 * time.Minute)
	_, _, _ = db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: "default", User: "faiz", Run: "r1"},
		Content:    "Kubernetes staging cluster uses k3s",
		Categories: []string{"infra"},
		Metadata:   map[string]any{"env": "staging"},
	}, "")
	target, _, _ := db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: "default", User: "faiz", Run: "r1"},
		Content:    "Kubernetes production cluster uses GKE Autopilot",
		Categories: []string{"infra"},
		Metadata:   map[string]any{"env": "prod"},
	}, "")
	_, _, _ = db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: "default", User: "faiz", Run: "r1"},
		Content:    "Expired Kubernetes note",
		Categories: []string{"infra"},
		Metadata:   map[string]any{"env": "prod"},
		ExpiresAt:  &past,
	}, "")

	// Metadata filter + TTL exclusion
	eng := retrieval.NewEngine(db)
	hits, err := eng.Recall(ctx, domain.RecallQuery{
		Query:    "Kubernetes cluster",
		Scope:    domain.Scope{Namespace: "default", User: "faiz", Run: "r1"},
		Category: "infra",
		Filters:  map[string]any{"env": "prod"},
	})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(hits) != 1 || hits[0].Memory.ID != target.ID {
		t.Fatalf("expected only prod non-expired hit, got %+v", hits)
	}

	// Reranker reorders + MinScore cuts off low-scoring candidate
	engRerank := retrieval.NewEngine(db).WithReranker(fakeReranker{prefer: "Autopilot"})
	ranked, err := engRerank.Recall(ctx, domain.RecallQuery{
		Query:    "Kubernetes cluster",
		Scope:    domain.Scope{Namespace: "default", User: "faiz", Run: "r1"},
		MinScore: 0.5,
	})
	if err != nil {
		t.Fatalf("recall with reranker: %v", err)
	}
	if len(ranked) != 1 || ranked[0].Memory.ID != target.ID || ranked[0].Score.RerankScore < 0.9 {
		t.Fatalf("expected reranked Autopilot hit only, got %+v", ranked)
	}

	// Graceful fallback when reranker errors
	engFail := retrieval.NewEngine(db).WithReranker(fakeReranker{fail: true})
	fallback, err := engFail.Recall(ctx, domain.RecallQuery{
		Query: "Kubernetes cluster",
		Scope: domain.Scope{Namespace: "default", User: "faiz", Run: "r1"},
	})
	if err != nil || len(fallback) != 2 {
		t.Fatalf("expected graceful fallback to 2 BM25 hits, got %+v err=%v", fallback, err)
	}
}
