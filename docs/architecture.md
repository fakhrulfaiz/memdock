# Agent Memory (`memcore`) — Architecture & Design

> **Working directory:** `/home/mffaiz/code/agent-memory`
> **Binary:** `memcore` (Go, single static binary, CGO-free)
> **Status:** Finalized design decisions (ready for approval)

---

## 1. Vision & Why Build This

Almost every full-featured open-source AI agent memory system today (**Mem0**, **Zep/Graphiti**, **Cognee**, **Letta**, **Hindsight**) is written in Python and requires **2–3 external databases** (Neo4j/FalkorDB + Qdrant/Chroma + Postgres/Redis) plus mandatory LLM calls on every write.

**Goal:** Build a **generic, standalone, single-binary Go memory engine** that anyone can drop in front of *any* agent or coding tool (Claude Code, Codex, OpenCode, Cursor, Antigravity, Agentry, or custom apps) with **zero external databases**.

It unifies the strongest ideas from open-source systems and research papers into one portable SQLite file:

| Research / OSS Inspiration | What We Take From It |
| :--- | :--- |
| **CoALA** | Clear memory types: `working` (core blocks), `episodic` (events), `semantic` (facts), `procedural` (rules/workflows) |
| **Mem0 / OpenMemory** | Simple `add / search / update / delete / history` API, cross-client MCP server, local Inspector UI |
| **Zep / Graphiti** | **Bi-temporal knowledge graph** (`valid_from`/`valid_to` + `created_at`/`expired_at`) so changed facts supersede instead of deleting history |
| **HippoRAG** | **Personalized PageRank (PPR)** over the entity graph for fast, single-step multi-hop retrieval (in pure Go, no Neo4j) |
| **A-MEM** | Associative memory links (`relates_to`, `supports`, `contradicts`, `supersedes`) between atomic memories |
| **Generative Agents + MemoryBank** | Composite ranking with **Ebbinghaus decay** (memories reinforced when accessed; unused noise fades) |
| **Hindsight** | Optional `retain / recall / reflect` loop synthesizing higher-level insights from raw episodes |
| **QMD / Supermemory** | Strict separation between **Memory** and **Knowledge Base** (watched local files/docs), both searchable via hybrid RRF |
| **2025 Memory Survey** | Admission control (dedup/poisoning guards), full **provenance** (who wrote what, when, confidence), and an immutable audit log |

---

## 2. Progressive 3-Tier Capability (Zero-LLM Core First)

The engine is useful immediately with **zero API keys**, and upgrades cleanly when you plug in an embedder or LLM:

- **Tier 0 — Zero-API / Offline Core (Default):**
  Agents (which *are* already LLMs) write structured memories, entities, and links directly via MCP/HTTP/CLI. Retrieval uses **SQLite FTS5 (BM25 lexical)** + **Bi-Temporal Graph (1–2 hop + Personalized PageRank)** + **Recency/Importance decay**. Zero latency, zero token cost.
- **Tier 1 — + Embedder (Optional):**
  Configure any OpenAI-compatible, Ollama, or local ONNX embedder → async worker computes embeddings and unlocks **3-way Hybrid Search** (BM25 + Vector Cosine + Graph PPR fused with Reciprocal Rank Fusion).
- **Tier 2 — + LLM Extractor & Reflector (Optional):**
  Configure any OpenAI/Anthropic/Gemini/Ollama model → unlocks Mem0/Graphiti/Hindsight-style `ingest(messages)` endpoint that asynchronously extracts facts & entities from raw transcripts, resolves contradictions via bi-temporal invalidation, and runs periodic reflection/consolidation.

---

## 3. Architecture Overview

