# memdock

**A single-binary, CGO-free Go memory & knowledge engine for AI agents.**

`memdock` gives any AI agent or coding tool (**Claude Code, Codex, OpenCode, Cursor, Antigravity, Agentry, LangGraph, Vercel AI SDK, or custom apps**) durable, inspectable long-term memory in **one portable SQLite file** — with zero external databases required and zero LLM keys required to start.

```mermaid
flowchart LR
    A["Any Agent (MCP / HTTP / CLI)"] --> B["memdock (Single Go Binary)"]
    B --> C["Working Blocks (Letta-style)"]
    B --> D["Memories + FTS5 BM25 + Decay"]
    B --> E["Bi-Temporal Graph + Pure-Go PPR"]
    B --> F["Pluggable VectorStore (SQLite+HNSW | Qdrant)"]
    B --> G["Knowledge Base (Watched Local Folders)"]
    B --> H["Embedded Inspector UI (//go:embed)"]
```

---

## Why memdock?

Most open-source AI memory engines (**Mem0, Zep/Graphiti, Letta, Cognee, Hindsight**) are Python stacks requiring 2–3 external databases (Neo4j + Qdrant + Postgres) and mandatory LLM calls on every write.

`memdock` brings the strongest ideas from open-source systems and memory research into **one fast Go binary**:

- **Zero-infra single binary:** Pure Go (`CGO_ENABLED=0`) using `modernc.org/sqlite` (WAL + FTS5). No Docker, no Python, no Node.
- **3-tier progressive capability:**
  - **Tier 0 (Offline / Zero-API):** Lexical FTS5 BM25 + Bi-Temporal Knowledge Graph + HippoRAG-style Personalized PageRank + Ebbinghaus decay + Working Blocks.
  - **Tier 1 (+ Embedder):** Plug in Ollama or OpenAI-compatible embeddings for **3-way Hybrid RRF** (`BM25 + Vector + Graph PPR`), backed by `embedded` SQLite+HNSW or external `qdrant`.
  - **Tier 2 (+ LLM):** Plug in Ollama or OpenAI-compatible chat models for Mem0/Graphiti-style **async fact/entity extraction**, **bi-temporal contradiction superseding**, and Hindsight-style **reflection**.
- **Strict Memory vs. Knowledge Base separation:** Agent memories (`memories`, `working_blocks`, `entities`, `edges`) live in separate tables from indexed local docs/code (`kb_documents`, `kb_chunks`).
- **Explainable retrieval + Embedded Inspector UI:** Every `recall` returns a full `ScoreBreakdown` (`lexical_rank`, `vector_rank`, `graph_ppr`, `rrf_score`, `decay_factor`, `final_score`) inspectable in the built-in browser UI (`//go:embed`).

---

## Quick Start

### Build from source (Go 1.24+)

```bash
git clone https://github.com/fakhrulfaiz/memdock.git
cd memdock
CGO_ENABLED=0 go build -o bin/memdock ./cmd/memdock
```

### Start the HTTP API, Inspector UI & Streamable MCP

```bash
./bin/memdock serve --addr 127.0.0.1:8765
# Open http://127.0.0.1:8765 in your browser
# Streamable HTTP MCP endpoint: http://127.0.0.1:8765/mcp
```

### Connect to any MCP Coding Agent (stdio — zero server needed)

Add to Claude Code, Codex, OpenCode, Cursor, or Agentry MCP config:

```json
{
  "mcpServers": {
    "memdock": {
      "command": "/path/to/bin/memdock",
      "args": ["mcp"]
    }
  }
}
```

Compact MCP tools exposed:
- `remember` — store `semantic`, `episodic`, or `procedural` memories with SHA-256 dedup & `supersedes_id`
- `recall` — hybrid recall (BM25 + Vector + Graph PPR → RRF → Ebbinghaus decay) with optional `as_of` time travel
- `forget` — soft-expire a memory while preserving the audit log
- `block_get` / `block_set` — Letta-style pinned Working Blocks (`user_profile`, `project_rules`) with optimistic versioning
- `graph_link` / `graph_query` — bi-temporal knowledge graph (`valid_from` / `valid_to`)
- `ingest_episode` — store raw transcripts (triggers async Tier-2 LLM extraction when `--llm` is configured)
- `kb_search` — search indexed local Knowledge Base docs/code

---

## CLI Examples

