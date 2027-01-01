package sqlite_test

import (
	"path/filepath"
	"testing"

	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func TestOpenAppliesMigrationsIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memcore.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer db.Close()

	var journalMode string
	if err := db.SQL().QueryRow("PRAGMA journal_mode;").Scan(&journalMode); err != nil {
		t.Fatalf("query journal_mode: %v", err)
	}
	if journalMode != "wal" {
		t.Fatalf("expected WAL journal_mode, got %q", journalMode)
	}

	for _, tbl := range []string{
		"schema_migrations",
		"working_blocks",
		"memories",
		"memories_fts",
		"memory_links",
		"entities",
		"edges",
		"memory_events",
	} {
		var name string
		err := db.SQL().QueryRow(
			"SELECT name FROM sqlite_master WHERE name = ?", tbl,
		).Scan(&name)
		if err != nil || name != tbl {
			t.Fatalf("expected table %s, got name=%q err=%v", tbl, name, err)
		}
	}

	db2, err := sqlite.Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	if err := db2.Close(); err != nil {
		t.Fatalf("close db2: %v", err)
	}
}
