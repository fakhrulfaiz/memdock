# memdock Backlog

Planned improvements and ecosystem integrations for v0.2+ (ordered roughly by impact).

## 1. Framework Adapters & Optional Plugins (Python, TypeScript & Agent Dock)
Make `memdock` an easy **opt-in** memory option in every major framework — without bloating the zero-dependency core SDKs:

- **Agent Dock optional memory provider:** Add `memdock` as a selectable memory option in Agent Dock's Harness tab (auto-wiring MCP + `instructions.md` + optional hooks, alongside Agent Dock's default `memory.md`).
- **LangGraph / Deep Agents (Python):** `MemdockStore` implementing LangGraph's `BaseStore` interface + drop-in toolset (`memdock.integrations.langgraph`).
- **CrewAI (Python):** Custom `ExternalMemory` / storage adapter backed by `memdock` (`memdock.integrations.crewai`).
- **Google ADK (Python & Go):** `MemoryService` adapter implementing ADK's `add_session_to_memory` / `search_memory` (`memdock.integrations.adk`).
- **OpenAI Agents SDK (Python & TS):** `Session` / memory tool adapter (`memdock.integrations.openai_agents`).
- **Vercel AI SDK & Mastra (TypeScript):** Ready-to-use `memdockTools()` helper + `MemdockMemory` provider in `sdk/ts`.

## 2. Benchmarks & Retrieval Quality
- **Tier-1 & Tier-2 `memdock bench`:** Allow passing `--embedder` and `--llm` into `memdock bench --dataset locomo10.json` / `longmemeval_*.json` to measure exact Tier 0 vs. Tier 1 vs. Tier 2 accuracy jumps and publish scores in `README.md`.
- **Entity resolution / alias merging:** Merge `"Alice"`, `"Alice Chen"`, and `"@alice"` into one entity node (with undo) so multi-hop PPR links don't fragment across name variations.
- **Cross-encoder / LLM reranker wiring:** Expose `--rerank-url` / `--rerank-model` flags on `memdock serve` for both Memory `Recall` and KB `Search`.

## 3. Inspector UI & Playground Polish
- **Interactive Graph Explorer:** Pan, zoom, drag nodes, and click any node to inspect its 1–2 hop neighborhood and backing memories (replacing the static circle layout).
- **Playground `graph_expire` tool & token counter:** Let the Playground agent expire superseded graph edges directly and display per-turn latency/tool stats.
- **Scoped Audit & API-Key Login:** Filter the Audit tab by active namespace and add a Bearer token input modal when `memdock serve --api-key` is enabled.

## 4. Scale-Out Backends (Later — Only When Needed)
- **Full Postgres `domain.Store`:** Store memories, blocks, bi-temporal graph, and KB in Postgres alongside `pgvector` for multi-replica server deployments.
- **More `vector.Store` adapters:** Optional `milvus`, `weaviate`, or `chroma` adapters under `internal/vector/`.
- **Optional external Graph backend (Neo4j / FalkorDB):** Only for deployments exceeding ~500k active graph edges where SQLite + in-memory Go PPR is no longer enough.
