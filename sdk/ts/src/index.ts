/**
 * Zero-dependency TypeScript/JavaScript client for memdock (uses built-in fetch).
 */

export interface Scope {
  namespace?: string;
  user?: string;
  project?: string;
  agent?: string;
  run?: string;
}

export interface Memory {
  id: string;
  scope: Scope;
  type: "semantic" | "episodic" | "procedural";
  content: string;
  metadata?: Record<string, unknown>;
  categories?: string[];
  immutable?: boolean;
  expires_at?: string;
  importance: number;
  confidence: number;
  stability: number;
  access_count: number;
  valid_from: string;
  valid_to?: string;
  created_at: string;
  expired_at?: string;
}

export interface ScoreBreakdown {
  lexical_rank?: number;
  vector_rank?: number;
  graph_rank?: number;
  graph_ppr?: number;
  rerank_score?: number;
  rrf_score: number;
  decay_factor: number;
  final_score: number;
}

export interface RecallResult {
  memory: Memory;
  score: ScoreBreakdown;
}

export interface WorkingBlock {
  id: string;
  scope: Scope;
  label: string;
  content: string;
  max_chars: number;
  version: number;
  updated_at: string;
}

export interface KBSearchHit {
  chunk_id: number;
  doc_id: string;
  source_path: string;
  heading: string;
  text: string;
  score: number;
}

export class MemdockError extends Error {
  readonly status: number;
  constructor(status: number, message: string) {
    super(`memdock HTTP ${status}: ${message}`);
    this.name = "MemdockError";
    this.status = status;
  }
}

export interface MemdockOptions {
  apiKey?: string;
  namespace?: string;
  fetch?: typeof fetch;
}

export class Memdock {
  private readonly baseUrl: string;
  private readonly apiKey?: string;
  private readonly namespace: string;
  private readonly fetchImpl: typeof fetch;

  constructor(baseUrl = "http://127.0.0.1:8765", opts: MemdockOptions = {}) {
    this.baseUrl = baseUrl.replace(/\/+$/, "");
    this.apiKey = opts.apiKey;
    this.namespace = opts.namespace ?? "default";
    this.fetchImpl = opts.fetch ?? globalThis.fetch;
  }

  private async request<T>(
    method: string,
    path: string,
    opts: { params?: Record<string, string | number | undefined>; body?: unknown } = {},
  ): Promise<T> {
    let url = this.baseUrl + path;
    if (opts.params) {
      const qs = new URLSearchParams();
      for (const [k, v] of Object.entries(opts.params)) {
        if (v !== undefined && v !== "") qs.set(k, String(v));
      }
      const q = qs.toString();
      if (q) url += `?${q}`;
    }

    const headers: Record<string, string> = { "Content-Type": "application/json" };
    if (this.apiKey) headers["Authorization"] = `Bearer ${this.apiKey}`;

    const res = await this.fetchImpl(url, {
      method,
      headers,
      body: opts.body !== undefined ? JSON.stringify(opts.body) : undefined,
    });
    const text = await res.text();
    let data: Record<string, unknown> = {};
    if (text) {
      try {
        data = JSON.parse(text);
      } catch {
        if (!res.ok) throw new MemdockError(res.status, text.trim() || res.statusText);
        throw new MemdockError(res.status, `invalid JSON response: ${text.slice(0, 120)}`);
      }
    }
    if (!res.ok) {
      throw new MemdockError(res.status, String(data?.error ?? res.statusText));
    }
    return data as T;
  }

  private scope(s?: Scope): Scope {
    return {
      namespace: s?.namespace || this.namespace,
      user: s?.user ?? "",
      project: s?.project ?? "",
      agent: s?.agent ?? "",
      run: s?.run ?? "",
    };
  }

  status() {
    return this.request<Record<string, unknown>>("GET", "/v1/status");
  }

