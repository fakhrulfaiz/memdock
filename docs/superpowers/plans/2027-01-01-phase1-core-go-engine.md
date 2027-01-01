# `memcore` Phase 1 — Core Go Memory Engine Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship a standalone, single-binary, CGO-free Go memory engine (`memcore`) with SQLite WAL/FTS5 storage, Letta-style Working Blocks, bi-temporal Knowledge Graph with pure-Go Personalized PageRank, explainable RRF + Ebbinghaus decay retrieval, a compact MCP server, native + Mem0-compat HTTP API, CLI, and an embedded pure-Go Inspector UI.

**Architecture:** Hexagonal Go layout under `/home/mffaiz/code/agent-memory` where `internal/domain` defines pure types and storage/service contracts, `internal/store/sqlite` persists everything in one portable SQLite file (`modernc.org/sqlite`), `internal/graph` runs in-memory Personalized PageRank over active bi-temporal edges, `internal/retrieval` fuses lexical + graph signals via RRF and Ebbinghaus decay, and `internal/api`, `internal/ui`, `internal/mcp`, and `cmd/memcore` expose the core without duplicating business logic.

**Tech Stack:** Go 1.24+ (CGO-free), `modernc.org/sqlite` (WAL + FTS5), `github.com/modelcontextprotocol/go-sdk`, Go stdlib `net/http` (1.22+ routing), `html/template`, `//go:embed`, `testing` (table-driven tests).

**Spec:** [docs/architecture.md](../../architecture.md)

## Global Constraints

- Pure Go, `CGO_ENABLED=0` — must build and pass `go test ./...` with no C compiler required.
- Zero external databases and zero required LLM/embedding API keys in Phase 1 (Tier 0 works offline out of the box).
- Single binary `memcore` with Inspector UI embedded via `//go:embed` (zero Node/npm build step).
- Multi-tenant scoping (`namespace`, `scope_user`, `scope_project`, `scope_agent`) enforced in every table and query from day 1; default `namespace = "default"`.
- Strict separation between Memory tables (`working_blocks`, `memories`, `memory_links`, `entities`, `edges`, `memory_events`) and future Knowledge Base tables (`kb_*` reserved for Phase 4).
- All commits on `develop` in `/home/mffaiz/code/agent-memory` as `fakhrulfaiz <fakhrulfaiz2003@gmail.com>` with no AI attribution.

## Review Focus

- **FTS5 syntax-breaking queries** (`C++`, `foo-bar:baz`, `"unbalanced`, `AND OR NOT`) must never return a SQLite syntax error; they sanitize cleanly into safe FTS5 token queries (pinned in Task 5).
- **Bi-temporal time-travel boundaries (`as_of`)** must treat `[valid_from, valid_to)` as half-open so an edge superseded at `T2` is visible at `T1 < T2` and hidden at `T2` (pinned in Task 4).
- **Concurrent Working Block writes & length caps** must reject stale `expected_version` with `ErrVersionConflict` and reject `len(content) > max_chars` with `ErrBlockTooLarge` (pinned in Task 3).
- **Degenerate graphs in Personalized PageRank** (empty graph, dangling nodes, self-loops, cycles, missing seeds) must converge cleanly with finite scores summing ≤ 1.0 and zero NaN/Inf (pinned in Task 4).
- **Namespace isolation** must prevent any leakage across namespaces in `ListMemories`, FTS5 lexical search, and PPR graph traversal (pinned in Task 2 and Task 5).

---

## File Map

