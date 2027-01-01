(() => {
  const $ = (id) => document.getElementById(id);
  const ns = () => ($("ns-input").value || "default").trim();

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
      $("tab-" + btn.dataset.tab).classList.add("active");
      if (btn.dataset.tab === "graph") loadGraph();
      if (btn.dataset.tab === "audit") loadAudit();
    });
  });

  async function loadMemories() {
    const data = await api(`/v1/memories?namespace=${encodeURIComponent(ns())}&limit=100`);
    const list = data.memories || [];
    $("mem-count").textContent = list.length;
    $("mem-list").innerHTML = list.length
      ? list.map((m) => `
        <div class="item">
          <div class="item-head">
            <div class="item-meta">
              <span class="badge">${esc(m.type)}</span>
              <span>${esc(m.id)}</span>
              <span>imp=${m.importance.toFixed(2)}</span>
              <span>stab=${m.stability.toFixed(1)}d</span>
              <span>hits=${m.access_count}</span>
            </div>
            <button class="btn danger small" data-forget="${esc(m.id)}">Forget</button>
          </div>
          <div class="item-body">${esc(m.content)}</div>
        </div>`).join("")
      : `<div class="muted">No memories in namespace "${esc(ns())}".</div>`;

    document.querySelectorAll("[data-forget]").forEach((btn) => {
      btn.addEventListener("click", async () => {
        await api(`/v1/memories/${encodeURIComponent(btn.dataset.forget)}`, { method: "DELETE" });
        loadAll();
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
              <span class="badge">${esc(b.label)}</span>
              <span>v${b.version}</span>
              <span>${b.content.length}/${b.max_chars} chars</span>
            </div>
            <button class="btn small" data-edit-block="${esc(b.label)}">Edit</button>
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
            <div><strong>${esc(byId[ed.source_entity_id] || ed.source_entity_id)}</strong> &mdash; <span class="badge">${esc(ed.relation)}</span> &rarr; <strong>${esc(byId[ed.target_entity_id] || ed.target_entity_id)}</strong></div>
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
        await api(`/v1/graph/edges/${encodeURIComponent(btn.dataset.expireEdge)}/expire`, { method: "POST", body: "{}" });
        loadGraph();
      });
    });
  }

  function renderGraphSVG(entities, edges) {
    const svg = $("graph-svg");
    if (!entities.length) {
      svg.innerHTML = `<text x="450" y="210" text-anchor="middle" fill="#8b95a7" font-size="14">No entities yet — add an edge above</text>`;
      return;
    }
    const cx = 450, cy = 210, r = Math.min(155, 50 + entities.length * 14);
    const pos = {};
    entities.forEach((e, i) => {
      const a = (2 * Math.PI * i) / entities.length - Math.PI / 2;
      pos[e.id] = { x: cx + r * Math.cos(a), y: cy + r * Math.sin(a), e };
    });

    let html = `<defs><marker id="arrow" viewBox="0 0 10 10" refX="22" refY="5" markerWidth="6" markerHeight="6" orient="auto-start-reverse"><path d="M 0 0 L 10 5 L 0 10 z" fill="#5b8cff"/></marker></defs>`;
    for (const ed of edges) {
      const a = pos[ed.source_entity_id], b = pos[ed.target_entity_id];
      if (!a || !b) continue;
      const mx = (a.x + b.x) / 2, my = (a.y + b.y) / 2;
      html += `<line x1="${a.x}" y1="${a.y}" x2="${b.x}" y2="${b.y}" stroke="#5b8cff" stroke-opacity="0.65" stroke-width="1.8" marker-end="url(#arrow)"/>`;
      html += `<text x="${mx}" y="${my - 5}" text-anchor="middle" fill="#8b95a7" font-size="11">${esc(ed.relation)}</text>`;
    }
    for (const id of Object.keys(pos)) {
      const { x, y, e } = pos[id];
      html += `<circle cx="${x}" cy="${y}" r="16" fill="#1f2430" stroke="#3dd68c" stroke-width="2"/>`;
      html += `<text x="${x}" y="${y + 30}" text-anchor="middle" fill="#e6eaf2" font-size="12">${esc(e.name)}</text>`;
    }
    svg.innerHTML = html;
  }

  async function loadAudit() {
    const data = await api("/v1/events?limit=100");
    const list = data.events || [];
    $("audit-count").textContent = list.length;
    $("audit-list").innerHTML = list.length
      ? list.map((ev) => `
        <div class="item">
          <div class="item-meta">
            <span class="badge">${esc(ev.action)}</span>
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
    await api("/v1/memories", {
      method: "POST",
      body: JSON.stringify({
        content: $("mem-content").value,
        type: $("mem-type").value,
        importance: parseFloat($("mem-importance").value) || 0.5,
        scope: { namespace: ns(), project: $("mem-project").value.trim() },
      }),
    });
    $("mem-content").value = "";
    loadAll();
  });

  $("set-block-form").addEventListener("submit", async (e) => {
    e.preventDefault();
    const label = $("block-label").value.trim();
    await api(`/v1/blocks/${encodeURIComponent(label)}?namespace=${encodeURIComponent(ns())}`, {
      method: "PUT",
      body: JSON.stringify({ scope: { namespace: ns() }, content: $("block-content").value }),
    });
    $("block-label").value = "";
    $("block-content").value = "";
    loadBlocks();
  });

  $("add-link-form").addEventListener("submit", async (e) => {
    e.preventDefault();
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
    loadGraph();
  });

  $("graph-load-btn").addEventListener("click", loadGraph);

  $("debug-form").addEventListener("submit", async (e) => {
    e.preventDefault();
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
            <div class="score-cell"><span>Lexical Rank</span><strong>${r.score.lexical_rank || "-"}</strong></div>
            <div class="score-cell"><span>Graph PPR</span><strong>${(r.score.graph_ppr || 0).toFixed(4)}</strong></div>
            <div class="score-cell"><span>RRF Score</span><strong>${r.score.rrf_score.toFixed(5)}</strong></div>
            <div class="score-cell"><span>Decay</span><strong>${r.score.decay_factor.toFixed(3)}</strong></div>
            <div class="score-cell"><span>Final</span><strong>${r.score.final_score.toFixed(5)}</strong></div>
          </div>
        </div>`).join("")
      : `<div class="muted">No matches.</div>`;
  });

  function loadAll() {
    loadMemories();
    loadBlocks();
  }

  $("refresh-btn").addEventListener("click", loadAll);
  $("ns-input").addEventListener("change", loadAll);
  loadAll();
})();
