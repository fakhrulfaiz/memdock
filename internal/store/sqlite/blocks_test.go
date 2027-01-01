package sqlite_test

import (
	"context"
	"errors"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
)

func TestBlockCreateUpdateAndOptimisticLock(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	scope := domain.Scope{Namespace: "default", Project: "memcore"}

	b1, err := db.SetBlock(ctx, scope, "user_profile", "Prefers Go and SQLite", 500, 0)
	if err != nil || b1.Version != 1 {
		t.Fatalf("create block: v=%d err=%v", b1.Version, err)
	}

	b2, err := db.SetBlock(ctx, scope, "user_profile", "Prefers Go, SQLite, and MCP", 500, 1)
	if err != nil || b2.Version != 2 {
		t.Fatalf("update block v1->v2: v=%d err=%v", b2.Version, err)
	}

	// Stale expectedVersion=1 must fail with ErrVersionConflict.
	_, err = db.SetBlock(ctx, scope, "user_profile", "Clobber attempt", 500, 1)
	if !errors.Is(err, domain.ErrVersionConflict) {
		t.Fatalf("expected ErrVersionConflict, got %v", err)
	}

	got, err := db.GetBlock(ctx, scope, "user_profile")
	if err != nil || got.Version != 2 || got.Content != "Prefers Go, SQLite, and MCP" {
		t.Fatalf("expected v2 intact, got %+v err=%v", got, err)
	}
}

func TestBlockMaxCharsEnforced(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	scope := domain.Scope{Namespace: "default"}

	_, err := db.SetBlock(ctx, scope, "project_rules", "this string is longer than twenty chars", 20, 0)
	if !errors.Is(err, domain.ErrBlockTooLarge) {
		t.Fatalf("expected ErrBlockTooLarge, got %v", err)
	}

	// Creating with maxChars=20 then updating with maxChars=0 must preserve the 20-char cap.
	if _, err := db.SetBlock(ctx, scope, "project_rules", "short rule", 20, 0); err != nil {
		t.Fatalf("create small cap block: %v", err)
	}
	if _, err := db.SetBlock(ctx, scope, "project_rules", "this update exceeds twenty chars", 0, 1); !errors.Is(err, domain.ErrBlockTooLarge) {
		t.Fatalf("expected preserved max_chars=20 to reject oversize update, got %v", err)
	}
}

func TestBlockScopeIsolation(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()

	_, err := db.SetBlock(ctx, domain.Scope{Namespace: "work"}, "rules", "Work rules", 500, 0)
	if err != nil {
		t.Fatalf("set work block: %v", err)
	}
	_, err = db.SetBlock(ctx, domain.Scope{Namespace: "personal"}, "rules", "Personal rules", 500, 0)
	if err != nil {
		t.Fatalf("set personal block: %v", err)
	}

	list, err := db.ListBlocks(ctx, domain.Scope{Namespace: "work"})
	if err != nil || len(list) != 1 || list[0].Content != "Work rules" {
		t.Fatalf("expected 1 work block, got %+v err=%v", list, err)
	}
}