- `go.mod`, `go.sum` — Go module `github.com/fakhrulfaiz/agent-memory`
- `internal/domain/types.go` — Core domain structs (`Scope`, `Memory`, `MemoryType`, `WorkingBlock`, `Entity`, `Edge`, `MemoryLink`, `MemoryEvent`, `RecallQuery`, `RecallResult`, `ScoreBreakdown`) and sentinel errors (`ErrNotFound`, `ErrDuplicate`, `ErrVersionConflict`, `ErrBlockTooLarge`, `ErrInvalidInput`)
- `internal/domain/store.go` — `Store` interface consumed by retrieval, API, MCP, and CLI
- `internal/store/sqlite/db.go`, `migrations.go` — SQLite connection (`WAL`, `foreign_keys=ON`), schema migrations, FTS5 setup
- `internal/store/sqlite/memories.go` — Memory CRUD, SHA-256 exact dedup, `supersedes_id`, FTS5 sync, `ReinforceMemory`, `ListEvents`
- `internal/store/sqlite/blocks.go` — Working Blocks CRUD with optimistic version checks and `max_chars` guard
- `internal/store/sqlite/graph.go` — `Entity`, `Edge` (bi-temporal), and `MemoryLink` CRUD + `as_of` graph snapshot loader
- `internal/graph/ppr.go` — Pure-Go damped Personalized PageRank over sparse adjacency graph
- `internal/retrieval/sanitize.go`, `decay.go`, `engine.go` — FTS5 query sanitizer, Ebbinghaus decay math, RRF fusion, explainable `Recall`
- `internal/api/server.go`, `handlers.go`, `mem0.go` — Native REST API (`/v1/*`), optional Bearer API-key auth, SSE live event hub, thin Mem0-compat shim (`/v1/mem0/memories`)
- `internal/ui/ui.go`, `templates/*.html`, `static/app.css`, `static/app.js` — Embedded pure-Go Inspector UI (Memories & Blocks, Interactive SVG Graph Explorer with `as_of`, Retrieval Score Debugger, Audit Timeline)
- `internal/mcp/server.go` — Compact 7-tool MCP server (`remember`, `recall`, `forget`, `block_get`/`block_set`, `graph_link`, `graph_query`, `ingest_episode`) via `modelcontextprotocol/go-sdk`
- `cmd/memcore/main.go` — CLI entrypoint (`serve`, `mcp`, `add`, `recall`, `forget`, `block`, `graph`)

---

### Task 1: Go Module, Domain Contracts & SQLite Migrations

**Files:**
- Create: `go.mod`
- Create: `internal/domain/types.go`
- Create: `internal/domain/store.go`
- Create: `internal/store/sqlite/db.go`
- Create: `internal/store/sqlite/migrations.go`
- Test: `internal/store/sqlite/db_test.go`

**Interfaces:**
- Produces:
  - `domain.Scope{Namespace, User, Project, Agent string}` with `Normalize() Scope` (defaults `Namespace` to `"default"`)
  - `domain.Memory`, `domain.MemoryType` (`episodic`, `semantic`, `procedural`), `domain.WorkingBlock`, `domain.Entity`, `domain.Edge`, `domain.MemoryLink`, `domain.MemoryEvent`, `domain.ScoreBreakdown`, `domain.RecallQuery`, `domain.RecallResult`
  - Sentinel errors: `domain.ErrNotFound`, `domain.ErrVersionConflict`, `domain.ErrBlockTooLarge`, `domain.ErrInvalidInput`
  - `domain.Store` interface (methods implemented across Tasks 2–4)
  - `sqlite.Open(dsn string) (*sqlite.DB, error)` and `(*sqlite.DB).Close() error`

- [ ] **Step 1: Initialize git repo & Go module in `/home/mffaiz/code/agent-memory`**

Run `git init -b develop` and `go mod init github.com/fakhrulfaiz/agent-memory`, then add `modernc.org/sqlite` (verify `go version` is ≥ 1.24 first; install Go if missing).

- [ ] **Step 2: Write the failing DB migration test in `internal/store/sqlite/db_test.go`**

