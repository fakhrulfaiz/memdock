package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookSessionStartAndRecallJSONStdin(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "hook.db")
	var out, errBuf bytes.Buffer

	// Seed a working block and a memory.
	if err := run(ctx, []string{"block", "set", "--db", dbPath, "user_profile", "Faiz builds Go tools"}, &out, &errBuf); err != nil {
		t.Fatalf("block set: %v", err)
	}
	if err := run(ctx, []string{"add", "--db", dbPath, "Alice moved to Tokyo in January"}, &out, &errBuf); err != nil {
		t.Fatalf("add: %v", err)
	}

	// 1. session-start prints working blocks
	out.Reset()
	if err := runHook(ctx, []string{"session-start", "--db", dbPath}, nil, &out); err != nil {
		t.Fatalf("hook session-start: %v", err)
	}
	if !strings.Contains(out.String(), "Faiz builds Go tools") {
		t.Fatalf("expected working block output, got %q", out.String())
	}

	// 2. recall reads Claude Code JSON stdin {"prompt": "..."}
	out.Reset()
	stdin := strings.NewReader(`{"prompt":"Where did Alice move?","session_id":"s1"}`)
	if err := runHook(ctx, []string{"recall", "--db", dbPath, "--limit", "5"}, stdin, &out); err != nil {
		t.Fatalf("hook recall: %v", err)
	}
	if !strings.Contains(out.String(), "Alice moved to Tokyo") {
		t.Fatalf("expected recalled memory from JSON stdin, got %q", out.String())
	}

	// 3. install prints Agent Dock snippet
	out.Reset()
	if err := runHook(ctx, []string{"install", "agent-dock"}, nil, &out); err != nil {
		t.Fatalf("hook install agent-dock: %v", err)
	}
	if !strings.Contains(out.String(), "memdock") || !strings.Contains(out.String(), "harness.yaml") {
		t.Fatalf("expected agent-dock snippet, got %q", out.String())
	}
}
