// Command memcore runs the standalone Go AI agent memory engine (HTTP+UI server, MCP server, and CLI).
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/fakhrulfaiz/agent-memory/internal/api"
	"github.com/fakhrulfaiz/agent-memory/internal/domain"
	mcpserver "github.com/fakhrulfaiz/agent-memory/internal/mcp"
	"github.com/fakhrulfaiz/agent-memory/internal/retrieval"
	"github.com/fakhrulfaiz/agent-memory/internal/store/sqlite"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "memcore: %v\n", err)
		os.Exit(1)
	}
}

func defaultDBPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "memcore.db"
	}
	return filepath.Join(home, ".memcore", "memcore.db")
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return errors.New("missing command")
	}

	cmd, rest := args[0], args[1:]
	switch cmd {
	case "serve":
		return runServe(ctx, rest, stdout)
	case "mcp":
		return runMCP(ctx, rest)
	case "add":
		return runAdd(ctx, rest, stdout)
	case "recall":
		return runRecall(ctx, rest, stdout)
	case "forget":
		return runForget(ctx, rest, stdout)
	case "block":
		return runBlock(ctx, rest, stdout)
	case "graph":
		return runGraph(ctx, rest, stdout)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `memcore — single-binary Go AI agent memory engine

Commands:
  serve    Start HTTP API, Embedded Inspector UI, and Streamable HTTP MCP (/mcp)
  mcp      Run MCP server over stdio (for Claude Code, Codex, OpenCode, Cursor, Agentry)
  add      Store a memory
  recall   Hybrid recall (BM25 + Graph PPR -> RRF -> Ebbinghaus decay)
  forget   Soft-expire a memory by ID
  block    Manage pinned Working Blocks (get | set | list)
  graph    Manage bi-temporal knowledge graph (link | query)`)
}

func runServe(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	addr := fs.String("addr", "127.0.0.1:8765", "HTTP listen address")
	apiKey := fs.String("api-key", os.Getenv("MEMCORE_API_KEY"), "Optional Bearer API key for /v1/* and /mcp")
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	eng := retrieval.NewEngine(db)
	mcpSrv := mcpserver.NewServer(db, eng)
	// Stateless mode avoids leaking idle Streamable HTTP sessions since memcore sends no server-initiated requests.
	mcpHTTP := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, &mcp.StreamableHTTPOptions{Stateless: true})

	handler := api.NewHandler(db, eng, api.Options{
		APIKey:     *apiKey,
		MCPHandler: mcpHTTP,
	})

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Fprintf(stdout, "memcore listening on http://%s (db: %s)\n", *addr, *dbPath)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return srv.Shutdown(shutCtx)
	case err := <-errCh:
		return err
	}
}

func runMCP(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	srv := mcpserver.NewServer(db, retrieval.NewEngine(db))
	return srv.Run(ctx, &mcp.StdioTransport{})
}

