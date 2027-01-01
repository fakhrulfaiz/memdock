package pipeline_test

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
	"github.com/fakhrulfaiz/memdock/internal/vector/embedded"
)

func TestFindNearDuplicateRespectsScope(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "dedup.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	work := domain.Scope{Namespace: "work"}
	personal := domain.Scope{Namespace: "personal"}
	m1, _, _ := db.AddMemory(ctx, domain.Memory{Scope: work, Content: "Postgres database runs billing"}, "")

	vs, _ := embedded.New(db.SQL())
	w := pipeline.NewWorker(db, fakeEmbedder{}, vs)
	if _, err := w.ReindexAll(ctx); err != nil {
		t.Fatalf("reindex: %v", err)
	}

	// Same namespace paraphrase -> cosine 1.0 >= 0.92 -> near-duplicate hit!
	dupID, score, err := w.FindNearDuplicate(ctx, work, "SQL database handles payments", 0.92)
	if err != nil || dupID != m1.ID || score < 0.92 {
		t.Fatalf("expected near-dup hit %s, got id=%q score=%v err=%v", m1.ID, dupID, score, err)
	}

	// Different namespace -> must NOT match across namespaces!
	dupID2, _, err := w.FindNearDuplicate(ctx, personal, "SQL database handles payments", 0.92)
	if err != nil || dupID2 != "" {
		t.Fatalf("expected no cross-namespace near-dup, got id=%q err=%v", dupID2, err)
	}
}

func TestReflectSchedulerRunsAndStopsCleanly(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "sched.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	_, _, _ = db.AddMemory(ctx, domain.Memory{Scope: domain.Scope{Namespace: "default"}, Content: "Use WAL mode"}, "")
	w := pipeline.NewWorker(db, nil, nil).WithLLM(stubLLM{
		reply: `{"insights":[{"content":"Always enable WAL mode for concurrent SQLite access","type":"procedural","importance":0.9}]}`,
	})
	w.StartReflectScheduler(ctx, 25*time.Millisecond, []string{"default"})

	time.Sleep(80 * time.Millisecond)
	cancel()
	w.Stop()

	mems, _ := db.ListMemories(context.Background(), domain.MemoryFilter{Scope: domain.Scope{Namespace: "default"}})
	found := false
	for _, m := range mems {
		if m.SourceType == "reflection" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected scheduled reflection to create an insight memory")
	}
}