```bash
# Store & recall memories
./bin/memdock add "Alice maintains Payments which runs on Postgres 17"
./bin/memdock recall "Alice"

# Working blocks (always-loaded context)
./bin/memdock block set user_profile "Prefers Go and SQLite"
./bin/memdock block get user_profile

# Bi-temporal knowledge graph
./bin/memdock graph link Alice maintains Payments
./bin/memdock graph link Payments uses Postgres
./bin/memdock graph query

# Local Knowledge Base (strictly separated from Memory; supports .md, .txt, code, .html, .pdf)
./bin/memdock kb index ./docs
./bin/memdock kb search "Personalized PageRank"
./bin/memdock kb reindex --embedder ollama --embed-model nomic-embed-text
./bin/memdock kb watch ./docs

# Tier 1: Enable semantic vectors (Ollama or OpenAI-compatible; embedded, Qdrant, or Postgres pgvector)
./bin/memdock reindex --embedder ollama --embed-model nomic-embed-text
./bin/memdock serve   --embedder ollama --embed-model nomic-embed-text --vector embedded --dedup-threshold 0.92
./bin/memdock serve   --embedder openai --embed-key "$OPENAI_API_KEY" --vector pgvector --pg-dsn "$MEMDOCK_PG_DSN"

# Tier 2: Enable async LLM extraction + scheduled Hindsight reflection
./bin/memdock serve   --llm ollama --llm-model llama3.2 --reflect-every 24h --embedder ollama --embed-model nomic-embed-text
./bin/memdock reflect --llm ollama --llm-model llama3.2

# Run built-in or external LoCoMo / LongMemEval JSON benchmarks
./bin/memdock bench
./bin/memdock bench --dataset locomo10.json --json
./bin/memdock bench --dataset longmemeval_s.json --max 100
```

---

## HTTP API

| Method | Path | Purpose |
| :--- | :--- | :--- |
| `GET` | `/` | Embedded Inspector UI (Memories & Blocks, Graph, Knowledge Base, Score Debugger, Audit) |
| `GET` | `/v1/status` | Active tier (`tier0`, `tier1_vector`, `tier2_llm`), embedder, LLM, and vector backend |
| `POST / GET` | `/v1/memories` | Store (with SHA-256 dedup & `supersedes_id`) or list scoped memories |
| `DELETE` | `/v1/memories/{id}` | Soft-expire a memory and log `EXPIRE` |
| `POST` | `/v1/recall` | Hybrid recall with explainable `ScoreBreakdown` and optional `as_of` |
| `GET / PUT / DELETE` | `/v1/blocks/{label}` | Pinned Working Blocks with optimistic versioning & `max_chars` |
| `POST / GET` | `/v1/graph/link`, `/v1/graph` | Bi-temporal entity/edge writes & `as_of` snapshots |
| `POST` | `/v1/graph/edges/{id}/expire` | Close an edge's `[valid_from, valid_to)` validity window |
| `POST` | `/v1/episodes`, `/v1/reflect` | Tier-2 async episode extraction & Hindsight reflection |
| `GET / POST / DELETE` | `/v1/kb/documents`, `/v1/kb/index`, `/v1/kb/search` | Knowledge Base management (HTTP indexing requires `--kb-root`) |
| `POST` | `/v1/mem0/memories`, `/v1/mem0/memories/search` | Thin Mem0-compatible drop-in shim |
| `GET` | `/v1/events`, `/v1/events/stream` | Immutable audit log & live SSE event stream |
| `*` | `/mcp` | Stateless Streamable HTTP MCP endpoint |

Set `--api-key <token>` (or `MEMDOCK_API_KEY`) to require `Authorization: Bearer <token>` on `/v1/*` and `/mcp`.

---

## Built-In Benchmark

```text
$ ./bin/memdock bench
memdock benchmark: 6/6 passed | Recall@5=100% | MRR=0.71 | Abstention=100% | p50=659µs p95=707µs
  [PASS] single_hop             rank=1 (659µs)
  [PASS] multi_hop_ppr          rank=3 (545µs)
  [PASS] contradiction_current  rank=2 (874µs)
  [PASS] temporal_as_of         rank=1 (706µs)
  [PASS] namespace_isolation    rank=0 (245µs)
  [PASS] abstention             rank=0 (297µs)
```

---

## Comparison with Open-Source Alternatives

| Feature | **memdock** | Mem0 / OpenMemory | Zep / Graphiti | Letta | QMD |
| :--- | :--- | :--- | :--- | :--- | :--- |
| **Runtime** | Single Go binary (CGO-free) | Python + Qdrant + Neo4j | Python + Neo4j/FalkorDB | Python + Postgres | TS + SQLite |
| **Zero-LLM Core** | Yes (BM25 + Graph PPR + Blocks) | No (LLM on write) | No (LLM on write) | Agent runtime | Yes (docs only) |
| **Bi-Temporal Graph** | Yes (`as_of` time-travel) | Partial (overwrites) | Yes | No | No |
| **Multi-Hop Graph PPR** | Yes (pure Go) | No | Traversal | No | No |
| **Working Blocks** | Yes (versioned) | No | No | Yes | No |
| **Local Knowledge Base** | Yes (strictly separated) | No | No | Archival | Yes |
| **Pluggable Vector Store** | Embedded SQLite+HNSW + Qdrant + pgvector | Qdrant/Chroma/etc. | Neo4j/FalkorDB | pgvector | SQLite |
| **Embedded Inspector UI** | Yes (Memories, Graph, KB, Score Debugger) | Separate React app | Cloud / separate | Web UI | CLI |

---

## Zero-Dependency SDKs (Python & TypeScript)

Both SDKs live in this repo and have **zero external runtime dependencies** (stdlib `urllib` in Python, built-in `fetch` in TypeScript/Node/Bun/Deno):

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

## Architecture & Docs

See [docs/architecture.md](docs/architecture.md) for the full system diagrams, ER schema, retrieval pipeline, and design decisions.
