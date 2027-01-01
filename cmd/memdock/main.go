// Command memdock runs the standalone Go AI agent memory engine (HTTP+UI server, MCP server, and CLI).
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

	"github.com/fakhrulfaiz/memdock/internal/api"
	"github.com/fakhrulfaiz/memdock/internal/bench"
	"github.com/fakhrulfaiz/memdock/internal/domain"
	"github.com/fakhrulfaiz/memdock/internal/embedder"
	"github.com/fakhrulfaiz/memdock/internal/kb"
	"github.com/fakhrulfaiz/memdock/internal/llm"
	mcpserver "github.com/fakhrulfaiz/memdock/internal/mcp"
	"github.com/fakhrulfaiz/memdock/internal/pipeline"
	"github.com/fakhrulfaiz/memdock/internal/retrieval"
	"github.com/fakhrulfaiz/memdock/internal/store/sqlite"
	"github.com/fakhrulfaiz/memdock/internal/vector"
	"github.com/fakhrulfaiz/memdock/internal/vector/embedded"
	"github.com/fakhrulfaiz/memdock/internal/vector/pgvector"
	"github.com/fakhrulfaiz/memdock/internal/vector/qdrant"
)

type vectorFlags struct {
	embedder         string
	embedURL         string
	embedModel       string
	embedKey         string
	embedQueryPrefix string
	embedDocPrefix   string
	backend          string
	qdrantURL  string
	qdrantKey  string
	qdrantCol  string
	pgDSN      string
	pgTable    string
	llmProv     string
	llmURL      string
	llmModel    string
	llmKey      string
	rerankURL   string
	rerankKey   string
	rerankModel string
}

func bindVectorFlags(fs *flag.FlagSet) *vectorFlags {
	vf := &vectorFlags{}
	fs.StringVar(&vf.embedder, "embedder", envOr("MEMDOCK_EMBEDDER", "none"), "Embedder: none | openai | ollama")
	fs.StringVar(&vf.embedURL, "embed-url", os.Getenv("MEMDOCK_EMBED_URL"), "Embedder base URL")
	fs.StringVar(&vf.embedModel, "embed-model", os.Getenv("MEMDOCK_EMBED_MODEL"), "Embedding model name")
	fs.StringVar(&vf.embedKey, "embed-key", os.Getenv("MEMDOCK_EMBED_API_KEY"), "Embedder API key")
	fs.StringVar(&vf.embedQueryPrefix, "embed-query-prefix", os.Getenv("MEMDOCK_EMBED_QUERY_PREFIX"), "Optional query prefix for asymmetric embedding models (e.g. Voyage, Nomic, Qwen3)")
	fs.StringVar(&vf.embedDocPrefix, "embed-doc-prefix", os.Getenv("MEMDOCK_EMBED_DOC_PREFIX"), "Optional document prefix for asymmetric embedding models")
	fs.StringVar(&vf.backend, "vector", envOr("MEMDOCK_VECTOR", "embedded"), "Vector store: embedded | qdrant | pgvector")
	fs.StringVar(&vf.qdrantURL, "qdrant-url", envOr("MEMDOCK_QDRANT_URL", "http://127.0.0.1:6333"), "Qdrant REST URL")
	fs.StringVar(&vf.qdrantKey, "qdrant-key", os.Getenv("MEMDOCK_QDRANT_API_KEY"), "Qdrant API key")
	fs.StringVar(&vf.qdrantCol, "qdrant-collection", envOr("MEMDOCK_QDRANT_COLLECTION", "memdock_memories"), "Qdrant collection name")
	fs.StringVar(&vf.pgDSN, "pg-dsn", os.Getenv("MEMDOCK_PG_DSN"), "PostgreSQL DSN for --vector pgvector")
	fs.StringVar(&vf.pgTable, "pg-table", envOr("MEMDOCK_PG_TABLE", "memdock_vectors"), "PostgreSQL table for --vector pgvector")
	fs.StringVar(&vf.llmProv, "llm", envOr("MEMDOCK_LLM", "none"), "Optional Tier-2 LLM: none | openai | ollama")
	fs.StringVar(&vf.llmURL, "llm-url", os.Getenv("MEMDOCK_LLM_URL"), "LLM base URL")
	fs.StringVar(&vf.llmModel, "llm-model", os.Getenv("MEMDOCK_LLM_MODEL"), "LLM model name")
	fs.StringVar(&vf.llmKey, "llm-key", os.Getenv("MEMDOCK_LLM_API_KEY"), "LLM API key")
	fs.StringVar(&vf.rerankURL, "rerank-url", os.Getenv("MEMDOCK_RERANK_URL"), "Optional HTTP reranker endpoint (Cohere/Jina/vLLM POST /rerank)")
	fs.StringVar(&vf.rerankKey, "rerank-key", os.Getenv("MEMDOCK_RERANK_API_KEY"), "Optional reranker API key")
	fs.StringVar(&vf.rerankModel, "rerank-model", os.Getenv("MEMDOCK_RERANK_MODEL"), "Optional reranker model name")
	return vf
}

