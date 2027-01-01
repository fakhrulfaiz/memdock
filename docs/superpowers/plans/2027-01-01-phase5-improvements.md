# `memdock` Phase 5 — Production Polish & Ecosystem Improvements Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Upgrade `memdock` from a complete v0.1 engine into a production-ready, release-grade Go project: hybrid vector search on Knowledge Base chunks, a Postgres `pgvector` adapter, Tier-1 near-duplicate detection + scheduled reflection, rock-solid `fsnotify` watching + HTML/PDF parsing, real LoCoMo/LongMemEval dataset evaluation, and GitHub Actions CI + GoReleaser binary releases.

**Architecture:** Builds cleanly on existing Go interfaces (`domain.Store`, `vector.Store`, `embedder.Embedder`, `llm.Client`, `kb.Indexer`, `pipeline.Worker`) with zero breaking changes to Tier-0 offline mode or `CGO_ENABLED=0` static builds.

**Tech Stack:** Go 1.24+ (`CGO_ENABLED=0`), `modernc.org/sqlite`, `github.com/jackc/pgx/v5` (pure Go), `github.com/fsnotify/fsnotify`, `golang.org/x/net/html`, GitHub Actions, GoReleaser.

**Spec:** [docs/architecture.md](../../architecture.md)

## Global Constraints

- Pure Go, `CGO_ENABLED=0` — every new dependency (`pgx/v5`, HTML/PDF parsers) must compile without CGO.
- Zero regressions on Tier-0 offline mode (no external DB or API key required by default).
- Strict Memory vs. Knowledge Base table separation preserved.
- All commits on `develop` in `/home/mffaiz/code/memdock` as `fakhrulfaiz <fakhrulfaiz2003@gmail.com>` with no AI attribution.

## Review Focus

- **KB vector isolation:** KB chunk vectors must never collide with or appear in Memory `Recall` results (separate collection/prefix, pinned in Task 1).
- **`pgvector` dimension & SQL safety:** Parameterized queries only, valid identifier validation for table names, and loud `vector.ErrDimensionMismatch` on dim conflict (pinned in Task 2).
- **Near-dup threshold safety:** Near-duplicate detection must be strictly scoped to `(namespace, user, project, agent)` and never merge memories across namespaces (pinned in Task 3).
- **`fsnotify` debounce & delete cleanup:** Rapid multi-write editor saves coalesce into one re-index, and deleted/renamed files are cleanly removed from `kb_documents`, `kb_chunks`, and `kb_chunks_fts` (pinned in Task 4).
- **Benchmark dataset streaming:** Malformed or missing dataset files return clean errors without panicking or leaving temp dirs behind (pinned in Task 5).

---

### Task 1: Hybrid Vector Search on Knowledge Base Chunks + Optional Reranker

**Files:**
- Modify: `internal/store/sqlite/migrations.go` (Migration v4: `kb_embeddings` table)
- Modify: `internal/kb/indexer.go` (add `WithVector(emb, vs)` + `ReindexKB` + RRF fusion in `Search`)
- Create: `internal/retrieval/rerank.go` (`Reranker` interface + optional HTTP/LLM reranker)
- Modify: `cmd/memdock/main.go`, `internal/api/kb.go`, `internal/mcp/server.go`
- Test: `internal/kb/hybrid_test.go`

**Interfaces:**
- Produces:
  - `(*kb.Indexer).WithVector(emb embedder.Embedder, vs vector.Store) *kb.Indexer`
  - `(*kb.Indexer).ReindexKB(ctx context.Context, namespace string) (int, error)`
  - `retrieval.Reranker` interface: `Rerank(ctx context.Context, query string, docs []string) ([]float64, error)`

- [ ] **Step 1: Write failing test `TestKBHybridBM25AndVectorSearch` in `internal/kb/hybrid_test.go`**
  Index two Markdown docs, embed with a fake 3D embedder, query a synonym that has zero lexical overlap, assert the semantically matching chunk ranks #1 via vector RRF and never appears in `db.ListMemories`.
- [ ] **Step 2: Run test to verify it fails**
  Run: `CGO_ENABLED=0 go test ./internal/kb -run TestKBHybrid -v`
