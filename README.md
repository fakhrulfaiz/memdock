# memdock

**A single-binary, zero-CGO Go memory & knowledge engine for AI agents.**

`memdock` gives any AI agent or coding tool (**Claude Code, Codex, OpenCode, Cursor, Antigravity, Agentry, Agent Dock, LangGraph, Vercel AI SDK, or custom apps**) durable, inspectable long-term memory in **one portable SQLite file** — with zero external databases required and zero LLM keys required to start.

```mermaid
flowchart LR
    A["Any Agent (MCP / Hooks / HTTP / SDK / CLI)"] --> B["memdock (Single Go Binary)"]
    B --> C["Working Blocks (Letta-style)"]
    B --> D["Memories + FTS5 Porter BM25 + Decay"]
    B --> E["Bi-Temporal Graph + Pure-Go PPR"]
    B --> F["Pluggable VectorStore (SQLite+HNSW | Qdrant | pgvector)"]
    B --> G["Knowledge Base (Watched Folders: MD / Code / HTML / PDF)"]
    B --> H["Embedded Inspector UI + Live Playground (//go:embed)"]
```

---

## Why memdock?

Most open-source AI memory engines (**Mem0, Zep/Graphiti, Letta, Cognee, Hindsight**) are Python stacks requiring 2–3 external databases (Neo4j + Qdrant + Postgres) and mandatory LLM calls on every write.

`memdock` brings the strongest ideas from open-source systems and memory research into **one fast, zero-CGO Go binary**:

- **Zero-infra single binary (`CGO_ENABLED=0`):** Pure Go using `modernc.org/sqlite` (WAL + FTS5 with Porter stemming + stopword filtering). No Docker, no Python, no Node, no C compiler.
- **3-tier progressive capability:**
  - **Tier 0 (Offline / Zero-API):** Lexical FTS5 BM25 + Bi-Temporal Knowledge Graph (`as_of` time travel) + HippoRAG-style Personalized PageRank + Ebbinghaus decay + Letta-style Working Blocks.
  - **Tier 1 (+ Embedder):** Plug in Ollama or OpenAI-compatible embeddings for **3-way Hybrid RRF** (`BM25 + Vector + Graph PPR`), backed by `embedded` SQLite+HNSW, external `qdrant`, or Postgres `pgvector` — plus optional cosine near-duplicate guarding (`--dedup-threshold`).
  - **Tier 2 (+ LLM):** Plug in Ollama or OpenAI-compatible chat models (OpenAI, DeepSeek, OpenRouter, etc.) for Mem0/Graphiti-style **async fact/entity extraction**, **bi-temporal contradiction superseding**, and scheduled Hindsight-style **reflection** (`--reflect-every`).
- **Strict Memory vs. Knowledge Base separation:** Agent memories (`memories`, `working_blocks`, `entities`, `edges`) live in separate tables from indexed local docs/code (`kb_documents`, `kb_chunks`, `kb_embeddings`).
- **Glass-box Inspector UI + Live Playground (`//go:embed`):**
  - **Memories & Working Blocks** browser with SHA-256 dedup
  - **Live Playground** with Auto-Recall toggle, inline tool-call pills, and cumulative memory activity trace
  - **Interactive Bi-Temporal Graph** with `as_of` time-travel slider
  - **Knowledge Base** tab (Markdown, code, HTML, PDF)
  - **6-Column Retrieval Score Debugger** (`Lexical`, `Vector`, `Graph PPR`, `RRF`, `Decay`, `Final`)
  - **Benchmark Runner** (built-in suite + LoCoMo / LongMemEval JSON upload)
  - **Immutable Audit Timeline** (`ADD`, `SUPERSEDE`, `EXPIRE`)

---

## Quick Start

### Install with Go (Go 1.24+)

```bash
CGO_ENABLED=0 go install github.com/fakhrulfaiz/memdock/cmd/memdock@latest
```

Or build from source:

```bash
git clone https://github.com/fakhrulfaiz/memdock.git
cd memdock
CGO_ENABLED=0 go build -o bin/memdock ./cmd/memdock
ln -sf "$PWD/bin/memdock" ~/.local/bin/memdock
```

### Start the HTTP API, Inspector UI, Live Playground & Streamable MCP

```bash
memdock serve --addr 127.0.0.1:8765 --kb-root ./docs
# Open http://127.0.0.1:8765 in your browser
# Streamable HTTP MCP endpoint: http://127.0.0.1:8765/mcp
```