func buildReranker(vf *vectorFlags) retrieval.Reranker {
	if strings.TrimSpace(vf.rerankURL) == "" {
		return nil
	}
	return retrieval.NewHTTPReranker(vf.rerankURL, vf.rerankKey, vf.rerankModel)
}

func buildLLMClient(vf *vectorFlags) (llm.Client, error) {
	switch strings.ToLower(strings.TrimSpace(vf.llmProv)) {
	case "", "none":
		return nil, nil
	case "openai":
		return llm.NewOpenAI(vf.llmURL, vf.llmKey, vf.llmModel), nil
	case "ollama":
		return llm.NewOllama(vf.llmURL, vf.llmModel), nil
	default:
		return nil, fmt.Errorf("unknown llm provider %q (use none, openai, or ollama)", vf.llmProv)
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func buildVectorStack(ctx context.Context, db *sqlite.DB, vf *vectorFlags) (embedder.Embedder, vector.Store, error) {
	var emb embedder.Embedder
	switch strings.ToLower(strings.TrimSpace(vf.embedder)) {
	case "", "none":
		return nil, nil, nil
	case "openai":
		emb = embedder.NewOpenAI(vf.embedURL, vf.embedKey, vf.embedModel, 0).WithPrefixes(vf.embedQueryPrefix, vf.embedDocPrefix)
	case "ollama":
		emb = embedder.NewOllama(vf.embedURL, vf.embedModel, 0).WithPrefixes(vf.embedQueryPrefix, vf.embedDocPrefix)
	default:
		return nil, nil, fmt.Errorf("unknown embedder %q (use none, openai, or ollama)", vf.embedder)
	}

	var vs vector.Store
	var err error
	switch strings.ToLower(strings.TrimSpace(vf.backend)) {
	case "", "embedded":
		vs, err = embedded.New(db.SQL())
	case "qdrant":
		vs = qdrant.New(vf.qdrantURL, vf.qdrantKey, vf.qdrantCol)
	case "pgvector":
		vs, err = pgvector.New(ctx, vf.pgDSN, vf.pgTable)
	default:
		return nil, nil, fmt.Errorf("unknown vector store %q (use embedded, qdrant, or pgvector)", vf.backend)
	}
	if err != nil {
		return nil, nil, err
	}
	return emb, vs, nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	if err := run(ctx, os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintf(os.Stderr, "memdock: %v\n", err)
		os.Exit(1)
	}
}

func defaultDBPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return "memdock.db"
	}
	return filepath.Join(home, ".memdock", "memdock.db")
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
	case "reindex":
		return runReindex(ctx, rest, stdout)
	case "reflect":
		return runReflect(ctx, rest, stdout)
	case "kb":
		return runKB(ctx, rest, stdout)
	case "bench":
		return runBench(ctx, rest, stdout)
	case "hook":
		return runHook(ctx, rest, os.Stdin, stdout)
	case "-h", "--help", "help":
		printUsage(stdout)
		return nil
	default:
		printUsage(stderr)
		return fmt.Errorf("unknown command %q", cmd)
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `memdock — single-binary Go AI agent memory engine

Commands:
  serve    Start HTTP API, Embedded Inspector UI, and Streamable HTTP MCP (/mcp)
  mcp      Run MCP server over stdio (for Claude Code, Codex, OpenCode, Cursor, Agentry)
  add      Store a memory
  recall   Hybrid recall (BM25 + Graph PPR -> RRF -> Ebbinghaus decay)
  forget   Soft-expire a memory by ID
  block    Manage pinned Working Blocks (get | set | list)
  graph    Manage bi-temporal knowledge graph (link | query)
  reindex  Re-embed all active memories into the configured vector store
  reflect  Synthesize durable insights from recent memories (requires --llm)
  kb       Index, watch, list, or search local Knowledge Base folders (index | watch | list | search)
  bench    Run the built-in LoCoMo / LongMemEval-style memory benchmark suite
  hook     Harness lifecycle hooks (session-start | recall | ingest | install <claude-code|agent-dock>)`)
}

