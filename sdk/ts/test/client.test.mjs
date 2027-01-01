import test from "node:test";
import assert from "node:assert/strict";
import http from "node:http";
import { Memdock, MemdockError } from "../src/index.ts";

test("Memdock TS SDK remember, recall, and error handling", async () => {
  const srv = http.createServer((req, res) => {
    let raw = "";
    req.on("data", (c) => (raw += c));
    req.on("end", () => {
      res.setHeader("Content-Type", "application/json");
      if (req.url === "/v1/memories" && req.method === "POST") {
        const body = JSON.parse(raw);
        res.statusCode = 201;
        res.end(JSON.stringify({ memory: { id: "mem_ts1", content: body.content }, deduplicated: false }));
      } else if (req.url === "/v1/recall" && req.method === "POST") {
        res.statusCode = 200;
        res.end(JSON.stringify({ results: [{ memory: { id: "mem_ts1", content: "Alice uses Go" }, score: { final_score: 0.5 } }] }));
      } else {
        res.statusCode = 404;
        res.end(JSON.stringify({ error: "not found" }));
      }
    });
  });

  await new Promise((resolve) => srv.listen(0, "127.0.0.1", resolve));
  const { port } = srv.address();
  try {
    const client = new Memdock(`http://127.0.0.1:${port}`);
    const added = await client.remember("Alice uses Go");
    assert.equal(added.memory.id, "mem_ts1");
    const hits = await client.recall("Alice");
    assert.equal(hits.length, 1);
    await assert.rejects(() => client.getBlock("missing"), (err) => err instanceof MemdockError && err.status === 404);
  } finally {
    srv.close();
  }
});
