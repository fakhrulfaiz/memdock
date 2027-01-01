package sqlite_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

func TestMem0ParityStoreCRUDAndGuards(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "memdock.db"))
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()

	// 1. Metadata, Categories, and Scope.Run isolation
	m1, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: "ns1", User: "u1", Run: "run-a"},
		Type:       domain.MemorySemantic,
		Content:    "Prefers dark mode in IDE",
		Categories: []string{"preferences", "ui", "UI"}, // dedup case-insensitive
		Metadata:   map[string]any{"env": "prod", "priority": 2, "note": "k8s cluster"},
	}, "")
	if err != nil {
		t.Fatalf("add m1: %v", err)
	}
	if len(m1.Categories) != 2 {
		t.Fatalf("expected 2 normalized categories, got %v", m1.Categories)
	}

	_, _, err = db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: "ns1", User: "u1", Run: "run-b"},
		Type:       domain.MemorySemantic,
		Content:    "Prefers light mode in IDE",
		Categories: []string{"other"},
		Metadata:   map[string]any{"env": "staging", "priority": 1},
	}, "")
	if err != nil {
		t.Fatalf("add m2: %v", err)
	}

	// Filter by Run + Category + Metadata operators ($in, $contains, $ne)
	list, err := db.ListMemories(ctx, domain.MemoryFilter{
		Scope:    domain.Scope{Namespace: "ns1", User: "u1", Run: "run-a"},
		Category: "PREFERENCES",
		Filters: map[string]any{
			"env":      map[string]any{"$in": []any{"prod", "qa"}},
			"priority": map[string]any{"$ne": 1},
			"note":     map[string]any{"$contains": "K8S"},
		},
	})
	if err != nil {
		t.Fatalf("list filtered: %v", err)
	}
	if len(list) != 1 || list[0].ID != m1.ID {
		t.Fatalf("expected only m1, got %+v", list)
	}

	// 2. UpdateMemory keeps FTS5 in sync and records old/new history event
	nextContent := "Prefers solarized dark theme in Neovim"
	updated, err := db.UpdateMemory(ctx, m1.ID, domain.MemoryPatch{
		Content:    &nextContent,
		Categories: []string{"editor"},
	}, "tester")
	if err != nil {
		t.Fatalf("update memory: %v", err)
	}
	if updated.Content != nextContent {
		t.Fatalf("content not updated: %q", updated.Content)
	}
	ftsHits, err := db.SearchMemoriesFTS(ctx, domain.Scope{Namespace: "ns1", Run: "run-a"}, "", "neovim", false, 5)
	if err != nil || len(ftsHits) != 1 || ftsHits[0].MemoryID != m1.ID {
		t.Fatalf("FTS5 not synced after UpdateMemory: hits=%+v err=%v", ftsHits, err)
	}
	evs, err := db.ListEvents(ctx, m1.ID, 10)
	if err != nil || len(evs) < 2 {
		t.Fatalf("expected ADD + UPDATE events, got %+v err=%v", evs, err)
	}
	if evs[0].Action != "UPDATE" {
		t.Fatalf("expected latest event UPDATE, got %s", evs[0].Action)
	}
	var detail map[string]any
	_ = json.Unmarshal([]byte(evs[0].DetailJSON), &detail)
	if detail["old_content"] != "Prefers dark mode in IDE" || detail["new_content"] != nextContent {
		t.Fatalf("unexpected UPDATE detail: %v", detail)
	}

	// 3. Immutable guard blocks UpdateMemory & ForgetMemory and survives DeleteMemoriesByScope
	imm, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:     domain.Scope{Namespace: "ns1", User: "u1", Run: "run-a"},
		Content:   "Never deploy on Fridays",
		Immutable: true,
	}, "")
	if err != nil {
		t.Fatalf("add immutable: %v", err)
	}
	bad := "Deploy whenever"
	if _, err := db.UpdateMemory(ctx, imm.ID, domain.MemoryPatch{Content: &bad}, "tester"); !errors.Is(err, domain.ErrImmutable) {
		t.Fatalf("expected ErrImmutable on update, got %v", err)
	}
	if err := db.ForgetMemory(ctx, imm.ID, "tester"); !errors.Is(err, domain.ErrImmutable) {
		t.Fatalf("expected ErrImmutable on forget, got %v", err)
	}

	// 4. ExpiresAt TTL excludes expired memories on live ListMemories & FTS
	past := time.Now().UTC().Add(-1 * time.Hour)
	_, _, err = db.AddMemory(ctx, domain.Memory{
		Scope:     domain.Scope{Namespace: "ns1", User: "u1", Run: "run-a"},
		Content:   "Temporary OTP token 998877",
		ExpiresAt: &past,
	}, "")
	if err != nil {
		t.Fatalf("add expired ttl: %v", err)
	}
	ttlHits, err := db.SearchMemoriesFTS(ctx, domain.Scope{Namespace: "ns1"}, "", "998877", false, 5)
	if err != nil || len(ttlHits) != 0 {
		t.Fatalf("expected expired TTL memory to be excluded, got %+v err=%v", ttlHits, err)
	}

	// 5. DeleteMemoriesByScope deletes non-immutable memories in scope only
	deleted, err := db.DeleteMemoriesByScope(ctx, domain.Scope{Namespace: "ns1", User: "u1", Run: "run-a"}, "tester")
	if err != nil {
		t.Fatalf("delete by scope: %v", err)
	}
	if len(deleted) != 2 { // m1 + the ttl row (not imm, not run-b)
		t.Fatalf("expected 2 deleted in run-a, got %v", deleted)
	}
	remA, _ := db.ListMemories(ctx, domain.MemoryFilter{Scope: domain.Scope{Namespace: "ns1", User: "u1", Run: "run-a"}})
	if len(remA) != 1 || remA[0].ID != imm.ID {
		t.Fatalf("expected only immutable memory to remain in run-a, got %+v", remA)
	}
	remB, _ := db.ListMemories(ctx, domain.MemoryFilter{Scope: domain.Scope{Namespace: "ns1", User: "u1", Run: "run-b"}})
	if len(remB) != 1 {
		t.Fatalf("expected run-b memory untouched, got %+v", remB)
	}
}