---

## Connecting to Agents & Harnesses (MCP + Hooks)

`memdock` includes a built-in `hook` helper for **Claude Code** and **Agent Dock** harnesses:

```bash
memdock hook install claude-code   # Prints .mcp.json + .claude/settings.json hooks
memdock hook install agent-dock    # Prints Agent Dock MCP + instructions.md + harness.yaml snippet
```

### MCP (`stdio` — zero server needed)

```json
{
  "mcpServers": {
    "memdock": {
      "command": "memdock",
      "args": ["mcp"]
    }
  }
}
```

Compact MCP tools exposed (9 tools):
- `remember` — store `semantic`, `episodic`, or `procedural` memories with SHA-256 dedup & `supersedes_id`
- `recall` — hybrid recall (BM25 + Vector + Graph PPR → RRF → Ebbinghaus decay) with optional `as_of` time travel
- `forget` — soft-expire a memory while preserving the audit log
- `block_get` / `block_set` — Letta-style pinned Working Blocks (`user_profile`, `project_rules`) with optimistic versioning
- `graph_link` / `graph_query` — bi-temporal knowledge graph (`valid_from` / `valid_to`)
- `ingest_episode` — store raw transcripts (triggers async Tier-2 LLM extraction when `--llm` is configured)
- `kb_search` — search indexed local Knowledge Base docs/code

### Lifecycle Hooks (Auto-Recall with zero extra LLM round-trip)

```bash
memdock hook session-start          # Injects pinned Working Blocks (<memdock_working_blocks>)
memdock hook recall --limit 5       # Reads JSON stdin {"prompt":"..."} or args -> top memories (~2ms)
memdock hook ingest                 # Posts turn to live Tier-2 server (/v1/episodes) or SQLite offline
```

---

## CLI Reference

```bash
# Store & recall memories
memdock add "Alice maintains Payments which runs on Postgres 17"
memdock recall "Alice"

# Working blocks (always-loaded context)
memdock block set user_profile "Prefers Go and SQLite"
memdock block get user_profile

# Bi-temporal knowledge graph
memdock graph link Alice maintains Payments
memdock graph link Payments uses Postgres
memdock graph query

# Local Knowledge Base (strictly separated from Memory; .md, .txt, code, .html, .pdf)
memdock kb index ./docs
memdock kb search "Personalized PageRank"
memdock kb reindex --embedder ollama --embed-model nomic-embed-text
memdock kb watch ./docs

# Tier 1: Semantic vectors (Ollama or OpenAI-compatible; embedded, Qdrant, or Postgres pgvector)
memdock reindex --embedder ollama --embed-model nomic-embed-text
memdock serve   --embedder ollama --embed-model nomic-embed-text --vector embedded --dedup-threshold 0.92
memdock serve   --embedder openai --embed-key "$OPENAI_API_KEY" --vector qdrant --qdrant-url http://127.0.0.1:6333
memdock serve   --embedder openai --embed-key "$OPENAI_API_KEY" --vector pgvector --pg-dsn "$MEMDOCK_PG_DSN"

# Tier 2: Async LLM extraction + scheduled Hindsight reflection
memdock serve   --llm openai --llm-url https://api.deepseek.com/v1 --llm-model deepseek-chat --llm-key "$DEEPSEEK_API_KEY" --reflect-every 24h
memdock reflect --llm ollama --llm-model llama3.2

# Run built-in or external LoCoMo / LongMemEval JSON benchmarks
memdock bench
memdock bench --dataset locomo10.json --json
memdock bench --dataset longmemeval_oracle.json --max 100
```

---

## Zero-Dependency SDKs (Python & TypeScript)

Both SDKs live in this repo and have **zero external runtime dependencies** (stdlib `urllib` in Python, built-in `fetch` in TypeScript/Node 18+/Bun/Deno):

```python
# sdk/python (pip install -e ./sdk/python)
from memdock import Memdock

m = Memdock("http://127.0.0.1:8765")
m.remember("Alice maintains Payments")
m.graph_link("Alice", "maintains", "Payments")
hits = m.recall("Alice")
```

```ts
// sdk/ts (zero dependencies, built-in fetch)
import { Memdock } from "./sdk/ts/src/index.ts";

const m = new Memdock("http://127.0.0.1:8765");
await m.remember("Alice maintains Payments");
await m.graphLink("Alice", "maintains", "Payments");
const hits = await m.recall("Alice");
```