```go
func TestOpenAppliesMigrationsIdempotently(t *testing.T) {
	path := filepath.Join(t.TempDir(), "memcore.db")
	db, err := sqlite.Open(path)
	if err != nil {
		t.Fatalf("first Open: %v", err)
	}
	defer db.Close()

	// Verify WAL mode, foreign keys, core tables, and FTS5 table exist.
	for _, tbl := range []string{
		"working_blocks", "memories", "memories_fts",
		"memory_links", "entities", "edges", "memory_events",
	} {
		var name string
		err := db.SQL().QueryRow(
			"SELECT name FROM sqlite_master WHERE name = ?", tbl,
		).Scan(&name)
		if err != nil || name != tbl {
			t.Fatalf("expected table %s, got err=%v", tbl, err)
		}
	}

	// Re-opening must be idempotent.
	db2, err := sqlite.Open(path)
	if err != nil {
		t.Fatalf("second Open: %v", err)
	}
	db2.Close()
}
```

- [ ] **Step 3: Run test to verify it fails**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite -run TestOpenAppliesMigrationsIdempotently -v`
Expected: FAIL (packages/functions not defined).

- [ ] **Step 4: Implement `internal/domain/types.go`, `internal/domain/store.go`, `internal/store/sqlite/db.go`, and `internal/store/sqlite/migrations.go`**

Define the exact schema from `docs/architecture.md` §6 (`working_blocks`, `memories`, `memories_fts`, `memory_links`, `entities`, `edges`, `memory_events`) with `PRAGMA journal_mode=WAL; PRAGMA synchronous=NORMAL; PRAGMA foreign_keys=ON;` and a `schema_migrations` version table.

- [ ] **Step 5: Run test to verify it passes**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite -v`
Expected: PASS.

- [ ] **Step 6: Commit**

```bash
git add docs/architecture.md go.mod go.sum internal/domain internal/store/sqlite
git commit -m "init memcore module, domain types, and SQLite schema migrations"
```

---

### Task 2: Memory CRUD, SHA-256 Dedup, Superseding & Audit Log

**Files:**
- Create: `internal/store/sqlite/memories.go`
- Test: `internal/store/sqlite/memories_test.go`

**Interfaces:**
- Consumes: `domain.Memory`, `domain.Scope`, `domain.MemoryEvent`, `sqlite.DB`
- Produces:
  - `(*sqlite.DB).AddMemory(ctx context.Context, m domain.Memory, supersedesID string) (domain.Memory, bool, error)` — returns `(memory, deduplicated, err)`
  - `(*sqlite.DB).GetMemory(ctx context.Context, id string) (domain.Memory, error)`
  - `(*sqlite.DB).ListMemories(ctx context.Context, filter domain.MemoryFilter) ([]domain.Memory, error)`
  - `(*sqlite.DB).ForgetMemory(ctx context.Context, id, actor string) error`
  - `(*sqlite.DB).ReinforceMemory(ctx context.Context, id string) error`
  - `(*sqlite.DB).SearchMemoriesFTS(ctx context.Context, scope domain.Scope, ftsQuery string, limit int) ([]domain.LexicalHit, error)`
  - `(*sqlite.DB).ListEvents(ctx context.Context, memoryID string, limit int) ([]domain.MemoryEvent, error)`

- [ ] **Step 1: Write failing tests in `internal/store/sqlite/memories_test.go`**

Table-driven / focused tests asserting:
1. `TestAddMemoryDedup`: adding identical normalized content in the same scope returns `deduplicated=true` and the existing ID (no duplicate row); same content in a *different* namespace creates a distinct row.
2. `TestAddMemorySupersedes`: passing `supersedesID` sets `valid_to` and `expired_at` on the old memory, creates a `supersedes` row in `memory_links`, and appends `SUPERSEDE` + `ADD` audit rows in `memory_events`.
3. `TestNamespaceIsolation`: `ListMemories` and `SearchMemoriesFTS` with `Namespace: "work"` never return memories from `Namespace: "personal"`.
4. `TestForgetAndReinforce`: `ForgetMemory` hides a memory from default `ListMemories`/`SearchMemoriesFTS` while preserving audit history; `ReinforceMemory` increments `access_count` and increases `stability` (capped at 365 days).