func runServe(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	addr := fs.String("addr", "127.0.0.1:8765", "HTTP listen address")
	apiKey := fs.String("api-key", os.Getenv("MEMDOCK_API_KEY"), "Optional Bearer API key for /v1/* and /mcp")
	kbRoot := fs.String("kb-root", os.Getenv("MEMDOCK_KB_ROOT"), "Comma-separated allowed root directories for HTTP /v1/kb/index")
	dedupThreshold := fs.Float64("dedup-threshold", 0, "Optional Tier-1 cosine near-duplicate threshold (e.g. 0.92; 0 disables)")
	reflectEvery := fs.Duration("reflect-every", 0, "Optional interval for automatic Tier-2 reflection (e.g. 24h; 0 disables)")
	vf := bindVectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	emb, vs, err := buildVectorStack(ctx, db, vf)
	if err != nil {
		return err
	}
	if vs != nil {
		defer vs.Close()
	}
	llmClient, err := buildLLMClient(vf)
	if err != nil {
		return err
	}

	eng := retrieval.NewEngine(db).WithVector(emb, vs).WithReranker(buildReranker(vf))
	worker := pipeline.NewWorker(db, emb, vs).WithLLM(llmClient)
	worker.Start(ctx)
	if *reflectEvery > 0 {
		worker.StartReflectScheduler(ctx, *reflectEvery, []string{"default"})
	}
	defer worker.Stop()

	mcpSrv := mcpserver.NewServerWithWorker(db, eng, worker)
	// Stateless mode avoids leaking idle Streamable HTTP sessions since memdock sends no server-initiated requests.
	mcpHTTP := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, &mcp.StreamableHTTPOptions{Stateless: true})

	vecBackend := "none"
	if emb != nil && vs != nil {
		vecBackend = vs.BackendName()
	}

	var kbRoots []string
	for _, r := range strings.Split(*kbRoot, ",") {
		if r = strings.TrimSpace(r); r != "" {
			kbRoots = append(kbRoots, r)
		}
	}

	handler := api.NewHandler(db, eng, api.Options{
		APIKey:         *apiKey,
		MCPHandler:     mcpHTTP,
		Worker:         worker,
		Embedder:       emb,
		LLM:            llmClient,
		VectorBackend:  vecBackend,
		KBRoots:        kbRoots,
		DedupThreshold: *dedupThreshold,
	})

	srv := &http.Server{
		Addr:              *addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		fmt.Fprintf(stdout, "memdock listening on http://%s (db: %s)\n", *addr, *dbPath)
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
	vf := bindVectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	emb, vs, err := buildVectorStack(ctx, db, vf)
	if err != nil {
		return err
	}
	if vs != nil {
		defer vs.Close()
	}
	llmClient, err := buildLLMClient(vf)
	if err != nil {
		return err
	}
	eng := retrieval.NewEngine(db).WithVector(emb, vs).WithReranker(buildReranker(vf))
	worker := pipeline.NewWorker(db, emb, vs).WithLLM(llmClient)
	worker.Start(ctx)
	defer worker.Stop()

	srv := mcpserver.NewServerWithWorker(db, eng, worker)
	return srv.Run(ctx, &mcp.StdioTransport{})
}

