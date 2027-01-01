package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIEndToEnd(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "cli.db")

	var out, errBuf bytes.Buffer

	// 1. Add memory
	if err := run(ctx, []string{"add", "--db", dbPath, "Alice uses Go for memdock"}, &out, &errBuf); err != nil {
		t.Fatalf("add: %v", err)
	}
	memID := strings.TrimSpace(out.String())
	if !strings.HasPrefix(memID, "mem_") {
		t.Fatalf("expected mem_ ID, got %q", memID)
	}

	// 2. Recall
	out.Reset()
	if err := run(ctx, []string{"recall", "--db", dbPath, "Alice"}, &out, &errBuf); err != nil {
		t.Fatalf("recall: %v", err)
	}
	if !strings.Contains(out.String(), "Alice uses Go") {
		t.Fatalf("expected recalled memory, got %q", out.String())
	}

	// 3. Block set & get
	out.Reset()
	if err := run(ctx, []string{"block", "set", "--db", dbPath, "user_profile", "Prefers Go"}, &out, &errBuf); err != nil {
		t.Fatalf("block set: %v", err)
	}
	out.Reset()
	if err := run(ctx, []string{"block", "get", "--db", dbPath, "user_profile"}, &out, &errBuf); err != nil {
		t.Fatalf("block get: %v", err)
	}
	if strings.TrimSpace(out.String()) != "Prefers Go" {
		t.Fatalf("expected Prefers Go, got %q", out.String())
	}

	// 4. Graph link & query
	out.Reset()
	if err := run(ctx, []string{"graph", "link", "--db", dbPath, "--memory", memID, "Alice", "uses", "Go"}, &out, &errBuf); err != nil {
		t.Fatalf("graph link: %v", err)
	}
	out.Reset()
	if err := run(ctx, []string{"graph", "query", "--db", dbPath}, &out, &errBuf); err != nil {
		t.Fatalf("graph query: %v", err)
	}
	if !strings.Contains(out.String(), "Alice -[uses]-> Go") {
		t.Fatalf("expected graph edge in output, got %q", out.String())
	}
}