- [ ] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite -run "TestAddMemory|TestNamespaceIsolation|TestForget" -v`
Expected: FAIL (methods undefined).

- [ ] **Step 3: Implement `internal/store/sqlite/memories.go`**

Use a single SQLite transaction for `AddMemory` (SHA-256 of trimmed content + scope check → insert `memories` + insert `memories_fts` + optional supersede update & `memory_links` + `memory_events`). Use `crypto/rand` ULID/hex IDs (no external UUID dependency required).

- [ ] **Step 4: Run tests to verify they pass**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/sqlite/memories.go internal/store/sqlite/memories_test.go
git commit -m "add memory CRUD, SHA-256 dedup, superseding, and audit log"
```

---

### Task 3: Working Blocks (Letta-Style Pinned Memory)

**Files:**
- Create: `internal/store/sqlite/blocks.go`
- Test: `internal/store/sqlite/blocks_test.go`

**Interfaces:**
- Consumes: `domain.WorkingBlock`, `domain.Scope`, `domain.ErrNotFound`, `domain.ErrVersionConflict`, `domain.ErrBlockTooLarge`
- Produces:
  - `(*sqlite.DB).GetBlock(ctx context.Context, scope domain.Scope, label string) (domain.WorkingBlock, error)`
  - `(*sqlite.DB).SetBlock(ctx context.Context, scope domain.Scope, label, content string, maxChars, expectedVersion int) (domain.WorkingBlock, error)`
  - `(*sqlite.DB).ListBlocks(ctx context.Context, scope domain.Scope) ([]domain.WorkingBlock, error)`
  - `(*sqlite.DB).DeleteBlock(ctx context.Context, scope domain.Scope, label string) error`

- [ ] **Step 1: Write failing tests in `internal/store/sqlite/blocks_test.go`**

Tests asserting:
1. `TestBlockCreateUpdateAndOptimisticLock`: creating `user_profile` returns `version=1`; updating with `expectedVersion=1` succeeds with `version=2`; updating with stale `expectedVersion=1` returns `domain.ErrVersionConflict` and leaves `version=2` untouched.
2. `TestBlockMaxCharsEnforced`: `SetBlock` with `maxChars=20` and a 25-char string returns `domain.ErrBlockTooLarge`.
3. `TestBlockScopeIsolation`: blocks with the same label in different namespaces/projects are isolated.

- [ ] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite -run TestBlock -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/store/sqlite/blocks.go`**

Default `maxChars = 4000` when `<= 0`. When `expectedVersion == 0`, allow upsert/create; when `expectedVersion > 0`, run `UPDATE ... WHERE ... AND version = ?` and return `domain.ErrVersionConflict` if `RowsAffected() == 0`.

- [ ] **Step 4: Run tests to verify they pass**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/sqlite/blocks.go internal/store/sqlite/blocks_test.go
git commit -m "add Working Blocks store with optimistic versioning and size caps"
```

---

### Task 4: Bi-Temporal Knowledge Graph Store & Pure-Go Personalized PageRank

**Files:**
- Create: `internal/store/sqlite/graph.go`
- Create: `internal/graph/ppr.go`
- Test: `internal/store/sqlite/graph_test.go`
- Test: `internal/graph/ppr_test.go`

**Interfaces:**
- Consumes: `domain.Entity`, `domain.Edge`, `domain.MemoryLink`, `domain.Scope`
- Produces:
  - `(*sqlite.DB).UpsertEntity(ctx context.Context, e domain.Entity) (domain.Entity, error)`
  - `(*sqlite.DB).AddEdge(ctx context.Context, edge domain.Edge) (domain.Edge, error)`
  - `(*sqlite.DB).ExpireEdge(ctx context.Context, edgeID string, validTo time.Time) error`
  - `(*sqlite.DB).QueryGraph(ctx context.Context, namespace string, asOf *time.Time) ([]domain.Entity, []domain.Edge, error)`
  - `(*sqlite.DB).FindEntitiesByQuery(ctx context.Context, namespace, query string, limit int) ([]domain.Entity, error)`
  - `graph.PersonalizedPageRank(edges []domain.Edge, seeds map[string]float64, opts graph.PPROptions) map[string]float64` (`DefaultPPROptions`: `Alpha=0.85`, `MaxIter=30`, `Tol=1e-6`)