func runReflect(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("reflect", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	limit := fs.Int("limit", 30, "Recent memories to reflect on")
	vf := bindVectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	llmClient, err := buildLLMClient(vf)
	if err != nil {
		return err
	}
	if llmClient == nil {
		return errors.New("reflect requires --llm (openai or ollama)")
	}
	emb, vs, err := buildVectorStack(ctx, db, vf)
	if err != nil {
		return err
	}
	if vs != nil {
		defer vs.Close()
	}
	w := pipeline.NewWorker(db, emb, vs).WithLLM(llmClient)
	w.Start(ctx)
	defer w.Stop()
	insights, err := w.Reflect(ctx, domain.Scope{Namespace: *ns}, *limit)
	if err != nil {
		return err
	}
	for _, ins := range insights {
		fmt.Fprintf(stdout, "[%s] (%s) %s\n", ins.ID, ins.Type, ins.Content)
	}
	return nil
}

func runReindex(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("reindex", flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	vf := bindVectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()

	emb, vs, err := buildVectorStack(ctx, db, vf)
	if err != nil {
		return err
	}
	if emb == nil || vs == nil {
		return errors.New("reindex requires --embedder (openai or ollama)")
	}
	defer vs.Close()

	n, err := pipeline.NewWorker(db, emb, vs).ReindexAll(ctx)
	if err != nil {
		return err
	}
	info := emb.Info()
	fmt.Fprintf(stdout, "reindexed %d memories (%s/%s %d-dim -> %s)\n", n, info.Provider, info.Model, info.Dim, vs.BackendName())
	return nil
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

func runKB(ctx context.Context, args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New("kb requires subcommand: index | watch | list | search | reindex")
	}
	sub, rest := args[0], args[1:]
	fs := flag.NewFlagSet("kb "+sub, flag.ContinueOnError)
	dbPath := fs.String("db", defaultDBPath(), "SQLite database path")
	ns := fs.String("namespace", "default", "Namespace")
	limit := fs.Int("limit", 10, "Maximum results")
	vf := bindVectorFlags(fs)
	if err := fs.Parse(rest); err != nil {
		return err
	}

	db, err := sqlite.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	emb, vs, err := buildVectorStack(ctx, db, vf)
	if err != nil {
		return err
	}
	if vs != nil {
		defer vs.Close()
	}
	idx := kb.NewIndexer(db).WithEmbedder(emb)

	switch sub {
	case "index":
		if fs.NArg() != 1 {
			return errors.New("kb index requires <path>")
		}
		st, err := idx.IndexPath(ctx, *ns, fs.Arg(0))
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "indexed=%d unchanged=%d skipped=%d chunks=%d\n", st.Indexed, st.Unchanged, st.Skipped, st.Chunks)
		return nil
	case "reindex":
		n, err := idx.ReindexKB(ctx, *ns)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "reindexed %d kb chunks (namespace=%s)\n", n, *ns)
		return nil
	case "watch":
		if fs.NArg() != 1 {
			return errors.New("kb watch requires <path>")
		}
		fmt.Fprintf(stdout, "watching %s (namespace=%s)...\n", fs.Arg(0), *ns)
		return idx.Watch(ctx, *ns, fs.Arg(0))
	case "list":
		docs, err := db.ListKBDocuments(ctx, *ns, *limit)
		if err != nil {
			return err
		}
		for _, d := range docs {
			fmt.Fprintf(stdout, "[%s] %s (%d chunks)\n", d.ID, d.SourcePath, d.ChunkCount)
		}
		return nil
	case "search":
		q := strings.TrimSpace(strings.Join(fs.Args(), " "))
		if q == "" {
			return errors.New("kb search requires a query")
		}
		hits, err := idx.Search(ctx, *ns, q, *limit)
		if err != nil {
			return err
		}
		for i, h := range hits {
			fmt.Fprintf(stdout, "%d. %s [%s] (%.3f)\n   %s\n", i+1, h.SourcePath, h.Heading, h.Score, strings.ReplaceAll(h.Text, "\n", " "))
		}
		return nil
	default:
		return fmt.Errorf("unknown kb subcommand %q", sub)
	}
}

func runBench(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	dataset := fs.String("dataset", "", "Path to LoCoMo, LongMemEval, or native JSON dataset (empty = built-in suite)")
	maxCases := fs.Int("max", 0, "Optional maximum number of QA cases to evaluate (0 = all)")
	asJSON := fs.Bool("json", false, "Output JSON report")
	vf := bindVectorFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}

	dir, err := os.MkdirTemp("", "memdock-bench-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	var emb embedder.Embedder
	switch strings.ToLower(strings.TrimSpace(vf.embedder)) {
	case "", "none":
	case "openai":
		emb = embedder.NewOpenAI(vf.embedURL, vf.embedKey, vf.embedModel, 0).WithPrefixes(vf.embedQueryPrefix, vf.embedDocPrefix)
	case "ollama":
		emb = embedder.NewOllama(vf.embedURL, vf.embedModel, 0).WithPrefixes(vf.embedQueryPrefix, vf.embedDocPrefix)
	default:
		return fmt.Errorf("unknown embedder %q (use none, openai, or ollama)", vf.embedder)
	}

	var rep bench.Report
	if strings.TrimSpace(*dataset) != "" {
		rep, err = bench.RunDatasetWithOptions(ctx, dir, *dataset, *maxCases, bench.Options{
			Embedder: emb,
			Reranker: buildReranker(vf),
		})
	} else {
		rep, err = bench.Run(ctx, dir)
	}
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(stdout).Encode(rep)
	}
	fmt.Fprintf(stdout, "memdock benchmark [%s]: %d/%d passed | Recall@1=%.0f%% | Recall@5=%.0f%% | MRR=%.2f | Abstention=%.0f%% | p50=%s p95=%s\n",
		rep.Format, rep.Passed, rep.Total, rep.RecallAt1*100, rep.RecallAt5*100, rep.MRR, rep.Abstention*100, rep.P50Latency, rep.P95Latency)
	for _, c := range rep.Cases {
		mark := "PASS"
		if !c.Passed {
			mark = "FAIL"
		}
		fmt.Fprintf(stdout, "  [%s] %-22s rank=%d (%s) query=%q\n", mark, c.Category, c.Rank, c.Latency, c.Query)
	}
	return nil
}
