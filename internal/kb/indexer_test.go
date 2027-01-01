package kb_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	"github.com/fakhrulfaiz/agent-memory/internal/kb"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func TestKBIndexDedupSearchAndMemoryIsolation(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "kb.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	docDir := t.TempDir()
	mdPath := filepath.Join(docDir, "guide.md")
	content := "# Deployment\nUse CGO_ENABLED=0 when building memcore.\n\n## Backup\nCopy the single SQLite file while WAL is checkpointed.\n"
	if err := os.WriteFile(mdPath, []byte(content), 0o644); err != nil {
		t.Fatalf("write md: %v", err)
	}

	idx := kb.NewIndexer(db)
	st1, err := idx.IndexPath(ctx, "default", docDir)
	if err != nil || st1.Indexed != 1 || st1.Chunks != 2 {
		t.Fatalf("first index: want indexed=1 chunks=2, got %+v err=%v", st1, err)
	}

	// Second pass skips unchanged file via SHA-256.
	st2, err := idx.IndexPath(ctx, "default", docDir)
	if err != nil || st2.Unchanged != 1 || st2.Indexed != 0 {
		t.Fatalf("second index: want unchanged=1, got %+v err=%v", st2, err)
	}

	// SearchKB finds heading-aware chunk.
	hits, err := idx.Search(ctx, "default", "checkpointed SQLite", 5)
	if err != nil || len(hits) != 1 || hits[0].Heading != "Backup" {
		t.Fatalf("expected Backup heading hit, got %+v err=%v", hits, err)
	}

	// Strict separation: KB docs must NEVER pollute agent Memories.
	mems, err := db.ListMemories(ctx, domain.MemoryFilter{Scope: domain.Scope{Namespace: "default"}})
	if err != nil || len(mems) != 0 {
		t.Fatalf("expected 0 memories (strict KB separation), got %d err=%v", len(mems), err)
	}
	_ = strings.TrimSpace(hits[0].Text)
}