---

## HTTP API

| Method | Path | Purpose |
| :--- | :--- | :--- |
| `GET` | `/` | Embedded Inspector UI (Memories, Playground, Graph, KB, Score Debugger, Benchmark, Audit) |
| `GET` | `/v1/status` | Active tier (`tier0`, `tier1_vector`, `tier2_llm`), embedder, LLM, and vector backend |
| `POST / GET` | `/v1/memories` | Store (with SHA-256 + optional cosine dedup & `supersedes_id`) or list scoped memories |
| `DELETE` | `/v1/memories/{id}` | Soft-expire a memory and log `EXPIRE` |
| `POST` | `/v1/recall` | Hybrid recall with explainable `ScoreBreakdown` and optional `as_of` |
| `GET / PUT / DELETE` | `/v1/blocks/{label}` | Pinned Working Blocks with optimistic versioning & `max_chars` |
| `POST / GET` | `/v1/graph/link`, `/v1/graph` | Bi-temporal entity/edge writes & `as_of` snapshots |
| `POST` | `/v1/graph/edges/{id}/expire` | Close an edge's `[valid_from, valid_to)` validity window |
| `POST` | `/v1/episodes`, `/v1/reflect` | Tier-2 async episode extraction & Hindsight reflection |
| `POST` | `/v1/playground/chat` | Live memory-enabled tool-calling chat with optional `auto_recall` |
| `POST` | `/v1/bench` | Run built-in suite or uploaded LoCoMo / LongMemEval JSON dataset |
| `GET / POST / DELETE` | `/v1/kb/documents`, `/v1/kb/index`, `/v1/kb/search` | Knowledge Base management (HTTP indexing requires `--kb-root`) |
| `POST` | `/v1/mem0/memories`, `/v1/mem0/memories/search` | Thin Mem0-compatible drop-in shim |
| `GET` | `/v1/events`, `/v1/events/stream` | Immutable audit log & live SSE event stream |
| `*` | `/mcp` | Stateless Streamable HTTP MCP endpoint |

Set `--api-key <token>` (or `MEMDOCK_API_KEY`) to require `Authorization: Bearer <token>` on `/v1/*` and `/mcp`.

---

## Benchmarks (Tier 0 — Zero Embeddings, Zero LLM)

### Built-in Suite (`memdock bench`)
```text
memdock benchmark [builtin]: 6/6 passed | Recall@1=50% | Recall@5=100% | MRR=0.71 | Abstention=100% | p50=779µs p95=1.12ms
```

### Real LoCoMo (`locomo10.json`, 200 questions, raw un-extracted dialogue)
```text
memdock benchmark [locomo]: 114/200 passed | Recall@1=36% | Recall@5=57% | MRR=0.43 | p50=2.51ms p95=3.39ms
```
*(Enable Tier 1 embeddings and/or Tier 2 LLM extraction for semantic paraphrase recall.)*

---

## Comparison with Open-Source Alternatives

| Feature | **memdock** | Mem0 / OpenMemory | Zep / Graphiti | Letta | QMD |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Runtime** | Single Go binary (`CGO_ENABLED=0`) | Python + Qdrant + Neo4j | Python + Neo4j/FalkorDB | Python + Postgres | TS + SQLite |
| **Zero-LLM Core** | Yes (BM25 + Graph PPR + Blocks) | No (LLM on write) | No (LLM on write) | Agent runtime | Yes (docs only) |
| **Bi-Temporal Graph** | Yes (`as_of` time-travel) | Partial (overwrites) | Yes | No | No |
| **Multi-Hop Graph PPR** | Yes (pure Go) | No | Traversal | No | No |
| **Working Blocks** | Yes (versioned) | No | No | Yes | No |
| **Local Knowledge Base** | Yes (strictly separated) | No | No | Archival | Yes |
| **Pluggable Vector Store** | Embedded SQLite+HNSW, Qdrant, pgvector | Qdrant/Chroma/etc. | Neo4j/FalkorDB | pgvector | SQLite |
| **Embedded Inspector UI** | Yes (Playground, Graph, KB, Debugger, Bench) | Separate React app | Cloud / separate | Web UI | CLI |

---

## Architecture & Docs

See [docs/architecture.md](docs/architecture.md) for the full system diagrams, ER schema, retrieval pipeline, and design decisions.