- [ ] **Step 1: Write failing tests in `internal/store/sqlite/graph_test.go` and `internal/graph/ppr_test.go`**

Tests asserting:
1. `TestBiTemporalAsOfQueries`: create edge `Alice --lives_in--> NYC` valid from `T0`, expire it at `T2`, add `Alice --lives_in--> Austin` valid from `T2`. Assert `QueryGraph(ns, &T1)` returns NYC only, `QueryGraph(ns, &T2)` returns Austin only, and `QueryGraph(ns, nil)` (current) returns Austin only.
2. `TestPPRMultiHopRanking`: on `A -> B -> C` plus unrelated `D -> E`, seeding `A` ranks `A > B > C > 0` and gives `D, E == 0`.
3. `TestPPRDegenerateGraphs`: table-driven tests for empty graph, self-loop `A -> A`, 2-cycle `A <-> B`, dangling node `A -> B` (out-degree 0), and seed not present in graph — assert no NaN/Inf, all scores `>= 0`, sum `<= 1.0001`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite ./internal/graph -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/store/sqlite/graph.go` and `internal/graph/ppr.go`**

Treat edges as undirected (or bidirectional with configurable weight) during PPR traversal so entity-to-entity multi-hop associations flow both ways; redistribute dangling-node mass back to the normalized seed distribution so probabilities stay well-behaved.

- [ ] **Step 4: Run tests to verify they pass**

Run: `CGO_ENABLED=0 go test ./internal/store/sqlite ./internal/graph -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/store/sqlite/graph.go internal/store/sqlite/graph_test.go internal/graph/ppr.go internal/graph/ppr_test.go
git commit -m "add bi-temporal knowledge graph store and pure-Go Personalized PageRank"
```

---

### Task 5: Hybrid Retrieval Engine (BM25 + Graph PPR → RRF → Ebbinghaus Decay)

**Files:**
- Create: `internal/retrieval/sanitize.go`
- Create: `internal/retrieval/decay.go`
- Create: `internal/retrieval/engine.go`
- Test: `internal/retrieval/engine_test.go`

**Interfaces:**
- Consumes: `domain.Store` (`SearchMemoriesFTS`, `FindEntitiesByQuery`, `QueryGraph`, `GetMemory`, `ReinforceMemory`), `graph.PersonalizedPageRank`
- Produces:
  - `retrieval.SanitizeFTSQuery(raw string) string`
  - `retrieval.EbbinghausDecay(lastAccessed, now time.Time, stabilityDays float64) float64`
  - `retrieval.NewEngine(store domain.Store) *retrieval.Engine`
  - `(*retrieval.Engine).Recall(ctx context.Context, q domain.RecallQuery) ([]domain.RecallResult, error)`

- [ ] **Step 1: Write failing tests in `internal/retrieval/engine_test.go`**

Tests asserting:
1. `TestSanitizeFTSQuery`: table-driven inputs (`"C++ template"`, `"foo-bar:baz"`, `"\"unbalanced"`, `"AND OR NOT"`, `""`) never produce invalid FTS5 syntax when executed against real SQLite FTS5.
2. `TestEbbinghausDecay`: `0` days elapsed → `1.0`; `stabilityDays` elapsed → `0.5` (±0.001); negative/zero stability falls back safely.
3. `TestRecallFusesLexicalAndGraphPPR`: store memory M1 mentioning entity `Alice` (not mentioning `Postgres`), link `Alice --maintains--> Payments --uses--> Postgres` backed by M2; recall `"Alice"` surfaces both M1 (lexical + graph) and M2 (2-hop graph PPR) with non-zero `ScoreBreakdown{LexicalRank, GraphPPR, RRFScore, DecayFactor, FinalScore}`.
4. `TestRecallNamespaceIsolation`: recall in `work` never returns hits from `personal`.

- [ ] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/retrieval -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/retrieval/sanitize.go`, `decay.go`, and `engine.go`**

