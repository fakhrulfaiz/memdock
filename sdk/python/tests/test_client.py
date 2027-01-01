import json
import threading
import unittest
from http.server import BaseHTTPRequestHandler, HTTPServer

from memdock import Memdock, MemdockError


class _MockHandler(BaseHTTPRequestHandler):
    def log_message(self, format, *args):  # silence test logs
        pass

    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length).decode() or "{}")
        if self.path == "/v1/memories":
            self._send(201, {"memory": {"id": "mem_1", "content": body["content"]}, "deduplicated": False})
        elif self.path == "/v1/recall":
            self._send(200, {"results": [{"memory": {"id": "mem_1", "content": "Alice uses Go"}, "score": {"final_score": 0.5}}]})
        else:
            self._send(404, {"error": "not found"})

    def do_GET(self):
        if self.path == "/v1/status":
            self._send(200, {"tier": "tier0", "vector_backend": "none"})
        else:
            self._send(401, {"error": "unauthorized"})

    def _send(self, code, payload):
        raw = json.dumps(payload).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)


class TestMemdockPythonSDK(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.srv = HTTPServer(("127.0.0.1", 0), _MockHandler)
        cls.port = cls.srv.server_address[1]
        cls.thread = threading.Thread(target=cls.srv.serve_forever, daemon=True)
        cls.thread.start()

    @classmethod
    def tearDownClass(cls):
        cls.srv.shutdown()
        cls.srv.server_close()

    def test_remember_recall_and_error(self):
        c = Memdock(f"http://127.0.0.1:{self.port}")
        self.assertEqual(c.status()["tier"], "tier0")
        added = c.remember("Alice uses Go")
        self.assertEqual(added["memory"]["id"], "mem_1")
        hits = c.recall("Alice")
        self.assertEqual(len(hits), 1)
        with self.assertRaises(MemdockError) as ctx:
            c.get_block("missing")
        self.assertEqual(ctx.exception.status, 401)


if __name__ == "__main__":
    unittest.main()