```mermaid
flowchart TD
    subgraph Clients["Any AI Agent or App"]
        C1["Coding Agents (Claude Code, Codex, OpenCode, Cursor)"]
        C2["Custom Apps & Frameworks (Agentry, LangGraph, AI SDK)"]
        C3["Humans (CLI & Browser Inspector)"]
    end

    subgraph Interfaces["Interface Layer (Single Go Binary)"]
        MCP["MCP Server (stdio + Streamable HTTP)"]
        HTTP["REST / JSON API + SSE Events"]
        CLI["CLI (mem add / search / graph / inspect)"]
        UI["Embedded Inspector UI (//go:embed)"]
    end

    subgraph Core["Core Memory Engine (Pure Go)"]
        SVC["Memory & KB Service (Scoping, Admission Control, Provenance)"]
        RET["Hybrid Retrieval Engine (BM25 + Vector + Graph PPR -> RRF -> Decay)"]
        GRAPH["In-Memory Graph & PPR Engine (Synced from SQLite)"]
        KB["KB Watcher & Chunker (fsnotify -> Markdown / Code / Text)"]
        WORK["Async Worker Pool (Goroutines + Channels)"]
    end

    subgraph Plugins["Optional Pluggable Providers"]
        EMB["Embedder Interface (Ollama / OpenAI / Local)"]
        LLM["LLM Interface (Extraction / Contradiction / Reflection)"]
    end

    subgraph Storage["Storage Layer (Single SQLite Default + Pluggable Vector Backends)"]
        DB_MEM["Memory Tables (memories, memory_links, memory_events)"]
        DB_KG["Bi-Temporal Graph Tables (entities, edges)"]
        DB_FTS["FTS5 Virtual Tables (memories_fts, kb_chunks_fts)"]
        DB_VEC["VectorStore Interface (embedded SQLite+HNSW | Qdrant | pgvector)"]
        DB_KB["Knowledge Base Tables (kb_sources, kb_documents, kb_chunks)"]
    end

    C1 --> MCP
    C2 --> HTTP
    C3 --> CLI
    C3 --> UI

    MCP --> SVC
    HTTP --> SVC
    CLI --> SVC
    UI --> HTTP

    SVC --> RET
    SVC --> DB_MEM
    SVC --> DB_KG
    SVC --> WORK

    RET --> DB_FTS
    RET --> DB_VEC
    RET --> GRAPH
    GRAPH --> DB_KG

    KB --> DB_KB
    KB --> WORK

    WORK --> EMB
    WORK --> LLM
    WORK --> DB_VEC
    WORK --> DB_MEM
    WORK --> DB_KG
```

---

## 4. Hybrid Retrieval Pipeline (Explainable Scoring)

Every search returns **not just results, but a score breakdown** (`lexical_rank`, `vector_rank`, `graph_ppr`, `rrf_score`, `decay_factor`, `final_score`) so you can debug *why* a memory was retrieved in the Inspector UI.

```mermaid
flowchart LR
    Q["Query + Scope Filters (namespace, project, agent, time_at)"] --> L["1. Lexical Search (SQLite FTS5 BM25)"]
    Q --> V["2. Semantic Search (Vector Cosine kNN, if embedder enabled)"]
    Q --> G["3. Graph Search (Entity match -> Personalized PageRank in Go)"]

    L --> RRF["Reciprocal Rank Fusion (1 / (k + rank))"]
    V --> RRF
    G --> RRF

    RRF --> SCORE["Re-Rank: RRF * Decay(last_accessed, stability) * Importance * Confidence"]
    SCORE --> REINFORCE["Async: Bump access_count & reinforce stability (Ebbinghaus)"]
    SCORE --> OUT["Top-K Results + Score Explanation + Graph Context"]
```

- **Time-travel queries (`as_of`):** Because graph edges are bi-temporal, you can query *"what was true on 2026-10-01?"* (`valid_from <= T AND (valid_to IS NULL OR valid_to > T)`).
- **Strict Memory vs. KB boundary:** Searches target `memory`, `kb`, or `both` explicitly — facts learned about the user never silently collide with indexed repo docs.

---

