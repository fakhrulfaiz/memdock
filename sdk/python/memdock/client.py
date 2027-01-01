"""Zero-dependency Python HTTP client for memdock (stdlib urllib only)."""

from __future__ import annotations

import json
import urllib.error
import urllib.parse
import urllib.request
from typing import Any


class MemdockError(RuntimeError):
    """Raised when the memdock HTTP API returns a non-2xx response."""

    def __init__(self, status: int, message: str) -> None:
        super().__init__(f"memdock HTTP {status}: {message}")
        self.status = status
        self.message = message


class Memdock:
    """Thin, zero-dependency client for a running memdock server."""

    def __init__(
        self,
        base_url: str = "http://127.0.0.1:8765",
        *,
        api_key: str | None = None,
        namespace: str = "default",
        timeout: float = 30.0,
    ) -> None:
        self.base_url = base_url.rstrip("/")
        self.api_key = api_key
        self.namespace = namespace
        self.timeout = timeout

    def _request(
        self,
        method: str,
        path: str,
        *,
        params: dict[str, Any] | None = None,
        body: dict[str, Any] | None = None,
    ) -> dict[str, Any]:
        url = self.base_url + path
        if params:
            clean = {k: str(v) for k, v in params.items() if v is not None and v != ""}
            if clean:
                url += "?" + urllib.parse.urlencode(clean)

        data = json.dumps(body).encode("utf-8") if body is not None else None
        headers = {"Content-Type": "application/json"}
        if self.api_key:
            headers["Authorization"] = f"Bearer {self.api_key}"

        req = urllib.request.Request(url, data=data, method=method, headers=headers)
        try:
            with urllib.request.urlopen(req, timeout=self.timeout) as resp:
                raw = resp.read().decode("utf-8")
                return json.loads(raw) if raw else {}
        except urllib.error.HTTPError as exc:
            raw = exc.read().decode("utf-8", errors="replace")
            try:
                msg = json.loads(raw).get("error", raw)
            except Exception:
                msg = raw or exc.reason
            raise MemdockError(exc.code, str(msg)) from None

    def _scope(
        self,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
    ) -> dict[str, str]:
        return {
            "namespace": namespace or self.namespace,
            "user": user,
            "project": project,
            "agent": agent,
        }

    # --- Status ---

    def status(self) -> dict[str, Any]:
        return self._request("GET", "/v1/status")

    # --- Memories ---

    def remember(
        self,
        content: str,
        *,
        mem_type: str = "semantic",
        importance: float = 0.5,
        supersedes_id: str = "",
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
    ) -> dict[str, Any]:
        return self._request(
            "POST",
            "/v1/memories",
            body={
                "content": content,
                "type": mem_type,
                "importance": importance,
                "supersedes_id": supersedes_id,
                "scope": self._scope(namespace, user, project, agent),
            },
        )

    def list_memories(
        self,
        *,
        namespace: str | None = None,
        mem_type: str = "",
        user: str = "",
        project: str = "",
        agent: str = "",
        include_expired: bool = False,
        limit: int = 50,
    ) -> list[dict[str, Any]]:
        res = self._request(
            "GET",
            "/v1/memories",
            params={
                "namespace": namespace or self.namespace,
                "type": mem_type,
                "user": user,
                "project": project,
                "agent": agent,
                "include_expired": "true" if include_expired else "",
                "limit": limit,
            },
        )
        return res.get("memories", [])

    def forget(self, memory_id: str, *, actor: str = "python-sdk") -> dict[str, Any]:
        return self._request("DELETE", f"/v1/memories/{urllib.parse.quote(memory_id)}", params={"actor": actor})

    def recall(
        self,
        query: str,
        *,
        namespace: str | None = None,
        mem_type: str = "",
        user: str = "",
        project: str = "",
        agent: str = "",
        as_of: str | None = None,
        limit: int = 10,
        reinforce: bool = True,
    ) -> list[dict[str, Any]]:
        payload: dict[str, Any] = {
            "query": query,
            "scope": self._scope(namespace, user, project, agent),
            "type": mem_type,
            "limit": limit,
            "reinforce": reinforce,
        }
        if as_of:
            payload["as_of"] = as_of
        res = self._request("POST", "/v1/recall", body=payload)
        return res.get("results", [])

    # --- Working Blocks ---

    def list_blocks(
        self,
        *,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
    ) -> list[dict[str, Any]]:
        res = self._request(
            "GET",
            "/v1/blocks",
            params={"namespace": namespace or self.namespace, "user": user, "project": project, "agent": agent},
        )
        return res.get("blocks", [])

    def get_block(self, label: str, *, namespace: str | None = None) -> dict[str, Any]:
        return self._request(
            "GET",
            f"/v1/blocks/{urllib.parse.quote(label)}",
            params={"namespace": namespace or self.namespace},
        )

    def set_block(
        self,
        label: str,
        content: str,
        *,
        namespace: str | None = None,
        max_chars: int = 0,
        expected_version: int = 0,
    ) -> dict[str, Any]:
        return self._request(
            "PUT",
            f"/v1/blocks/{urllib.parse.quote(label)}",
            params={"namespace": namespace or self.namespace},
            body={
                "scope": self._scope(namespace),
                "content": content,
                "max_chars": max_chars,
                "expected_version": expected_version,
            },
        )

    # --- Bi-Temporal Knowledge Graph ---

    def graph_link(
        self,
        source: str,
        relation: str,
        target: str,
        *,
        namespace: str | None = None,
        source_type: str = "",
        target_type: str = "",
        source_memory_id: str = "",
        valid_from: str | None = None,
    ) -> dict[str, Any]:
        body: dict[str, Any] = {
            "namespace": namespace or self.namespace,
            "source": source,
            "source_type": source_type,
            "relation": relation,
            "target": target,
            "target_type": target_type,
            "source_memory_id": source_memory_id,
        }
        if valid_from:
            body["valid_from"] = valid_from
        return self._request("POST", "/v1/graph/link", body=body)

    def graph_query(self, *, namespace: str | None = None, as_of: str | None = None) -> dict[str, Any]:
        return self._request("GET", "/v1/graph", params={"namespace": namespace or self.namespace, "as_of": as_of})

    def expire_edge(self, edge_id: str, *, valid_to: str | None = None) -> dict[str, Any]:
        body = {"valid_to": valid_to} if valid_to else {}
        return self._request("POST", f"/v1/graph/edges/{urllib.parse.quote(edge_id)}/expire", body=body)

    # --- Tier-2 Episodes & Reflection ---

    def ingest_episode(self, transcript: str, *, namespace: str | None = None, source_ref: str = "") -> dict[str, Any]:
        return self._request(
            "POST",
            "/v1/episodes",
            body={"transcript": transcript, "scope": self._scope(namespace), "source_ref": source_ref},
        )

    def reflect(self, *, namespace: str | None = None, limit: int = 30) -> list[dict[str, Any]]:
        res = self._request("POST", "/v1/reflect", body={"scope": self._scope(namespace), "limit": limit})
        return res.get("insights", [])

    # --- Knowledge Base ---

    def kb_search(self, query: str, *, namespace: str | None = None, limit: int = 10) -> list[dict[str, Any]]:
        res = self._request(
            "POST",
            "/v1/kb/search",
            body={"namespace": namespace or self.namespace, "query": query, "limit": limit},
        )
        return res.get("hits", [])

    def kb_documents(self, *, namespace: str | None = None, limit: int = 100) -> list[dict[str, Any]]:
        res = self._request("GET", "/v1/kb/documents", params={"namespace": namespace or self.namespace, "limit": limit})
        return res.get("documents", [])
