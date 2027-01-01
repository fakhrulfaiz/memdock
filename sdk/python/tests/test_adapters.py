"""Zero-dependency unit tests for memdock Python SDK extensions and framework adapters."""

from __future__ import annotations

import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer
from typing import Any
from urllib.parse import parse_qs, urlparse

from memdock import Memdock
from memdock.adapters import (
    MemdockADKMemoryService,
    MemdockCrewStorage,
    MemdockLangGraphStore,
    memdock_agent_tools,
)


class _FakeMemdockHandler(BaseHTTPRequestHandler):
    memories: dict[str, dict[str, Any]] = {}
    counter: int = 0

    def log_message(self, format: str, *args: Any) -> None:  # noqa: A002
        return

    def _send(self, status: int, body: dict[str, Any]) -> None:
        raw = json.dumps(body).encode("utf-8")
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def _read_json(self) -> dict[str, Any]:
        length = int(self.headers.get("Content-Length", "0"))
        if length <= 0:
            return {}
        return json.loads(self.rfile.read(length).decode("utf-8"))

    def do_POST(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        body = self._read_json()
        if parsed.path == "/v1/memories":
            type(self).counter += 1
            mid = f"mem_{type(self).counter}"
            mem = {
                "id": mid,
                "content": body["content"],
                "scope": body.get("scope", {"namespace": "default"}),
                "metadata": body.get("metadata") or {},
                "categories": body.get("categories") or [],
                "created_at": "2027-01-01T00:00:00Z",
            }
            self.memories[mid] = mem
            self._send(201, {"memory": mem, "deduplicated": False})
            return
        if parsed.path == "/v1/recall":
            q = (body.get("query") or "").lower()
            ns = (body.get("scope") or {}).get("namespace", "default")
            hits = []
            for m in self.memories.values():
                if m["scope"].get("namespace") == ns and (not q or q in m["content"].lower()):
                    hits.append({"memory": m, "score": {"final_score": 0.9}})
            self._send(200, {"results": hits})
            return
        if parsed.path == "/v1/mem0/memories":
            results = []
            for msg in body.get("messages", []):
                type(self).counter += 1
                mid = f"mem_{type(self).counter}"
                mem = {
                    "id": mid,
                    "content": msg["content"],
                    "scope": {"namespace": body.get("namespace", "default"), "user": body.get("user_id", "")},
                    "metadata": body.get("metadata") or {},
                    "created_at": "2027-01-01T00:00:00Z",
                }
                self.memories[mid] = mem
                results.append({"id": mid, "memory": msg["content"], "event": "ADD"})
            self._send(201, {"results": results})
            return
        self._send(404, {"error": "not found"})

    def do_GET(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        qs = parse_qs(parsed.query)
        if parsed.path == "/v1/memories":
            ns = (qs.get("namespace") or ["default"])[0]
            mems = [m for m in self.memories.values() if m["scope"].get("namespace") == ns]
            self._send(200, {"memories": mems})
            return
        if parsed.path.endswith("/history"):
            self._send(200, {"history": [{"action": "ADD"}, {"action": "UPDATE"}]})
            return
        self._send(404, {"error": "not found"})

    def do_PATCH(self) -> None:  # noqa: N802
        mid = self.path.rsplit("/", 1)[-1]
        body = self._read_json()
        mem = self.memories[mid]
        if "content" in body:
            mem["content"] = body["content"]
        if "metadata" in body:
            mem["metadata"] = body["metadata"]
        self._send(200, {"memory": mem})

    def do_DELETE(self) -> None:  # noqa: N802
        parsed = urlparse(self.path)
        if parsed.path == "/v1/memories":
            ids = list(self.memories.keys())
            self.memories.clear()
            self._send(200, {"deleted_count": len(ids), "deleted_ids": ids})
            return
        mid = parsed.path.rsplit("/", 1)[-1]
        self.memories.pop(mid, None)
        self._send(200, {"forgotten": mid})


class AdapterTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls) -> None:
        _FakeMemdockHandler.memories = {}
        _FakeMemdockHandler.counter = 0
        cls.srv = HTTPServer(("127.0.0.1", 0), _FakeMemdockHandler)
        cls.port = cls.srv.server_address[1]
        cls.thread = threading.Thread(target=cls.srv.serve_forever, daemon=True)
        cls.thread.start()
        cls.client = Memdock(f"http://127.0.0.1:{cls.port}")

    @classmethod
    def tearDownClass(cls) -> None:
        cls.srv.shutdown()
        cls.srv.server_close()

    def setUp(self) -> None:
        _FakeMemdockHandler.memories.clear()

    def test_langgraph_store(self) -> None:
        store = MemdockLangGraphStore(self.client)
        store.put(("users", "faiz"), "theme", {"text": "Prefers dark theme", "editor": "zed"})
        item = store.get(("users", "faiz"), "theme")
        self.assertIsNotNone(item)
        assert item is not None
        self.assertEqual(item.value["content"], "Prefers dark theme")
        hits = store.search(("users", "faiz"), query="dark")
        self.assertEqual(len(hits), 1)
        store.delete(("users", "faiz"), "theme")
        self.assertIsNone(store.get(("users", "faiz"), "theme"))

    def test_crewai_storage(self) -> None:
        crew = MemdockCrewStorage(self.client, namespace="crew", agent="researcher")
        crew.save("Use Postgres for billing", metadata={"domain": "payments"})
        hits = crew.search("billing")
        self.assertEqual(len(hits), 1)
        self.assertIn("Postgres", hits[0]["context"])
        crew.reset()
        self.assertEqual(crew.search("billing"), [])

    def test_adk_memory_service(self) -> None:
        svc = MemdockADKMemoryService(self.client, infer=False)
        session = {
            "app_name": "planner",
            "user_id": "faiz",
            "id": "s1",
            "events": [{"author": "user", "content": "Book flights to Tokyo in May"}],
        }
        added = svc.add_session_to_memory(session)
        self.assertEqual(len(added), 1)
        res = svc.search_memory(app_name="planner", user_id="faiz", query="Tokyo")
        self.assertEqual(len(res["memories"]), 1)

    def test_openai_agent_tools(self) -> None:
        tools = {fn.__name__: fn for fn in memdock_agent_tools(self.client, namespace="oa", user="faiz")}
        created = tools["remember"]("Prefers Go for CLIs", categories=["lang"])
        mid = created["memory"]["id"]
        tools["update_memory"](mid, "Prefers Go 1.27 for CLIs")
        hits = tools["recall"]("Go 1.27")
        self.assertEqual(len(hits), 1)
        self.assertEqual(len(self.client.history(mid)), 2)


if __name__ == "__main__":
    unittest.main()