- [ ] **Step 3: Add Migration v4 (`kb_embeddings`), wire `WithVector` + RRF into `kb.Indexer`, add `internal/retrieval/rerank.go`, and wire `memdock kb reindex`**
- [ ] **Step 4: Run tests to verify PASS**
  Run: `CGO_ENABLED=0 go test -count=1 ./internal/kb ./internal/retrieval -v`
- [ ] **Step 5: Commit**
  `git commit -m "add hybrid vector search for Knowledge Base chunks and optional Reranker interface"`

---

### Task 2: Postgres `pgvector` External VectorStore Adapter

**Files:**
- Create: `internal/vector/pgvector/store.go`
- Test: `internal/vector/pgvector/store_test.go`
- Modify: `cmd/memdock/main.go` (add `--vector pgvector`, `--pg-dsn`, `--pg-table` / `MEMDOCK_PG_DSN`)

**Interfaces:**
- Consumes: `vector.Store`, `embedder.Info`
- Produces: `pgvector.New(ctx context.Context, dsn, table string) (*pgvector.Store, error)` implementing `vector.Store`

- [ ] **Step 1: Add `github.com/jackc/pgx/v5` and write unit tests in `internal/vector/pgvector/store_test.go`**
  Test vector literal formatting (`[0.1,0.2,0.3]`), SQL table-name identifier validation (rejecting injection chars), scope filter SQL builder, and optional live Postgres integration test gated behind `MEMDOCK_TEST_PG_DSN`.
- [ ] **Step 2: Run test to verify it fails**
  Run: `CGO_ENABLED=0 go test ./internal/vector/pgvector -v`
- [ ] **Step 3: Implement `internal/vector/pgvector/store.go` and wire `--vector pgvector` in `cmd/memdock/main.go`**
  Auto-run `CREATE EXTENSION IF NOT EXISTS vector`, `CREATE TABLE IF NOT EXISTS ...`, HNSW cosine index, `EnsureModel` dim check, `Reset`, `Upsert`, `Delete`, and scope-filtered `<=>` cosine `Search`.
- [ ] **Step 4: Run tests to verify PASS**
  Run: `CGO_ENABLED=0 go test -count=1 ./internal/vector/... ./cmd/memdock -v`
- [ ] **Step 5: Commit**
  `git commit -m "add pure-Go Postgres pgvector VectorStore adapter"`

---

### Task 3: Tier-1 Cosine Near-Duplicate Guard & Scheduled Auto-Reflection

**Files:**
- Create: `internal/pipeline/dedup.go`
- Create: `internal/pipeline/scheduler.go`
- Modify: `internal/api/handlers.go`, `internal/mcp/server.go`, `cmd/memdock/main.go` (`--dedup-threshold`, `--reflect-every`)
- Test: `internal/pipeline/dedup_test.go`

**Interfaces:**
- Produces:
  - `(*pipeline.Worker).FindNearDuplicate(ctx context.Context, scope domain.Scope, content string, threshold float64) (string, float64, error)`
  - `(*pipeline.Worker).StartReflectScheduler(ctx context.Context, interval time.Duration, namespaces []string)`

- [ ] **Step 1: Write failing tests in `internal/pipeline/dedup_test.go`**
  1. `TestFindNearDuplicateRespectsScope`: adding a paraphrased memory with cosine `>= 0.92` in the same namespace returns the existing ID; same paraphrase in a different namespace returns `""`.
  2. `TestReflectSchedulerRunsAndStopsCleanly`: starts scheduler with `20ms` interval against a stub LLM, asserts reflection runs at least once and exits promptly on `ctx` cancellation.
- [ ] **Step 2: Run tests to verify they fail**
  Run: `CGO_ENABLED=0 go test ./internal/pipeline -run "TestFindNearDuplicate|TestReflectScheduler" -v`
- [ ] **Step 3: Implement `dedup.go`, `scheduler.go`, and wire `--dedup-threshold` / `--reflect-every` in `cmd/memdock/main.go`**
- [ ] **Step 4: Run tests to verify PASS**
  Run: `CGO_ENABLED=0 go test -count=1 ./internal/pipeline -v`
- [ ] **Step 5: Commit**
  `git commit -m "add Tier-1 cosine near-duplicate guard and scheduled background reflection"`

---

### Task 4: KB Watcher Polish (`Remove`/`Rename`, Debouncing) & HTML/PDF Extraction