  remember(
    content: string,
    opts: {
      type?: Memory["type"];
      importance?: number;
      supersedesId?: string;
      metadata?: Record<string, unknown>;
      categories?: string[];
      immutable?: boolean;
      expiresAt?: string;
      scope?: Scope;
    } = {},
  ) {
    return this.request<{ memory: Memory; deduplicated: boolean }>("POST", "/v1/memories", {
      body: {
        content,
        type: opts.type ?? "semantic",
        importance: opts.importance ?? 0.5,
        supersedes_id: opts.supersedesId ?? "",
        metadata: opts.metadata,
        categories: opts.categories,
        immutable: opts.immutable ?? false,
        expires_at: opts.expiresAt,
        scope: this.scope(opts.scope),
      },
    });
  }

  update(
    id: string,
    patch: {
      content?: string;
      summary?: string;
      metadata?: Record<string, unknown>;
      categories?: string[];
      importance?: number;
      expiresAt?: string;
      clearTtl?: boolean;
      actor?: string;
    },
  ) {
    return this.request<{ memory: Memory }>("PATCH", `/v1/memories/${encodeURIComponent(id)}`, {
      body: {
        content: patch.content,
        summary: patch.summary,
        metadata: patch.metadata,
        categories: patch.categories,
        importance: patch.importance,
        expires_at: patch.expiresAt,
        clear_ttl: patch.clearTtl,
        actor: patch.actor ?? "ts-sdk",
      },
    });
  }

  async history(id: string, limit = 100) {
    const res = await this.request<{ memory_id: string; history: Record<string, unknown>[] }>(
      "GET",
      `/v1/memories/${encodeURIComponent(id)}/history`,
      { params: { limit } },
    );
    return res.history ?? [];
  }

  deleteAll(opts: { scope?: Scope; confirmAll?: boolean; actor?: string } = {}) {
    const sc = this.scope(opts.scope);
    return this.request<{ deleted_count: number; deleted_ids: string[] }>("DELETE", "/v1/memories", {
      params: {
        namespace: sc.namespace,
        user: sc.user,
        project: sc.project,
        agent: sc.agent,
        run: sc.run,
        confirm: opts.confirmAll ? "all" : undefined,
        actor: opts.actor ?? "ts-sdk",
      },
    });
  }

  async addMessages(
    messages: Array<{ role: string; content: string }>,
    opts: {
      userId?: string;
      agentId?: string;
      runId?: string;
      namespace?: string;
      metadata?: Record<string, unknown>;
      categories?: string[];
      infer?: boolean;
      customPrompt?: string;
      immutable?: boolean;
      expirationDate?: string;
    } = {},
  ) {
    const res = await this.request<{ results: Array<{ id: string; memory: string; event: string }> }>(
      "POST",
      "/v1/mem0/memories",
      {
        body: {
          messages,
          user_id: opts.userId ?? "",
          agent_id: opts.agentId ?? "",
          run_id: opts.runId ?? "",
          namespace: opts.namespace || this.namespace,
          metadata: opts.metadata,
          categories: opts.categories,
          infer: opts.infer ?? true,
          custom_prompt: opts.customPrompt ?? "",
          immutable: opts.immutable ?? false,
          expiration_date: opts.expirationDate ?? "",
        },
      },
    );
    return res.results ?? [];
  }

  async listMemories(
    opts: { scope?: Scope; type?: string; category?: string; includeExpired?: boolean; limit?: number } = {},
  ) {
    const sc = this.scope(opts.scope);
    const res = await this.request<{ memories: Memory[] }>("GET", "/v1/memories", {
      params: {
        namespace: sc.namespace,
        user: sc.user,
        project: sc.project,
        agent: sc.agent,
        run: sc.run,
        type: opts.type,
        category: opts.category,
        include_expired: opts.includeExpired ? "true" : undefined,
        limit: opts.limit ?? 50,
      },
    });
    return res.memories ?? [];
  }

  forget(id: string, actor = "ts-sdk") {
    return this.request<{ forgotten: string }>("DELETE", `/v1/memories/${encodeURIComponent(id)}`, {
      params: { actor },
    });
  }

