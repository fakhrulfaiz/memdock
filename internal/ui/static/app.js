(() => {
  const $ = (id) => document.getElementById(id);
  const ns = () => ($("ns-input").value || "default").trim();
  let activeTab = "memories";
  let toastTimer = null;

  function showToast(msg, isError = false) {
    const el = $("toast");
    el.textContent = msg;
    el.className = "toast show" + (isError ? " error" : "");
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove("show"), 3200);
  }

  // Theme switcher (Auto -> Light -> Dark)
  const themes = ["auto", "light", "dark"];
  function applyTheme(mode) {
    if (mode === "auto") {
      document.documentElement.removeAttribute("data-theme");
      localStorage.removeItem("memdock_theme");
    } else {
      document.documentElement.setAttribute("data-theme", mode);
      localStorage.setItem("memdock_theme", mode);
    }
    $("theme-btn").textContent = "Theme: " + mode[0].toUpperCase() + mode.slice(1);
  }
  let currentTheme = localStorage.getItem("memdock_theme") || "auto";
  applyTheme(currentTheme);
  $("theme-btn").addEventListener("click", () => {
    currentTheme = themes[(themes.indexOf(currentTheme) + 1) % themes.length];
    applyTheme(currentTheme);
    if (activeTab === "graph") loadGraph().catch(() => {});
  });

  async function api(path, opts = {}) {
    const res = await fetch(path, {
      headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
      ...opts,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  function esc(s) {
    return String(s ?? "").replace(/[&<>"']/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;", "'": "&#39;" }[c]));
  }

  // Tab switching
  document.querySelectorAll(".tab").forEach((btn) => {
    btn.addEventListener("click", () => {
      document.querySelectorAll(".tab").forEach((b) => b.classList.remove("active"));
      document.querySelectorAll(".panel").forEach((p) => p.classList.remove("active"));
      btn.classList.add("active");
      activeTab = btn.dataset.tab;
      $("tab-" + activeTab).classList.add("active");
      refreshActive();
    });
  });

  async function loadStatus() {
    try {
      const s = await api("/v1/status");
      if (s.tier === "tier2_llm" && s.llm) {
        $("status-tier").textContent = `Tier 2 · LLM`;
        $("status-sub").textContent = `${s.llm.provider}/${s.llm.model}` + (s.vector_backend && s.vector_backend !== "none" ? ` · ${s.vector_backend}` : "");
        if (!$("pg-key").value) {
          $("pg-provider").value = "server";
        }
      } else if (s.tier === "tier1_vector" && s.embedder) {
        $("status-tier").textContent = `Tier 1 · ${s.vector_backend}`;
        $("status-sub").textContent = `${s.embedder.provider}/${s.embedder.model}`;
      } else {
        $("status-tier").textContent = "Tier 0 · Offline";
        $("status-sub").textContent = "BM25 + Bi-Temporal Graph";
      }
    } catch (_) {}
  }

  async function loadMemories() {
    const data = await api(`/v1/memories?namespace=${encodeURIComponent(ns())}&limit=100`);
    const list = data.memories || [];
    $("mem-count").textContent = list.length;
    $("mem-list").innerHTML = list.length
      ? list.map((m) => `
        <div class="item">
          <div class="item-head">
            <div class="item-meta">
              <span class="pill">${esc(m.type)}</span>
              <span>${esc(m.id)}</span>
              ${m.scope && m.scope.project ? `<span class="pill">${esc(m.scope.project)}</span>` : ""}
              ${m.scope && m.scope.run ? `<span class="pill">run:${esc(m.scope.run)}</span>` : ""}
              ${m.immutable ? `<span class="pill">immutable</span>` : ""}
              ${(m.categories || []).map((c) => `<span class="pill">#${esc(c)}</span>`).join("")}
              <span>imp=${m.importance.toFixed(2)}</span>
              <span>stab=${m.stability.toFixed(1)}d</span>
              <span>hits=${m.access_count}</span>
            </div>
            <div style="display:flex;gap:6px">
              <button class="btn secondary small" data-history="${esc(m.id)}">History</button>
              ${m.immutable ? "" : `<button class="btn secondary small" data-edit-mem="${esc(m.id)}">Edit</button>`}
              ${m.immutable ? "" : `<button class="btn danger small" data-forget="${esc(m.id)}">Forget</button>`}
            </div>
          </div>
          <div class="item-body">${esc(m.content)}</div>
          ${m.metadata && Object.keys(m.metadata).length ? `<div class="item-meta" style="margin-top:6px"><span>meta: ${esc(JSON.stringify(m.metadata))}</span></div>` : ""}
          <div class="item-meta" id="hist-${esc(m.id)}" style="display:none;margin-top:6px;flex-direction:column;gap:4px"></div>
        </div>`).join("")
      : `<div class="muted">No memories in namespace "${esc(ns())}".</div>`;

    document.querySelectorAll("[data-edit-mem]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const m = list.find((x) => x.id === btn.dataset.editMem);
        if (!m) return;
        const next = window.prompt("Update memory content:", m.content);
        if (next === null || next.trim() === "" || next.trim() === m.content) return;
        try {
          await api(`/v1/memories/${encodeURIComponent(m.id)}`, {
            method: "PATCH",
            body: JSON.stringify({ content: next.trim(), actor: "ui" }),
          });
          showToast("Memory updated");
          refreshActive();
        } catch (err) {
          showToast(err.message, true);
        }
      });
    });

    document.querySelectorAll("[data-history]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        const id = btn.dataset.history;
        const box = $(`hist-${id}`);
        if (!box) return;
        if (box.style.display !== "none") {
          box.style.display = "none";
          return;
        }
        try {
          const data = await api(`/v1/memories/${encodeURIComponent(id)}/history`);
          const evs = data.history || [];
          box.innerHTML = evs.length
            ? evs.map((ev) => `<div><span class="pill">${esc(ev.action)}</span> <span>${esc(ev.created_at)}</span> <span>${esc(ev.detail_json)}</span></div>`).join("")
            : `<span class="muted">No history events.</span>`;
          box.style.display = "flex";
        } catch (err) {
          showToast(err.message, true);
        }
      });
    });

    document.querySelectorAll("[data-forget]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          await api(`/v1/memories/${encodeURIComponent(btn.dataset.forget)}`, { method: "DELETE" });
          showToast("Memory forgotten");
          refreshActive();
        } catch (err) {
          showToast(err.message, true);
        }
      });
    });
  }

  async function loadBlocks() {
    const data = await api(`/v1/blocks?namespace=${encodeURIComponent(ns())}`);
    const list = data.blocks || [];
    $("block-count").textContent = list.length;
    $("block-list").innerHTML = list.length
      ? list.map((b) => `
        <div class="item">
          <div class="item-head">
            <div class="item-meta">
              <span class="pill">${esc(b.label)}</span>
              <span>v${b.version}</span>
              <span>${b.content.length}/${b.max_chars} chars</span>
            </div>
            <button class="btn secondary small" data-edit-block="${esc(b.label)}">Edit</button>
          </div>
          <div class="item-body">${esc(b.content)}</div>
        </div>`).join("")
      : `<div class="muted">No working blocks yet.</div>`;

    document.querySelectorAll("[data-edit-block]").forEach((btn) => {
      btn.addEventListener("click", () => {
        const b = list.find((x) => x.label === btn.dataset.editBlock);
        if (!b) return;
        $("block-label").value = b.label;
        $("block-content").value = b.content;
      });
    });
  }

  async function loadGraph() {
    const asOf = $("graph-asof").value.trim();
    const qs = new URLSearchParams({ namespace: ns() });
    if (asOf) qs.set("as_of", asOf);
    const data = await api(`/v1/graph?${qs.toString()}`);
    const entities = data.entities || [];
    const edges = data.edges || [];
    renderGraphSVG(entities, edges);

    const byId = Object.fromEntries(entities.map((e) => [e.id, e.name]));
    $("graph-edges").innerHTML = edges.length
      ? edges.map((ed) => `
        <div class="item">
          <div class="item-head">
            <div><strong>${esc(byId[ed.source_entity_id] || ed.source_entity_id)}</strong> &mdash; <span class="pill">${esc(ed.relation)}</span> &rarr; <strong>${esc(byId[ed.target_entity_id] || ed.target_entity_id)}</strong></div>
            <button class="btn danger small" data-expire-edge="${esc(ed.id)}">Expire</button>
          </div>
          <div class="item-meta">
            <span>valid_from=${esc(ed.valid_from)}</span>
            ${ed.valid_to ? `<span>valid_to=${esc(ed.valid_to)}</span>` : ""}
            ${ed.source_memory_id ? `<span>mem=${esc(ed.source_memory_id)}</span>` : ""}
          </div>
        </div>`).join("")
      : `<div class="muted">No active edges in this view.</div>`;

    document.querySelectorAll("[data-expire-edge]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          await api(`/v1/graph/edges/${encodeURIComponent(btn.dataset.expireEdge)}/expire`, { method: "POST", body: "{}" });
          showToast("Edge expired");
          loadGraph();
        } catch (err) {
          showToast(err.message, true);
        }
      });
    });
  }

  function renderGraphSVG(entities, edges) {
    const svg = $("graph-svg");
    const styles = getComputedStyle(document.documentElement);
    const primary = styles.getPropertyValue("--primary").trim() || "#1f44b0";
    const ok = styles.getPropertyValue("--ok").trim() || "#17692f";
    const tile = styles.getPropertyValue("--tile").trim() || "#ffffff";
    const fg = styles.getPropertyValue("--foreground").trim() || "#0d1020";
    const muted = styles.getPropertyValue("--muted-foreground").trim() || "#485069";

    if (!entities.length) {
      svg.innerHTML = `<text x="450" y="200" text-anchor="middle" fill="${muted}" font-size="14">No entities yet — add an edge above</text>`;
      return;
    }
    const cx = 450, cy = 200, r = Math.min(148, 56 + entities.length * 14);
    const pos = {};
    entities.forEach((e, i) => {
      const a = (2 * Math.PI * i) / entities.length - Math.PI / 2;
      pos[e.id] = { x: cx + r * Math.cos(a), y: cy + r * Math.sin(a), e };
    });

    let html = `<defs><marker id="arrow" viewBox="0 0 10 10" refX="22" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="${primary}"/></marker></defs>`;
    for (const ed of edges) {
      const a = pos[ed.source_entity_id], b = pos[ed.target_entity_id];
      if (!a || !b) continue;
      const mx = (a.x + b.x) / 2, my = (a.y + b.y) / 2;
      html += `<line x1="${a.x}" y1="${a.y}" x2="${b.x}" y2="${b.y}" stroke="${primary}" stroke-opacity="0.7" stroke-width="1.8" marker-end="url(#arrow)"/>`;
      html += `<text x="${mx}" y="${my - 6}" text-anchor="middle" fill="${muted}" font-size="11" font-family="var(--mono)">${esc(ed.relation)}</text>`;
    }
    for (const id of Object.keys(pos)) {
      const { x, y, e } = pos[id];
      html += `<circle cx="${x}" cy="${y}" r="16" fill="${tile}" stroke="${ok}" stroke-width="2.2"/>`;
      html += `<text x="${x}" y="${y + 31}" text-anchor="middle" fill="${fg}" font-size="12" font-weight="600">${esc(e.name)}</text>`;
    }
    svg.innerHTML = html;
  }

  async function loadAudit() {
    const data = await api("/v1/events?limit=100");
    const list = data.events || [];
    $("audit-count").textContent = `${list.length} events`;
    $("audit-list").innerHTML = list.length
      ? list.map((ev) => `
        <div class="item">
          <div class="item-meta">
            <span class="pill">${esc(ev.action)}</span>
            <span>#${ev.seq}</span>
            <span>${esc(ev.memory_id)}</span>
            <span>${esc(ev.created_at)}</span>
            <span>${esc(ev.detail_json)}</span>
          </div>
        </div>`).join("")
      : `<div class="muted">No audit events recorded yet.</div>`;
  }

  $("add-mem-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const rawCats = ($("mem-categories").value || "").split(",").map((s) => s.trim()).filter(Boolean);
      const res = await api("/v1/memories", {
        method: "POST",
        body: JSON.stringify({
          content: $("mem-content").value,
          type: $("mem-type").value,
          categories: rawCats,
          importance: parseFloat($("mem-importance").value) || 0.5,
          scope: { namespace: ns(), project: $("mem-project").value.trim() },
        }),
      });
      $("mem-content").value = "";
      $("mem-categories").value = "";
      showToast(res.deduplicated ? "Duplicate memory already stored" : "Memory saved");
      refreshActive();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("set-block-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const label = $("block-label").value.trim();
      await api(`/v1/blocks/${encodeURIComponent(label)}?namespace=${encodeURIComponent(ns())}`, {
        method: "PUT",
        body: JSON.stringify({ scope: { namespace: ns() }, content: $("block-content").value }),
      });
      $("block-label").value = "";
      $("block-content").value = "";
      showToast("Working block saved");
      loadBlocks();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("add-link-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      await api("/v1/graph/link", {
        method: "POST",
        body: JSON.stringify({
          namespace: ns(),
          source: $("link-src").value.trim(),
          relation: $("link-rel").value.trim(),
          target: $("link-dst").value.trim(),
          source_memory_id: $("link-mem").value.trim(),
        }),
      });
      $("link-src").value = "";
      $("link-rel").value = "";
      $("link-dst").value = "";
      $("link-mem").value = "";
      showToast("Graph edge added");
      loadGraph();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("graph-load-btn").addEventListener("click", () => {
    loadGraph().catch((err) => showToast(err.message, true));
  });

  $("debug-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const body = { query: $("debug-query").value, scope: { namespace: ns() }, limit: 15 };
      const asOf = $("debug-asof").value.trim();
      if (asOf) body.as_of = asOf;
      const data = await api("/v1/recall", { method: "POST", body: JSON.stringify(body) });
      const list = data.results || [];
      $("debug-results").innerHTML = list.length
        ? list.map((r) => `
          <div class="item">
            <div class="item-body">${esc(r.memory.content)}</div>
            <div class="score-grid">
              <div class="score-cell"><span>Lexical</span><strong>${r.score.lexical_rank || "-"}</strong></div>
              <div class="score-cell"><span>Vector</span><strong>${r.score.vector_rank || "-"}</strong></div>
              <div class="score-cell"><span>Graph PPR</span><strong>${(r.score.graph_ppr || 0).toFixed(4)}</strong></div>
              ${r.score.rerank_score ? `<div class="score-cell"><span>Rerank</span><strong>${r.score.rerank_score.toFixed(4)}</strong></div>` : ""}
              <div class="score-cell"><span>RRF</span><strong>${r.score.rrf_score.toFixed(5)}</strong></div>
              <div class="score-cell"><span>Decay</span><strong>${r.score.decay_factor.toFixed(3)}</strong></div>
              <div class="score-cell"><span>Final</span><strong>${r.score.final_score.toFixed(5)}</strong></div>
            </div>
          </div>`).join("")
        : `<div class="muted">No matches.</div>`;
    } catch (err) {
      showToast(err.message, true);
    }
  });

  async function loadKBDocs() {
    const data = await api(`/v1/kb/documents?namespace=${encodeURIComponent(ns())}&limit=100`);
    const list = data.documents || [];
    $("kb-doc-list").innerHTML = list.length
      ? list.map((d) => `
        <div class="item">
          <div class="item-head">
            <div class="item-meta">
              <span class="pill">${esc(d.mime_type)}</span>
              <span>${d.chunk_count} chunks</span>
            </div>
            <button class="btn danger small" data-del-kb="${esc(d.id)}">Remove</button>
          </div>
          <div class="item-body">${esc(d.source_path)}</div>
        </div>`).join("")
      : `<div class="muted">No Knowledge Base files indexed yet.</div>`;

    document.querySelectorAll("[data-del-kb]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        try {
          await api(`/v1/kb/documents/${encodeURIComponent(btn.dataset.delKb)}`, { method: "DELETE" });
          showToast("Document removed");
          loadKBDocs();
        } catch (err) {
          showToast(err.message, true);
        }
      });
    });
  }

  $("kb-index-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const st = await api("/v1/kb/index", {
        method: "POST",
        body: JSON.stringify({ namespace: ns(), path: $("kb-path").value.trim() }),
      });
      showToast(`Indexed ${st.indexed} files (${st.chunks} chunks, ${st.unchanged} unchanged)`);
      loadKBDocs();
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("kb-search-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    try {
      const data = await api("/v1/kb/search", {
        method: "POST",
        body: JSON.stringify({ namespace: ns(), query: $("kb-query").value, limit: 15 }),
      });
      const hits = data.hits || [];
      $("kb-hits").innerHTML = hits.length
        ? hits.map((h) => `
          <div class="item">
            <div class="item-meta">
              <span class="pill">${esc(h.heading || "root")}</span>
              <span>score=${h.score.toFixed(3)}</span>
              <span>${esc(h.source_path)}</span>
            </div>
            <div class="item-body" style="margin-top:6px">${esc(h.text)}</div>
          </div>`).join("")
        : `<div class="muted">No matching chunks.</div>`;
    } catch (err) {
      showToast(err.message, true);
    }
  });

  function renderBenchReport(rep) {
    const sum = $("bench-summary");
    sum.style.display = "grid";
    const fmtDur = (ns) => ns >= 1e6 ? (ns / 1e6).toFixed(2) + " ms" : (ns / 1e3).toFixed(0) + " µs";
    sum.innerHTML = `
      <div class="score-cell"><span>Passed (${esc(rep.format || "builtin")})</span><strong>${rep.passed}/${rep.total}</strong></div>
      <div class="score-cell"><span>Recall@1</span><strong>${(rep.recall_at_1 * 100).toFixed(1)}%</strong></div>
      <div class="score-cell"><span>Recall@5</span><strong>${(rep.recall_at_5 * 100).toFixed(1)}%</strong></div>
      <div class="score-cell"><span>MRR</span><strong>${rep.mrr.toFixed(3)}</strong></div>
      <div class="score-cell"><span>Abstention</span><strong>${(rep.abstention_accuracy * 100).toFixed(1)}%</strong></div>
      <div class="score-cell"><span>p50 / p95</span><strong>${fmtDur(rep.p50_latency_ns)} / ${fmtDur(rep.p95_latency_ns)}</strong></div>
    `;
    const cases = (rep.cases || []).slice(0, 100);
    $("bench-cases").innerHTML = cases.map((c) => `
      <div class="item">
        <div class="item-head">
          <div class="item-meta">
            <span class="pill" style="color:${c.passed ? "var(--ok)" : "var(--destructive)"}">${c.passed ? "PASS" : "FAIL"}</span>
            <span class="pill">${esc(c.category)}</span>
            <span>rank=${c.rank || "-"}</span>
            <span>${fmtDur(c.latency_ns)}</span>
          </div>
        </div>
        <div class="item-body">${esc(c.query)}</div>
      </div>`).join("") || `<div class="muted">No cases evaluated.</div>`;
  }

  $("bench-builtin-btn").addEventListener("click", async () => {
    try {
      showToast("Running built-in benchmark...");
      const rep = await api("/v1/bench", { method: "POST", body: "{}" });
      renderBenchReport(rep);
      showToast(`Benchmark done: ${rep.passed}/${rep.total} passed`);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  $("bench-upload-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const file = $("bench-file").files && $("bench-file").files[0];
    if (!file) {
      showToast("Choose a LoCoMo or LongMemEval .json file first", true);
      return;
    }
    try {
      showToast(`Running ${file.name}...`);
      const text = await file.text();
      const max = parseInt($("bench-max").value, 10) || 0;
      const rep = await api("/v1/bench", {
        method: "POST",
        body: JSON.stringify({ dataset_json: text, max }),
      });
      renderBenchReport(rep);
      showToast(`Dataset (${rep.format}): ${rep.passed}/${rep.total} passed`);
    } catch (err) {
      showToast(err.message, true);
    }
  });

  // Playground state
  let pgHistory = [];
  let pgTurnTraces = []; // cumulative trace per turn so earlier tool calls stay visible

  function summarizeToolEvent(ev) {
    try {
      const args = JSON.parse(ev.arguments || "{}");
      const res = JSON.parse(ev.result || "{}");
      switch (ev.tool) {
        case "recall":
          return `recall("${args.query || ""}") → ${Array.isArray(res) ? res.length : 0} hits`;
        case "remember":
          return args.supersedes_id ? `remember (superseded old)` : `remember("${String(args.content || "").slice(0, 36)}")`;
        case "graph_link":
          return `graph: ${args.source} → ${args.relation} → ${args.target}`;
        case "block_set":
          return `block_set(${args.label})`;
        case "forget":
          return `forget(${args.id})`;
        case "kb_search":
          return `kb_search("${args.query || ""}") → ${Array.isArray(res) ? res.length : 0} chunks`;
      }
    } catch (_) {}
    return ev.tool;
  }

  function renderPGMessages() {
    const box = $("pg-messages");
    if (!pgHistory.length) {
      box.innerHTML = `<div class="muted">Send a message — e.g. "Where does Alice live?" or "Remember that I prefer dark mode and Go."</div>`;
      return;
    }
    let html = "";
    let turnIdx = 0;
    for (const m of pgHistory) {
      if (m.role === "assistant") {
        const t = pgTurnTraces[turnIdx];
        const chips = [];
        if (t && t.auto_recalled && t.auto_recalled.length) {
          chips.push(`<span class="tool-chip">auto-recalled ${t.auto_recalled.length} memories</span>`);
        }
        if (t && t.trace && t.trace.length) {
          for (const ev of t.trace) {
            chips.push(`<span class="tool-chip">${esc(summarizeToolEvent(ev))} · ${ev.duration_ms}ms</span>`);
          }
        }
        if (chips.length) {
          html += `<div class="turn-tools">${chips.join("")}</div>`;
        }
        turnIdx++;
      }
      html += `<div class="bubble ${esc(m.role)}">${esc(m.content)}</div>`;
    }
    box.innerHTML = html;
    box.scrollTop = box.scrollHeight;
  }

  function renderPGTrace() {
    if (!pgTurnTraces.length) {
      $("pg-trace").innerHTML = `<div class="muted">Tool calls (recall, remember, block_set, graph_link, kb_search) appear here as the agent runs.</div>`;
      return;
    }
    const latest = pgTurnTraces[pgTurnTraces.length - 1];
    const blocks = latest.blocks_injected || [];
    const autoRec = latest.auto_recalled || [];
    let html = "";
    if (blocks.length) {
      html += `<div class="item"><div class="item-meta"><span class="pill">Working Blocks Injected (${blocks.length})</span></div><div class="item-body" style="margin-top:4px">${blocks.map((b) => `<strong>${esc(b.label)}</strong>: ${esc(b.content)}`).join("<br>")}</div></div>`;
    }
    if (autoRec.length) {
      html += `<div class="item"><div class="item-meta"><span class="pill">Auto-Recalled (${autoRec.length})</span></div><div class="item-body" style="margin-top:4px;font-size:12.5px">${autoRec.map((r) => `• ${esc(r.memory.content)} <span class="muted">(${r.score.final_score.toFixed(4)})</span>`).join("<br>")}</div></div>`;
    }
    for (let i = pgTurnTraces.length - 1; i >= 0; i--) {
      const turn = pgTurnTraces[i];
      if (!turn.trace || !turn.trace.length) continue;
      for (const ev of turn.trace) {
        html += `
          <div class="item">
            <div class="item-head">
              <div class="item-meta">
                <span class="pill">Turn ${i + 1}</span>
                <span class="pill">${esc(ev.tool)}</span>
                <span>${ev.duration_ms}ms</span>
                ${ev.error ? `<span class="pill" style="color:var(--destructive)">error</span>` : ""}
              </div>
            </div>
            <div class="item-body" style="font-size:12.5px">${esc(summarizeToolEvent(ev))}</div>
            <details class="trace-details">
              <summary>Inspect raw JSON</summary>
              <pre class="trace-pre">${esc(ev.arguments)}</pre>
              <pre class="trace-pre">${esc(ev.error || ev.result)}</pre>
            </details>
          </div>`;
      }
    }
    $("pg-trace").innerHTML = html || `<div class="muted">No memory tool calls triggered yet in this chat.</div>`;
  }

  $("pg-clear-btn").addEventListener("click", () => {
    pgHistory = [];
    pgTurnTraces = [];
    renderPGMessages();
    $("pg-trace").innerHTML = `<div class="muted">Chat cleared. Memories &amp; Working Blocks remain persisted!</div>`;
  });

  $("pg-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const text = $("pg-input").value.trim();
    if (!text) return;
    pgHistory.push({ role: "user", content: text });
    $("pg-input").value = "";
    renderPGMessages();
    const btn = $("pg-send-btn");
    btn.disabled = true;
    btn.textContent = "Thinking...";
    try {
      const res = await api("/v1/playground/chat", {
        method: "POST",
        body: JSON.stringify({
          namespace: ns(),
          messages: pgHistory,
          provider: $("pg-provider").value,
          base_url: $("pg-url").value.trim(),
          model: $("pg-model").value.trim(),
          api_key: $("pg-key").value.trim(),
          auto_recall: $("pg-auto-recall").checked,
        }),
      });
      pgTurnTraces.push(res);
      pgHistory.push({ role: "assistant", content: res.reply || "(empty reply)" });
      renderPGMessages();
      renderPGTrace();
      loadMemories();
      loadBlocks();
      loadAudit();
    } catch (err) {
      pgHistory.pop();
      renderPGMessages();
      showToast(err.message, true);
    } finally {
      btn.disabled = false;
      btn.textContent = "Send";
    }
  });

  async function refreshActive() {
    try {
      await Promise.all([loadStatus(), loadMemories(), loadBlocks(), loadAudit()]);
      if (activeTab === "graph") await loadGraph();
      if (activeTab === "kb") await loadKBDocs();
    } catch (err) {
      showToast(err.message, true);
    }
  }

  $("refresh-btn").addEventListener("click", refreshActive);
  $("ns-input").addEventListener("change", refreshActive);
  refreshActive();
})();