**Files:**
- Modify: `internal/store/sqlite/kb.go` (add `DeleteKBDocumentByPath(ctx, namespace, path) error`)
- Modify: `internal/domain/store.go`
- Create: `internal/kb/extract.go` (pure-Go HTML text extractor via `golang.org/x/net/html` + lightweight plain-text PDF extractor)
- Modify: `internal/kb/indexer.go` (add 300ms per-path debouncer, handle `Remove`/`Rename`, walk newly created subdirs, support single-file watch, index `.html` & `.pdf`)
- Test: `internal/kb/watch_test.go`

- [ ] **Step 1: Write failing tests in `internal/kb/watch_test.go`**
  1. `TestHTMLTextExtraction`: strips `<script>`, `<style>`, and tags cleanly, preserving headings and body text.
  2. `TestWatchHandlesCreateModifyAndDelete`: starts `Watch` on a temp dir, writes a `.md` file, verifies it's searchable, deletes the file, and verifies it's removed from `ListKBDocuments` and `Search`.
- [ ] **Step 2: Run tests to verify they fail**
  Run: `CGO_ENABLED=0 go test ./internal/kb -run "TestHTML|TestWatch" -v`
- [ ] **Step 3: Implement `DeleteKBDocumentByPath`, `internal/kb/extract.go`, and debounced `Watch` in `internal/kb/indexer.go`**
- [ ] **Step 4: Run tests to verify PASS**
  Run: `CGO_ENABLED=0 go test -count=1 ./internal/kb ./internal/store/sqlite -v`
- [ ] **Step 5: Commit**
  `git commit -m "add KB watch delete/debounce handling and pure-Go HTML/PDF text extraction"`

---

### Task 5: LoCoMo / LongMemEval JSON Dataset Loader in `memdock bench`

**Files:**
- Create: `internal/bench/dataset.go`
- Modify: `internal/bench/bench.go` (add `RunDataset(ctx, tempDir, datasetPath)` + `RecallAt1` metric + proper p95 percentile math)
- Modify: `cmd/memdock/main.go` (`memdock bench [--dataset path.json] [--json]`)
- Test: `internal/bench/dataset_test.go`

- [ ] **Step 1: Write failing test `TestRunDatasetJSON` in `internal/bench/dataset_test.go`**
  Write a small JSON dataset fixture in `t.TempDir()` containing sessions, graph edges, and QA pairs (including an abstention pair), run `bench.RunDataset`, assert `RecallAt1`, `RecallAt5`, `MRR`, and `Abstention` are computed accurately, and assert malformed JSON returns a clean error.
- [ ] **Step 2: Run test to verify it fails**
  Run: `CGO_ENABLED=0 go test ./internal/bench -run TestRunDatasetJSON -v`
- [ ] **Step 3: Implement `internal/bench/dataset.go` and wire `--dataset` / `--json` flags in `cmd/memdock/main.go`**
- [ ] **Step 4: Run tests to verify PASS**
  Run: `CGO_ENABLED=0 go test -count=1 ./internal/bench ./cmd/memdock -v`
- [ ] **Step 5: Commit**
  `git commit -m "add JSON dataset loader and Recall@1/JSON output to memdock bench"`

---

### Task 6: GitHub Actions CI & GoReleaser Multi-OS Static Releases

**Files:**
- Create: `.github/workflows/ci.yml`
- Create: `.github/workflows/release.yml`
- Create: `.goreleaser.yaml`

- [ ] **Step 1: Create `.github/workflows/ci.yml`**
  Runs on push/PR to `develop` and `main`: sets up Go 1.24+, runs `CGO_ENABLED=0 go vet ./...`, `CGO_ENABLED=0 go test -count=1 ./...`, and `CGO_ENABLED=0 go build ./cmd/memdock`.
- [ ] **Step 2: Create `.goreleaser.yaml` and `.github/workflows/release.yml`**
  Builds `CGO_ENABLED=0` static binaries for `linux`, `darwin`, `windows` (`amd64` + `arm64`) with checksums on `v*` tag pushes.
- [ ] **Step 3: Verify YAML syntax & run full local verification (`go vet`, `go test -count=1 ./...`, `go build`)**
- [ ] **Step 4: Commit & push**
  `git commit -m "add GitHub Actions CI and GoReleaser multi-OS static binary releases"`