  async recall(
    query: string,
    opts: {
      scope?: Scope;
      type?: string;
      category?: string;
      filters?: Record<string, unknown>;
      minScore?: number;
      asOf?: string;
      limit?: number;
      reinforce?: boolean;
    } = {},
  ) {
    const res = await this.request<{ results: RecallResult[] }>("POST", "/v1/recall", {
      body: {
        query,
        scope: this.scope(opts.scope),
        type: opts.type ?? "",
        category: opts.category ?? "",
        filters: opts.filters,
        min_score: opts.minScore ?? 0,
        as_of: opts.asOf,
        limit: opts.limit ?? 10,
        reinforce: opts.reinforce ?? true,
      },
    });
    return res.results ?? [];
  }

  async listBlocks(scope?: Scope) {
    const sc = this.scope(scope);
    const res = await this.request<{ blocks: WorkingBlock[] }>("GET", "/v1/blocks", {
      params: { namespace: sc.namespace, user: sc.user, project: sc.project, agent: sc.agent, run: sc.run },
    });
    return res.blocks ?? [];
  }

  getBlock(label: string, scopeOrNamespace?: string | Scope) {
    const sc = typeof scopeOrNamespace === "string" ? this.scope({ namespace: scopeOrNamespace }) : this.scope(scopeOrNamespace);
    return this.request<WorkingBlock>("GET", `/v1/blocks/${encodeURIComponent(label)}`, {
      params: { namespace: sc.namespace, user: sc.user, project: sc.project, agent: sc.agent, run: sc.run },
    });
  }

  setBlock(
    label: string,
    content: string,
    opts: { scope?: Scope; maxChars?: number; expectedVersion?: number } = {},
  ) {
    const sc = this.scope(opts.scope);
    return this.request<WorkingBlock>("PUT", `/v1/blocks/${encodeURIComponent(label)}`, {
      params: { namespace: sc.namespace, user: sc.user, project: sc.project, agent: sc.agent, run: sc.run },
      body: {
        scope: sc,
        content,
        max_chars: opts.maxChars ?? 0,
        expected_version: opts.expectedVersion ?? 0,
      },
    });
  }

  graphLink(
    source: string,
    relation: string,
    target: string,
    opts: { namespace?: string; sourceMemoryId?: string; validFrom?: string } = {},
  ) {
    return this.request<Record<string, unknown>>("POST", "/v1/graph/link", {
      body: {
        namespace: opts.namespace || this.namespace,
        source,
        relation,
        target,
        source_memory_id: opts.sourceMemoryId ?? "",
        valid_from: opts.validFrom,
      },
    });
  }

  graphQuery(opts: { namespace?: string; asOf?: string } = {}) {
    return this.request<{ entities: unknown[]; edges: unknown[] }>("GET", "/v1/graph", {
      params: { namespace: opts.namespace || this.namespace, as_of: opts.asOf },
    });
  }

  expireEdge(edgeId: string, validTo?: string) {
    return this.request<{ expired: string }>("POST", `/v1/graph/edges/${encodeURIComponent(edgeId)}/expire`, {
      body: validTo ? { valid_to: validTo } : {},
    });
  }

  ingestEpisode(transcript: string, opts: { scope?: Scope; sourceRef?: string } = {}) {
    return this.request<{ memory: Memory; mode: string }>("POST", "/v1/episodes", {
      body: { transcript, scope: this.scope(opts.scope), source_ref: opts.sourceRef ?? "" },
    });
  }

  async reflect(opts: { scope?: Scope; limit?: number } = {}) {
    const res = await this.request<{ insights: Memory[] }>("POST", "/v1/reflect", {
      body: { scope: this.scope(opts.scope), limit: opts.limit ?? 30 },
    });
    return res.insights ?? [];
  }

  async kbSearch(query: string, opts: { namespace?: string; limit?: number } = {}) {
    const res = await this.request<{ hits: KBSearchHit[] }>("POST", "/v1/kb/search", {
      body: { namespace: opts.namespace || this.namespace, query, limit: opts.limit ?? 10 },
    });
    return res.hits ?? [];
  }
}
