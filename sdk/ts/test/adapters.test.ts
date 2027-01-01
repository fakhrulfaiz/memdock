import assert from "node:assert/strict";
import test from "node:test";
import { Memdock } from "../src/index.ts";
import { createMemdockTools } from "../src/adapters/vercel_ai.ts";

test("Memdock SDK Mem0-parity methods and Vercel AI adapter", async () => {
  const calls: Array<{ method: string; url: string; body: any }> = [];
  const fakeFetch: typeof fetch = async (input, init) => {
    const url = String(input);
    const method = init?.method ?? "GET";
    const body = init?.body ? JSON.parse(String(init.body)) : undefined;
    calls.push({ method, url, body });

    if (method === "POST" && url.endsWith("/v1/memories")) {
      return new Response(JSON.stringify({ memory: { id: "mem_1", content: body.content }, deduplicated: false }), { status: 201 });
    }
    if (method === "PATCH" && url.includes("/v1/memories/mem_1")) {
      return new Response(JSON.stringify({ memory: { id: "mem_1", content: body.content } }), { status: 200 });
    }
    if (method === "POST" && url.endsWith("/v1/recall")) {
      return new Response(JSON.stringify({ results: [{ memory: { id: "mem_1", content: "updated" }, score: { final_score: 0.9 } }] }), { status: 200 });
    }
    if (method === "GET" && url.includes("/history")) {
      return new Response(JSON.stringify({ memory_id: "mem_1", history: [{ action: "ADD" }, { action: "UPDATE" }] }), { status: 200 });
    }
    if (method === "POST" && url.endsWith("/v1/mem0/memories")) {
      return new Response(JSON.stringify({ results: [{ id: "mem_2", memory: "hello", event: "ADD" }] }), { status: 201 });
    }
    return new Response(JSON.stringify({}), { status: 200 });
  };

  const client = new Memdock("http://127.0.0.1:8765", { fetch: fakeFetch });
  const tools = createMemdockTools(client, { namespace: "app", user: "faiz", run: "r1" });

  const added = await tools.remember.execute({ content: "initial", categories: ["pref"] });
  assert.equal(added.memory.id, "mem_1");

  await tools.update_memory.execute({ id: "mem_1", content: "updated" });
  const recalled = await tools.recall.execute({ query: "updated", limit: 3 });
  assert.equal(recalled.length, 1);

  const hist = await client.history("mem_1");
  assert.equal(hist.length, 2);

  const mem0Res = await client.addMessages([{ role: "user", content: "hello" }], { userId: "faiz", runId: "r1" });
  assert.equal(mem0Res[0].event, "ADD");

  assert.ok(calls.some((c) => c.method === "PATCH" && c.url.includes("/v1/memories/mem_1")));
  assert.ok(calls.some((c) => c.method === "POST" && c.url.endsWith("/v1/mem0/memories")));
});
