package retrieval_test

import (
	"context"
	"math"
	"path/filepath"
	"testing"
	"time"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/retrieval"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func openTestEngine(t *testing.T) (*sqlite.DB, *retrieval.Engine) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "retrieval.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, retrieval.NewEngine(db)
}

func TestSanitizeFTSQuery(t *testing.T) {
	db, _ := openTestEngine(t)
	ctx := context.Background()

	_, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "default"},
		Content: "C++ template metaprogramming and foo-bar:baz",
	}, "")
	if err != nil {
		t.Fatalf("add memory: %v", err)
	}

	tricky := []string{
		"C++ template",
		"foo-bar:baz",
		`"unbalanced quote`,
		"AND OR NOT NEAR",
		"",
		"   !!!   ",
	}
	for _, raw := range tricky {
		sanitized := retrieval.SanitizeFTSQuery(raw)
		if sanitized == "" {
			continue
		}
		if _, err := db.SearchMemoriesFTS(ctx, domain.Scope{Namespace: "default"}, "", sanitized, false, 5); err != nil {
			t.Fatalf("FTS5 failed for raw=%q sanitized=%q: %v", raw, sanitized, err)
		}
	}
}

func TestEbbinghausDecay(t *testing.T) {
	base := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	if got := retrieval.EbbinghausDecay(base, base, 7.0); got != 1.0 {
		t.Fatalf("0 days elapsed: want 1.0, got %v", got)
	}
	half := retrieval.EbbinghausDecay(base, base.Add(7*24*time.Hour), 7.0)
	if math.Abs(half-0.5) > 0.001 {
		t.Fatalf("7 days elapsed (half-life 7): want ~0.5, got %v", half)
	}
	safe := retrieval.EbbinghausDecay(base, base.Add(24*time.Hour), -5.0)
	if math.IsNaN(safe) || safe <= 0 || safe >= 1 {
		t.Fatalf("invalid stability fallback: got %v", safe)
	}
}

func TestRecallFusesLexicalAndGraphPPR(t *testing.T) {
	db, eng := openTestEngine(t)
	ctx := context.Background()
	scope := domain.Scope{Namespace: "default"}

	m1, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   scope,
		Content: "Alice owns the billing roadmap",
	}, "")
	if err != nil {
		t.Fatalf("add m1: %v", err)
	}
	// M2 never mentions "Alice" — reachable only via 2-hop graph PPR!
	m2, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   scope,
		Content: "Payments service runs on Postgres 17",
	}, "")
	if err != nil {
		t.Fatalf("add m2: %v", err)
	}

	alice, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "Alice", Type: "person"})
	payments, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "Payments", Type: "project"})
	postgres, _ := db.UpsertEntity(ctx, domain.Entity{Namespace: "default", Name: "Postgres", Type: "tool"})

	_, _ = db.AddEdge(ctx, domain.Edge{
		Namespace: "default", SourceEntityID: alice.ID, TargetEntityID: payments.ID,
		Relation: "maintains", SourceMemoryID: m1.ID,
	})
	_, _ = db.AddEdge(ctx, domain.Edge{
		Namespace: "default", SourceEntityID: payments.ID, TargetEntityID: postgres.ID,
		Relation: "uses", SourceMemoryID: m2.ID,
	})

	results, err := eng.Recall(ctx, domain.RecallQuery{
		Query:     "Alice",
		Scope:     scope,
		Limit:     10,
		Reinforce: true,
	})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("expected 2 results (M1 lexical+graph, M2 2-hop graph), got %d: %+v", len(results), results)
	}

	seen := map[string]domain.RecallResult{}
	for _, r := range results {
		seen[r.Memory.ID] = r
	}
	if seen[m1.ID].Score.LexicalRank == 0 || seen[m1.ID].Score.GraphRank == 0 {
		t.Fatalf("expected M1 to have both lexical and graph ranks, got %+v", seen[m1.ID].Score)
	}
	if seen[m2.ID].Score.GraphPPR <= 0 || seen[m2.ID].Score.FinalScore <= 0 {
		t.Fatalf("expected M2 surfaced via graph PPR with positive score, got %+v", seen[m2.ID].Score)
	}
}

func TestRecallNamespaceIsolation(t *testing.T) {
	db, eng := openTestEngine(t)
	ctx := context.Background()

	_, _, _ = db.AddMemory(ctx, domain.Memory{Scope: domain.Scope{Namespace: "work"}, Content: "Deploy using Helm charts"}, "")
	_, _, _ = db.AddMemory(ctx, domain.Memory{Scope: domain.Scope{Namespace: "personal"}, Content: "Deploy home media server"}, "")

	res, err := eng.Recall(ctx, domain.RecallQuery{Query: "Deploy", Scope: domain.Scope{Namespace: "work"}, Limit: 10})
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	if len(res) != 1 || res[0].Memory.Scope.Namespace != "work" {
		t.Fatalf("expected only work result, got %+v", res)
	}
}

func TestRecallAsOfFindsSupersededLexically(t *testing.T) {
	db, eng := openTestEngine(t)
	ctx := context.Background()
	scope := domain.Scope{Namespace: "default"}

	t0 := time.Now().UTC().Add(-2 * time.Hour)
	tMid := time.Now().UTC().Add(-1 * time.Hour)

	oldMem, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:     scope,
		Content:   "Primary database is MySQL",
		ValidFrom: t0,
	}, "")
	if err != nil {
		t.Fatalf("add old: %v", err)
	}
	if _, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   scope,
		Content: "Primary database is Postgres",
	}, oldMem.ID); err != nil {
		t.Fatalf("add new: %v", err)
	}

	// Historical recall as_of tMid must still find the superseded MySQL memory via FTS5.
	hist, err := eng.Recall(ctx, domain.RecallQuery{
		Query: "MySQL",
		Scope: scope,
		AsOf:  &tMid,
		Limit: 5,
	})
	if err != nil || len(hist) != 1 || hist[0].Memory.ID != oldMem.ID {
		t.Fatalf("expected historical as_of recall to find superseded MySQL memory, got %+v err=%v", hist, err)
	}
}