## 5. Write & Async Enrichment Flow

Writes are **fast and non-blocking** by default. Even when Tier 1 (Embedder) or Tier 2 (LLM) is enabled, the HTTP/MCP call returns immediately after committing to SQLite, while background Go workers enrich the record.

```mermaid
sequenceDiagram
    participant Agent as Agent / Client
    participant API as MCP / HTTP / CLI
    participant Core as Memory Service
    participant DB as SQLite (WAL)
    participant Worker as Async Worker Pool
    participant AI as Embedder / LLM (Optional)

    Agent->>API: remember(content, type, scope, entities?, links?)
    API->>Core: Validate + Admission Check (exact/near-dedup)
    Core->>DB: INSERT memory + FTS5 + explicit entities/edges + audit event
    DB-->>Core: memory_id
    Core-->>Agent: 200 OK (memory_id, immediately searchable via BM25 + Graph)

    Core-)Worker: Enqueue(memory_id, kind=embed|extract)
    opt Tier 1: Embedder configured
        Worker->>AI: Embed(content)
        AI-->>Worker: float32[] vector
        Worker->>DB: Upsert vector index
    end
    opt Tier 2: LLM configured & raw episode
        Worker->>AI: Extract facts, entities, temporal edges, contradictions
        AI-->>Worker: Structured ops (ADD / SUPERSEDE / LINK)
        Worker->>DB: Expire contradicted edges (set valid_to=now) + insert new edges
    end
```

---

## 6. Core Data Model (Single SQLite File)

```mermaid
erDiagram
    WORKING_BLOCKS {
        text id PK
        text namespace
        text scope_user
        text scope_project
        text scope_agent
        text label "persona | user_profile | project_rules | custom"
        text content
        int max_chars
        int version
        timestamp updated_at
    }

    MEMORIES {
        text id PK
        text namespace
        text scope_user
        text scope_project
        text scope_agent
        text mem_type "episodic | semantic | procedural"
        text content
        text content_hash "SHA-256 for exact dedup"
        text summary
        text source_type "explicit | transcript | reflection"
        text source_ref
        real importance "0.0..1.0"
        real confidence "0.0..1.0"
        real stability "Ebbinghaus half-life days"
        int access_count
        timestamp last_accessed_at
        timestamp valid_from
        timestamp valid_to "NULL if current"
        timestamp created_at
        timestamp expired_at "NULL if active"
    }

    MEMORY_LINKS {
        text id PK
        text from_memory_id FK
        text to_memory_id FK
        text relation "relates_to | supports | contradicts | supersedes"
        real weight
        timestamp created_at
    }

    ENTITIES {
        text id PK
        text namespace
        text name
        text entity_type "person | project | tool | concept | file"
        text summary
        timestamp created_at
        timestamp updated_at
    }

    EDGES {
        text id PK
        text namespace
        text source_entity_id FK
        text target_entity_id FK
        text relation
        text fact_text
        text source_memory_id FK
        real weight
        timestamp valid_from "Event time start"
        timestamp valid_to "Event time end (NULL = current)"
        timestamp created_at "Ingestion time"
        timestamp expired_at "Superseded time (NULL = active)"
    }

    MEMORY_EVENTS {
        int seq PK
        text memory_id
        text action "ADD | UPDATE | SUPERSEDE | EXPIRE | REINFORCE | REFLECT"
        text actor
        text detail_json
        timestamp created_at
    }

    KB_DOCUMENTS {
        text id PK
        text namespace
        text source_path
        text content_hash
        text mime_type
        timestamp updated_at
    }

    KB_CHUNKS {
        int chunk_id PK
        text doc_id FK
        int chunk_index
        text heading
        text text
        int token_count
    }

    MEMORIES ||--o{ MEMORY_LINKS : "links"
    MEMORIES ||--o{ EDGES : "evidences"
    ENTITIES ||--o{ EDGES : "connects"
    MEMORIES ||--o{ MEMORY_EVENTS : "audited_by"
    KB_DOCUMENTS ||--o{ KB_CHUNKS : "split_into"
```

