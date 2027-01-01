package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
)

func runHook(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("hook requires subcommand: session-start | recall | ingest | install")
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "session-start":
		return runHookSessionStart(ctx, rest, stdout)
	case "recall":
		return runHookRecall(ctx, rest, stdin, stdout)
	case "ingest":
		return runHookIngest(ctx, rest, stdin, stdout)
	case "install":
		return runHookInstall(rest, stdout)
	default:
		return fmt.Errorf("unknown hook subcommand %q (use session-start, recall, ingest, or install)", sub)
	}
}

func runHookSessionStart(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("hook session-start", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	project := fs.String("project", "", "Optional project scope")
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	blocks, err := db.ListBlocks(ctx, domain.Scope{Namespace: *ns, Project: *project})
	if err != nil {
		return err
	}
	if len(blocks) == 0 {
		return nil
	}
	fmt.Fprintln(stdout, "<memdock_working_blocks>")
	for _, b := range blocks {
		fmt.Fprintf(stdout, "[%s] %s\n", b.Label, b.Content)
	}
	fmt.Fprintln(stdout, "</memdock_working_blocks>")
	return nil
}

// extractPromptFromInput accepts either Claude Code hook JSON on stdin ({"prompt":"..."})
// or plain text (stdin or positional args).
func extractPromptFromInput(args []string, stdin io.Reader) string {
	if len(args) > 0 {
		return strings.TrimSpace(strings.Join(args, " "))
	}
	if stdin == nil {
		return ""
	}
	raw, _ := io.ReadAll(io.LimitReader(stdin, 256<<10))
	s := strings.TrimSpace(string(raw))
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "{") {
		var payload struct {
			Prompt      string `json:"prompt"`
			UserPrompt  string `json:"user_prompt"`
			Query       string `json:"query"`
			Transcript  string `json:"transcript"`
			LastMessage string `json:"last_assistant_message"`
		}
		if err := json.Unmarshal([]byte(s), &payload); err == nil {
			for _, candidate := range []string{payload.Prompt, payload.UserPrompt, payload.Query, payload.Transcript, payload.LastMessage} {
				if strings.TrimSpace(candidate) != "" {
					return strings.TrimSpace(candidate)
				}
			}
		}
	}
	return s
}

func runHookRecall(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("hook recall", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	project := fs.String("project", "", "Optional project scope")
	limit := fs.Int("limit", 3, "Max memories to inject")
	if err := fs.Parse(args); err != nil {
		return err
	}

	prompt := extractPromptFromInput(fs.Args(), stdin)
	if prompt == "" {
		return nil
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	hits, err := retrieval.NewEngine(db).Recall(ctx, domain.RecallQuery{
		Query:     prompt,
		Scope:     domain.Scope{Namespace: *ns, Project: *project},
		Limit:     *limit,
		Reinforce: true,
	})
	if err != nil || len(hits) == 0 {
		return err
	}

	fmt.Fprintln(stdout, "<memdock_recalled_memories>")
	for _, h := range hits {
		txt := strings.TrimSpace(h.Memory.Content)
		if r := []rune(txt); len(r) > 280 {
			txt = string(r[:280]) + "…"
		}
		fmt.Fprintf(stdout, "- (%s) %s\n", h.Memory.Type, txt)
	}
	fmt.Fprintln(stdout, "</memdock_recalled_memories>")
	return nil
}

func runHookIngest(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("hook ingest", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	serverURL := fs.String("url", envOr("MEMDOCK_URL", "http://127.0.0.1:8765"), "Live memdock server URL for async Tier-2 extraction (falls back to --db)")
	ns := fs.String("namespace", "default", "Namespace")
	project := fs.String("project", "", "Optional project scope")
	if err := fs.Parse(args); err != nil {
		return err
	}

	text := extractPromptFromInput(fs.Args(), stdin)
	if text == "" {
		return nil
	}

	// Prefer posting to a running memdock server so Tier-2 LLM extraction + Tier-1 embedding run asynchronously.
	if strings.TrimSpace(*serverURL) != "" {
		body, _ := json.Marshal(map[string]any{
			"transcript": text,
			"scope":      domain.Scope{Namespace: *ns, Project: *project},
			"source_ref": "hook",
		})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(*serverURL, "/")+"/v1/episodes", bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			client := &http.Client{Timeout: 3 * time.Second}
			if resp, err := client.Do(req); err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode >= 200 && resp.StatusCode < 300 {
					fmt.Fprintln(stdout, "ingested via memdock server")
					return nil
				}
			}
		}
	}

	// Offline fallback: store directly into SQLite.
	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	mem, _, err := db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: *ns, Project: *project},
		Type:       domain.MemoryEpisodic,
		Content:    text,
		SourceType: "hook",
	}, "")
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "stored %s\n", mem.ID)
	return nil
}

func runHookInstall(args []string, stdout io.Writer) error {
	target := "claude-code"
	if len(args) > 0 {
		target = strings.ToLower(strings.TrimSpace(args[0]))
	}
	binPath, err := os.Executable()
	if err != nil || binPath == "" {
		binPath = "memdock"
	}

	switch target {
	case "claude-code", "claude":
		fmt.Fprintf(stdout, `# 1. Add to ~/.claude.json or .mcp.json:
{
  "mcpServers": {
    "memdock": {
      "command": %q,
      "args": ["mcp"]
    }
  }
}

# 2. Add to .claude/settings.json (Auto-Recall + Working Blocks hooks):
{
  "hooks": {
    "SessionStart": [
      { "hooks": [{ "type": "command", "command": "%s hook session-start" }] }
    ],
    "UserPromptSubmit": [
      { "hooks": [{ "type": "command", "command": "%s hook recall --limit 5" }] }
    ]
  }
}
`, binPath, binPath, binPath)
		return nil

	case "agent-dock", "dock":
		fmt.Fprintf(stdout, `# 1. In Agent Dock -> Harness tab -> MCP servers, add:
#    Name:    memdock
#    Command: %s mcp
#    (or HTTP URL: http://127.0.0.1:8765/mcp)

# 2. Optional: in your harness instructions.md, add:
#    At the start of a task, call block_get and recall from memdock.
#    When the user states a lasting preference, decision, or update, call remember
#    (passing supersedes_id if replacing an older memory) and graph_link for entities.

# 3. Optional: in harness.yaml hooks:
hooks:
  after_turn: "%s hook session-start"
`, binPath, binPath)
		return nil

	default:
		return fmt.Errorf("unknown harness target %q (use claude-code or agent-dock)", target)
	}
}