Extract alphanumeric/unicode tokens, quote each token for FTS5 joined with `OR` (so multi-word queries match gracefully), fuse BM25 rank + Graph PPR rank using `1.0 / (60.0 + rank)`, multiply by `decay * (0.5 + 0.5*importance) * confidence`, sort descending, and call `ReinforceMemory` for returned hits.

- [ ] **Step 4: Run tests to verify they pass**

Run: `CGO_ENABLED=0 go test ./internal/retrieval -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/retrieval
git commit -m "add hybrid retrieval engine with FTS5 sanitizer, Graph PPR, RRF, and Ebbinghaus decay"
```

---

### Task 6: HTTP API (Native + Mem0 Shim + SSE) & Embedded Inspector UI

**Files:**
- Create: `internal/api/server.go`
- Create: `internal/api/handlers.go`
- Create: `internal/api/mem0.go`
- Create: `internal/ui/ui.go`
- Create: `internal/ui/templates/index.html`
- Create: `internal/ui/static/app.css`
- Create: `internal/ui/static/app.js`
- Test: `internal/api/server_test.go`

**Interfaces:**
- Consumes: `domain.Store`, `*retrieval.Engine`
- Produces:
  - `api.NewHandler(store domain.Store, engine *retrieval.Engine, opts api.Options) http.Handler` (`Options{APIKey string}`)
  - Routes:
    - `GET /` and `GET /static/*` — Embedded Inspector UI (`//go:embed`)
    - `GET /healthz`
    - `POST /v1/memories`, `GET /v1/memories`, `DELETE /v1/memories/{id}`
    - `POST /v1/recall`
    - `GET /v1/blocks`, `PUT /v1/blocks/{label}`, `DELETE /v1/blocks/{label}`
    - `POST /v1/graph/link`, `GET /v1/graph` (supports `?namespace=&as_of=`)
    - `GET /v1/events` (JSON) and `GET /v1/events/stream` (SSE)
    - `POST /v1/mem0/memories`, `POST /v1/mem0/memories/search` (thin Mem0-compatible shim)

- [ ] **Step 1: Write failing tests in `internal/api/server_test.go`**

Using `httptest.NewServer`:
1. `TestAPILifecycle`: create memory → recall with score breakdown → set/get working block → create graph link → query graph → verify `/v1/events` records actions.
2. `TestAPIKeyMiddleware`: when `APIKey` is configured, `/v1/memories` without `Authorization: Bearer <key>` returns `401`; with valid key returns `200`; `/healthz` stays `200`.
3. `TestMem0CompatShim`: `POST /v1/mem0/memories` with `{"messages":[{"role":"user","content":"I prefer Go"}],"user_id":"u1"}` stores memory and `POST /v1/mem0/memories/search` returns it.
4. `TestInspectorUIServed`: `GET /` returns `200` with `text/html` containing the 4 tabs (`Memories`, `Graph`, `Debugger`, `Audit`).

- [ ] **Step 2: Run tests to verify they fail**

Run: `CGO_ENABLED=0 go test ./internal/api -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/api/*` and `internal/ui/*`**

Build a crisp, dark-mode-ready pure-Go Inspector UI (`html/template` + vanilla JS/CSS embedded via `//go:embed`) with 4 views:
1. **Memories & Working Blocks** (create/filter/forget memories; edit pinned Working Blocks).
2. **Graph Explorer** (interactive SVG node-link layout + `as_of` timestamp picker + add-link form).
3. **Retrieval Score Debugger** (type a query → table showing `Lexical`, `Graph PPR`, `RRF`, `Decay`, `Final` score bars per result).
4. **Audit Timeline** (live `memory_events` feed).

- [ ] **Step 4: Run tests to verify they pass**

Run: `CGO_ENABLED=0 go test ./internal/api ./internal/ui -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/api internal/ui
git commit -m "add native + Mem0-compat HTTP API and embedded pure-Go Inspector UI"
```

---

### Task 7: Compact 7-Tool MCP Server (`modelcontextprotocol/go-sdk`)