---

## 7. Approaches Considered & Pluggable Vector Store

### Approach A: Single-Binary Pure-Go SQLite Core + Pluggable Vector Backends *(Recommended)*
- **Stack:** `modernc.org/sqlite` (CGO-free, FTS5 built in) + `VectorStore` interface (`embedded` default: SQLite BLOBs + pure-Go flat cosine under ~10k vectors / `coder/hnsw` above 10k; opt-in external adapters for **Qdrant** and **Postgres `pgvector`**) + in-memory Go graph for Personalized PageRank + official `modelcontextprotocol/go-sdk` + `//go:embed` Inspector UI.
- **Pros:** Zero external infrastructure out of the box (`memcore serve` just works); cross-compiles cleanly to Linux/macOS/Windows; portable single `.db` file for local/team use; scales out cleanly to Qdrant or `pgvector` via config (`--vector=qdrant` / `--vector=pgvector`) when needed; teaches idiomatic Go interfaces cleanly without CGO pain.
- **Trade-offs:** Default embedded mode holds the active HNSW index in RAM (~300 MB per 100k × 768-dim `float32`, or ~75 MB with `int8` quantization); large multi-node deployments simply switch `--vector` to Qdrant or `pgvector`.

```go
type VectorStore interface {
    Upsert(ctx context.Context, id string, vec []float32, meta Metadata) error
    Delete(ctx context.Context, id string) error
    Search(ctx context.Context, vec []float32, filter Filter, k int) ([]ScoredID, error)
    Close() error
}
```

### Approach B: Multi-Database Server (Postgres + pgvector + Neo4j)
- **Pros:** Scales horizontally for large multi-tenant SaaS workloads out of the box.
- **Trade-offs:** Re-creates the exact Docker Compose / ops burden of Mem0 + Graphiti; much worse developer experience for local coding agents and personal/self-hosted use.

### Approach C: Append-Only Custom Binary Format (Memvid-style)
- **Pros:** Tiny immutable timeline file, Git-friendly snapshots.
- **Trade-offs:** Re-inventing ACID transactions, secondary indexes, FTS5, and ad-hoc SQL inspection from scratch — slow to build and hard to debug.

**Recommendation:** **Approach A** (with a clean `Store` interface in Go so a Postgres backend could always be added later without touching retrieval, graph, or MCP layers).

---

## 8. Proposed Go Package Layout (Learning-Friendly)

```text
agent-memory/
├── cmd/memcore/             # Entrypoint: CLI subcommands (serve, mcp, add, search, graph, kb)
├── internal/
│   ├── domain/              # Pure Go structs & interfaces (Memory, Entity, Edge, SearchResult, Store, Embedder, LLM)
│   ├── store/sqlite/        # SQLite schema, migrations, FTS5, bi-temporal queries, audit log
│   ├── vector/              # VectorStore interface + embedded (SQLite BLOB + flat/coder-hnsw), qdrant, pgvector
│   ├── graph/               # In-memory adjacency graph + Personalized PageRank (PPR)
│   ├── retrieval/           # Hybrid query planner: BM25 + Vector + Graph -> RRF -> Decay -> Explanation
│   ├── pipeline/            # Async worker pool: embedder, LLM extractor, contradiction resolver, reflector
│   ├── kb/                  # File watcher (fsnotify) + Markdown/code chunker for Knowledge Base
│   ├── mcp/                 # MCP server (stdio + Streamable HTTP) using modelcontextprotocol/go-sdk
│   ├── api/                 # REST HTTP API (net/http) + SSE live events + optional Mem0-compat routes
│   └── ui/                  # Embedded Inspector UI (//go:embed) — memory list, graph view, retrieval debugger
└── docs/
    └── architecture.md      # This document
```