func runAdd(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("add", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	project := fs.String("project", "", "Project scope")
	memType := fs.String("type", "semantic", "Memory type: semantic|episodic|procedural")
	importance := fs.Float64("importance", 0.5, "Importance (0.1-1.0)")
	supersedes := fs.String("supersedes", "", "Optional memory ID this supersedes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	content := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if content == "" {
		return errors.New("add requires content text")
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	mem, dedup, err := db.AddMemory(ctx, domain.Memory{
		Scope:      domain.Scope{Namespace: *ns, Project: *project},
		Type:       domain.MemoryType(*memType),
		Content:    content,
		Importance: *importance,
	}, *supersedes)
	if err != nil {
		return err
	}
	if dedup {
		fmt.Fprintf(stdout, "%s (deduplicated)\n", mem.ID)
	} else {
		fmt.Fprintf(stdout, "%s\n", mem.ID)
	}
	return nil
}

func runRecall(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("recall", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	project := fs.String("project", "", "Project scope")
	limit := fs.Int("limit", 10, "Maximum results")
	asJSON := fs.Bool("json", false, "Output JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	query := strings.TrimSpace(strings.Join(fs.Args(), " "))
	if query == "" {
		return errors.New("recall requires a query")
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	results, err := retrieval.NewEngine(db).Recall(ctx, domain.RecallQuery{
		Query:     query,
		Scope:     domain.Scope{Namespace: *ns, Project: *project},
		Limit:     *limit,
		Reinforce: true,
	})
	if err != nil {
		return err
	}
	if *asJSON {
		if results == nil {
			results = []domain.RecallResult{}
		}
		return json.NewEncoder(stdout).Encode(results)
	}
	for i, r := range results {
		fmt.Fprintf(stdout, "%d. [%s] %.5f (lex=%d ppr=%.3f decay=%.2f) %s\n",
			i+1, r.Memory.ID, r.Score.FinalScore, r.Score.LexicalRank, r.Score.GraphPPR, r.Score.DecayFactor, r.Memory.Content)
	}
	return nil
}

func runForget(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("forget", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("forget requires a memory ID")
	}
	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	if err := db.ForgetMemory(ctx, fs.Arg(0), "cli"); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "forgotten %s\n", fs.Arg(0))
	return nil
}

func runBlock(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("block requires subcommand: get | set | list")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("block "+sub, flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	scope := domain.Scope{Namespace: *ns}

	switch sub {
	case "set":
		if fs.NArg() < 2 {
			return errors.New("block set requires <label> <content>")
		}
		b, err := db.SetBlock(ctx, scope, fs.Arg(0), strings.Join(fs.Args()[1:], " "), 0, 0)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s v%d\n", b.Label, b.Version)
		return nil
	case "get":
		if fs.NArg() != 1 {
			return errors.New("block get requires <label>")
		}
		b, err := db.GetBlock(ctx, scope, fs.Arg(0))
		if err != nil {
			return err
		}
		fmt.Fprintln(stdout, b.Content)
		return nil
	case "list":
		blocks, err := db.ListBlocks(ctx, scope)
		if err != nil {
			return err
		}
		for _, b := range blocks {
			fmt.Fprintf(stdout, "%s (v%d): %s\n", b.Label, b.Version, b.Content)
		}
		return nil
	default:
		return fmt.Errorf("unknown block subcommand %q", sub)
	}
}

func runGraph(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("graph requires subcommand: link | query")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("graph "+sub, flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	memID := fs.String("memory", "", "Optional source_memory_id")
	if err := fs.Parse(rest); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	switch sub {
	case "link":
		if fs.NArg() != 3 {
			return errors.New("graph link requires <source> <relation> <target>")
		}
		src, err := db.UpsertEntity(ctx, domain.Entity{Namespace: *ns, Name: fs.Arg(0)})
		if err != nil {
			return err
		}
		dst, err := db.UpsertEntity(ctx, domain.Entity{Namespace: *ns, Name: fs.Arg(2)})
		if err != nil {
			return err
		}
		ed, err := db.AddEdge(ctx, domain.Edge{
			Namespace:      *ns,
			SourceEntityID: src.ID,
			TargetEntityID: dst.ID,
			Relation:       fs.Arg(1),
			SourceMemoryID: *memID,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "%s: %s -[%s]-> %s\n", ed.ID, src.Name, ed.Relation, dst.Name)
		return nil
	case "query":
		entities, edges, err := db.QueryGraph(ctx, *ns, nil)
		if err != nil {
			return err
		}
		names := map[string]string{}
		for _, e := range entities {
			names[e.ID] = e.Name
		}
		for _, ed := range edges {
			fmt.Fprintf(stdout, "%s -[%s]-> %s\n", names[ed.SourceEntityID], ed.Relation, names[ed.TargetEntityID])
		}
		return nil
	default:
		return fmt.Errorf("unknown graph subcommand %q", sub)
	}
}