**Files:**
- Create: `internal/mcp/server.go`
- Test: `internal/mcp/server_test.go`

**Interfaces:**
- Consumes: `domain.Store`, `*retrieval.Engine`
- Produces:
  - `mcp.NewServer(store domain.Store, engine *retrieval.Engine) *sdkmcp.Server`
  - Registers the 7 compact tools: `remember`, `recall`, `forget`, `block_get`, `block_set`, `graph_link`, `graph_query`, plus `ingest_episode` (stores raw episode in Tier 0; ready for Tier 2 LLM extraction).

- [ ] **Step 1: Add `github.com/modelcontextprotocol/go-sdk` to `go.mod` and write failing test in `internal/mcp/server_test.go`**

Use the SDK's in-memory client/server transport (`mcp.NewInMemoryTransports`) to:
1. List tools and assert all compact tools are registered with clean JSON schemas.
2. Call `remember`, `block_set`, `block_get`, `graph_link`, `graph_query`, `recall`, and `forget` end-to-end and verify structured JSON responses.

- [ ] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=0 go test ./internal/mcp -v`
Expected: FAIL.

- [ ] **Step 3: Implement `internal/mcp/server.go`**

Wire each typed Go tool handler cleanly onto `domain.Store` and `*retrieval.Engine`, returning compact JSON payloads optimized for low agent context overhead.

- [ ] **Step 4: Run test to verify it passes**

Run: `CGO_ENABLED=0 go test ./internal/mcp -v`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add go.mod go.sum internal/mcp
git commit -m "add compact MCP server using official Go MCP SDK"
```

---

### Task 8: `memcore` CLI Entrypoint & Full-Stack Verification

**Files:**
- Create: `cmd/memcore/main.go`
- Test: `cmd/memcore/main_test.go`

**Interfaces:**
- Consumes: `sqlite.Open`, `retrieval.NewEngine`, `api.NewHandler`, `mcp.NewServer`
- Produces:
  - Single binary `memcore` with subcommands:
    - `memcore serve [--db ~/.memcore/memcore.db] [--addr 127.0.0.1:8765] [--api-key ...]` (serves HTTP API + Inspector UI + Streamable HTTP MCP at `/mcp` with graceful `SIGINT`/`SIGTERM` shutdown)
    - `memcore mcp [--db ...]` (runs MCP over `stdio` for Claude Code / Codex / OpenCode / Antigravity)
    - `memcore add <content> [--type semantic] [--namespace default] [--project ...] [--importance 0.7]`
    - `memcore recall <query> [--namespace default] [--limit 10] [--json]`
    - `memcore forget <id>`
    - `memcore block get|set|list ...`
    - `memcore graph link|query ...`

- [ ] **Step 1: Write failing CLI integration test in `cmd/memcore/main_test.go`**

Run `run(ctx, args, stdout, stderr)` against a temp SQLite file:
1. `add` a memory → `recall` returns it with score explanation.
2. `block set user_profile "Prefers Go"` → `block get user_profile` prints `"Prefers Go"`.
3. `graph link Alice uses Go` → `graph query` outputs the edge.

- [ ] **Step 2: Run test to verify it fails**

Run: `CGO_ENABLED=0 go test ./cmd/memcore -v`
Expected: FAIL.

- [ ] **Step 3: Implement `cmd/memcore/main.go`**

Keep `main()` thin, delegating to testable `run(ctx context.Context, args []string, stdout, stderr io.Writer) error` using stdlib `flag.NewFlagSet` and `signal.NotifyContext`.

- [ ] **Step 4: Run full test suite & build static binary**

Run:
```bash
CGO_ENABLED=0 go test -race ./... 2>/dev/null || CGO_ENABLED=0 go test ./...
CGO_ENABLED=0 go build -o bin/memcore ./cmd/memcore
```
Expected: All packages PASS, `bin/memcore` builds cleanly with zero CGO.

- [ ] **Step 5: Commit**

```bash
git add cmd/memcore
git commit -m "add memcore CLI entrypoint with serve, mcp, and direct memory commands"
```