---

## 9. Finalized Design Decisions

- **Deployment & tenancy:** Local-first single-user daemon & CLI, with optional API-key auth and multi-tenant `namespace` / `user` / `project` / `agent` scoping baked into the schema from day 1.
- **Working Memory blocks (Letta-style):** Pinned, always-loadable editable blocks (`user_profile`, `project_rules`, `persona`, etc.) stored in `working_blocks` with optimistic versioning, alongside searchable episodic/semantic/procedural memories.
- **Admission & deduplication:** Deterministic guards in Tier 0/1 (SHA-256 exact dedup, optional `> 0.92` cosine near-duplicate warning/merge when an embedder is configured, and explicit `supersedes_id` support); automatic semantic contradiction resolution upgrades cleanly in Tier 2 (LLM).
- **Compact MCP surface (7 tools):** `remember`, `recall`, `forget`, `block_get` / `block_set`, `graph_link`, `graph_query`, and `ingest_episode` — minimal prompt-token overhead while exposing memory, working blocks, and bi-temporal graph.
- **HTTP API:** Native REST API (`/v1/memories`, `/v1/blocks`, `/v1/graph`, `/v1/recall`) + SSE live event stream + thin optional Mem0-compatible adapter routes (`/v1/mem0/...`) so existing Mem0 clients can point at `memcore` with a base-URL swap.
- **Embedding model safety:** Track `(provider, model, dim)` per vector collection, fail loudly on mismatched dimensions instead of returning garbage, and provide `memcore reindex` to migrate cleanly.
- **First-class Embedded Inspector UI:** Pure Go `html/template` + lightweight vanilla JS/CSS + tiny SVG/Canvas interactive graph viewer embedded via `//go:embed` (zero Node/npm build step, 100% pure Go repo). Screens:
  1. **Memories & Working Blocks** (browse, filter by scope/type, edit, inspect provenance & decay)
  2. **Graph Explorer** (interactive entity/edge canvas with bi-temporal `as_of` time slider)
  3. **Retrieval Score Debugger** (enter a query and inspect BM25 vs. Vector vs. Graph PPR vs. RRF vs. Decay per result)
  4. **Audit Timeline** (immutable `memory_events` feed)

---

## 10. Phased Roadmap

1. **Phase 1 — Core Store, Working Blocks, Lexical + Bi-Temporal Graph + PPR, CLI, MCP & Basic Inspector UI (Zero-LLM):**
   SQLite schema & migrations, CRUD + scoping + provenance + SHA-256 dedup, Working Blocks, FTS5 BM25, bi-temporal entities/edges, pure-Go Personalized PageRank, RRF + Ebbinghaus decay, CLI, compact MCP server (`stdio` + Streamable HTTP), and initial embedded Inspector UI (Memories, Blocks, Graph, Retrieval Debugger).
2. **Phase 2 — Semantic Vectors (`embedded` + `qdrant`) + Full HTTP API (incl. Mem0 Shim) + UI Polish:**
   Pluggable `Embedder` (Ollama / OpenAI-compatible), `VectorStore` interface with `embedded` default (SQLite BLOBs + flat/`coder/hnsw`) + `qdrant` adapter first (`pgvector` next), `(provider, model, dim)` tracking + `memcore reindex`, 3-way hybrid retrieval with score explanations, REST API + SSE + Mem0-compat routes, and full Inspector UI polish.
3. **Phase 3 — Optional Async LLM Pipeline (Mem0 / Graphiti / Hindsight parity):**
   `ingest_episode` async worker for automatic fact/entity extraction, bi-temporal contradiction superseding, and periodic reflection/consolidation.
4. **Phase 4 — Knowledge Base + Benchmarks:**
   Watched local folders (`fsnotify` + chunking) strictly separated from Memory, plus a Go benchmark harness running **LoCoMo** / **LongMemEval** subsets to measure recall, latency, and token savings objectively.
