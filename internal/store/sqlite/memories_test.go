package sqlite_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func openTestDB(t *testing.T) *sqlite.DB {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestAddMemoryDedup(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	m1, dedup, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "work", Project: "memcore"},
		Type:    domain.MemorySemantic,
		Content: "User prefers Go for backend services",
	}, "")
	if err != nil || dedup {
		t.Fatalf("first add: dedup=%v err=%v", dedup, err)
	}

	// Same normalized content (different case/spacing) in same scope -> deduplicated.
	m2, dedup, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "work", Project: "memcore"},
		Type:    domain.MemorySemantic,
		Content: "  user   prefers go for backend services ",
	}, "")
	if err != nil || !dedup || m2.ID != m1.ID {
		t.Fatalf("expected dedup hit with id=%s, got id=%s dedup=%v err=%v", m1.ID, m2.ID, dedup, err)
	}

	// Same content in different namespace -> distinct row.
	m3, dedup, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "personal", Project: "memcore"},
		Type:    domain.MemorySemantic,
		Content: "User prefers Go for backend services",
	}, "")
	if err != nil || dedup || m3.ID == m1.ID {
		t.Fatalf("expected new memory in different namespace, got id=%s dedup=%v err=%v", m3.ID, dedup, err)
	}
}

func TestAddMemorySupersedes(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	oldMem, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "default"},
		Content: "User lives in New York",
	}, "")
	if err != nil {
		t.Fatalf("add old: %v", err)
	}

	newMem, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "default"},
		Content: "User moved to Austin",
	}, oldMem.ID)
	if err != nil {
		t.Fatalf("add new: %v", err)
	}

	gotOld, err := db.GetMemory(ctx, oldMem.ID)
	if err != nil {
		t.Fatalf("get old: %v", err)
	}
	if gotOld.ExpiredAt == nil || gotOld.ValidTo == nil {
		t.Fatalf("expected old memory to be expired/superseded, got %+v", gotOld)
	}

	events, err := db.ListEvents(ctx, oldMem.ID, 10)
	if err != nil || len(events) < 2 {
		t.Fatalf("expected ADD + SUPERSEDE events for old memory, got %+v err=%v", events, err)
	}
	if events[0].Action != "SUPERSEDE" {
		t.Fatalf("expected latest event SUPERSEDE, got %s", events[0].Action)
	}
	_ = newMem
}

func TestNamespaceIsolation(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	_, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "work"},
		Content: "Kubernetes cluster uses Cilium",
	}, "")
	if err != nil {
		t.Fatalf("add work: %v", err)
	}
	_, _, err = db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "personal"},
		Content: "Kubernetes home lab uses k3s",
	}, "")
	if err != nil {
		t.Fatalf("add personal: %v", err)
	}

	list, err := db.ListMemories(ctx, domain.MemoryFilter{Scope: domain.Scope{Namespace: "work"}})
	if err != nil || len(list) != 1 || list[0].Scope.Namespace != "work" {
		t.Fatalf("expected 1 work memory, got %+v err=%v", list, err)
	}

	hits, err := db.SearchMemoriesFTS(ctx, domain.Scope{Namespace: "work"}, "", `"kubernetes"`, false, 10)
	if err != nil || len(hits) != 1 || hits[0].MemoryID != list[0].ID {
		t.Fatalf("expected 1 FTS hit in work namespace, got %+v err=%v", hits, err)
	}
}

func TestCrossNamespaceSupersedeRejected(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	mA, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "nsA"},
		Content: "Secret fact in A",
	}, "")
	if err != nil {
		t.Fatalf("add nsA: %v", err)
	}

	_, _, err = db.AddMemory(ctx, domain.Memory{
		Scope:   domain.Scope{Namespace: "nsB"},
		Content: "Attempt cross-namespace supersede",
	}, mA.ID)
	if !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for cross-namespace supersede, got %v", err)
	}

	stillAlive, err := db.GetMemory(ctx, mA.ID)
	if err != nil || stillAlive.ExpiredAt != nil {
		t.Fatalf("nsA memory should remain active, got %+v err=%v", stillAlive, err)
	}
}

func TestForgetAndReinforce(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	m, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:     domain.Scope{Namespace: "default"},
		Content:   "Always run go test with CGO_ENABLED=0",
		Stability: 7.0,
	}, "")
	if err != nil {
		t.Fatalf("add: %v", err)
	}

	if err := db.ReinforceMemory(ctx, m.ID); err != nil {
		t.Fatalf("reinforce: %v", err)
	}
	after, err := db.GetMemory(ctx, m.ID)
	if err != nil {
		t.Fatalf("get after reinforce: %v", err)
	}
	if after.AccessCount != 1 || after.Stability <= m.Stability {
		t.Fatalf("expected access_count=1 and higher stability, got count=%d stability=%v", after.AccessCount, after.Stability)
	}

	if err := db.ForgetMemory(ctx, m.ID, "tester"); err != nil {
		t.Fatalf("forget: %v", err)
	}
	list, err := db.ListMemories(ctx, domain.MemoryFilter{Scope: domain.Scope{Namespace: "default"}})
	if err != nil || len(list) != 0 {
		t.Fatalf("expected forgotten memory hidden, got %+v err=%v", list, err)
	}
	hits, err := db.SearchMemoriesFTS(ctx, domain.Scope{Namespace: "default"}, "", `"CGO_ENABLED"`, false, 10)
	if err != nil || len(hits) != 0 {
		t.Fatalf("expected forgotten memory hidden from active FTS, got %+v err=%v", hits, err)
	}
}
