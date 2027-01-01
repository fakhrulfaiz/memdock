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
        run: str = "",
    ) -> dict[str, str]:
        return {
            "namespace": namespace or self.namespace,
            "user": user,
            "project": project,
            "agent": agent,
            "run": run,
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
        metadata: dict[str, Any] | None = None,
        categories: list[str] | None = None,
        immutable: bool = False,
        expires_at: str | None = None,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
    ) -> dict[str, Any]:
        body: dict[str, Any] = {
            "content": content,
            "type": mem_type,
            "importance": importance,
            "supersedes_id": supersedes_id,
            "immutable": immutable,
            "scope": self._scope(namespace, user, project, agent, run),
        }
        if metadata:
            body["metadata"] = metadata
        if categories:
            body["categories"] = categories
        if expires_at:
            body["expires_at"] = expires_at
        return self._request("POST", "/v1/memories", body=body)

    def update(
        self,
        memory_id: str,
        *,
        content: str | None = None,
        summary: str | None = None,
        metadata: dict[str, Any] | None = None,
        categories: list[str] | None = None,
        importance: float | None = None,
        expires_at: str | None = None,
        clear_ttl: bool = False,
        actor: str = "python-sdk",
    ) -> dict[str, Any]:
        body: dict[str, Any] = {"actor": actor}
        if content is not None:
            body["content"] = content
        if summary is not None:
            body["summary"] = summary
        if metadata is not None:
            body["metadata"] = metadata
        if categories is not None:
            body["categories"] = categories
        if importance is not None:
            body["importance"] = importance
        if expires_at is not None:
            body["expires_at"] = expires_at
        if clear_ttl:
            body["clear_ttl"] = True
        return self._request("PATCH", f"/v1/memories/{urllib.parse.quote(memory_id, safe='')}", body=body)

    def history(self, memory_id: str, *, limit: int = 100) -> list[dict[str, Any]]:
        res = self._request("GET", f"/v1/memories/{urllib.parse.quote(memory_id, safe='')}/history", params={"limit": limit})
        return res.get("history", [])

    def delete_all(
        self,
        *,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
        confirm_all: bool = False,
        actor: str = "python-sdk",
    ) -> dict[str, Any]:
        return self._request(
            "DELETE",
            "/v1/memories",
            params={
                "namespace": namespace or self.namespace,
                "user": user,
                "project": project,
                "agent": agent,
                "run": run,
                "confirm": "all" if confirm_all else "",
                "actor": actor,
            },
        )

    def add_messages(
        self,
        messages: list[dict[str, str]],
        *,
        user_id: str = "",
        agent_id: str = "",
        run_id: str = "",
        namespace: str | None = None,
        metadata: dict[str, Any] | None = None,
        categories: list[str] | None = None,
        infer: bool = True,
        custom_prompt: str = "",
        immutable: bool = False,
        expiration_date: str = "",
    ) -> list[dict[str, Any]]:
        body: dict[str, Any] = {
            "messages": messages,
            "user_id": user_id,
            "agent_id": agent_id,
            "run_id": run_id,
            "namespace": namespace or self.namespace,
            "infer": infer,
            "immutable": immutable,
        }
        if metadata:
            body["metadata"] = metadata
        if categories:
            body["categories"] = categories
        if custom_prompt:
            body["custom_prompt"] = custom_prompt
        if expiration_date:
            body["expiration_date"] = expiration_date
        res = self._request("POST", "/v1/mem0/memories", body=body)
        return res.get("results", [])

    def list_memories(
        self,
        *,
        namespace: str | None = None,
        mem_type: str = "",
        category: str = "",
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
        include_expired: bool = False,
        limit: int = 50,
    ) -> list[dict[str, Any]]:
        res = self._request(
            "GET",
            "/v1/memories",
            params={
                "namespace": namespace or self.namespace,
                "type": mem_type,
                "category": category,
                "user": user,
                "project": project,
                "agent": agent,
                "run": run,
                "include_expired": "true" if include_expired else "",
                "limit": limit,
            },
        )
        return res.get("memories", [])

    def forget(self, memory_id: str, *, actor: str = "python-sdk") -> dict[str, Any]:
        return self._request("DELETE", f"/v1/memories/{urllib.parse.quote(memory_id, safe='')}", params={"actor": actor})

    def recall(
        self,
        query: str,
        *,
        namespace: str | None = None,
        mem_type: str = "",
        category: str = "",
        filters: dict[str, Any] | None = None,
        min_score: float = 0.0,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
        as_of: str | None = None,
        limit: int = 10,
        reinforce: bool = True,
    ) -> list[dict[str, Any]]:
        payload: dict[str, Any] = {
            "query": query,
            "scope": self._scope(namespace, user, project, agent, run),
            "type": mem_type,
            "category": category,
            "limit": limit,
            "reinforce": reinforce,
        }
        if filters:
            payload["filters"] = filters
        if min_score > 0:
            payload["min_score"] = min_score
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
        run: str = "",
    ) -> list[dict[str, Any]]:
        res = self._request(
            "GET",
            "/v1/blocks",
            params={"namespace": namespace or self.namespace, "user": user, "project": project, "agent": agent, "run": run},
        )
        return res.get("blocks", [])

    def get_block(
        self,
        label: str,
        *,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
    ) -> dict[str, Any]:
        return self._request(
            "GET",
            f"/v1/blocks/{urllib.parse.quote(label, safe='')}",
            params={"namespace": namespace or self.namespace, "user": user, "project": project, "agent": agent, "run": run},
        )

    def set_block(
        self,
        label: str,
        content: str,
        *,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
        max_chars: int = 0,
        expected_version: int = 0,
    ) -> dict[str, Any]:
        return self._request(
            "PUT",
            f"/v1/blocks/{urllib.parse.quote(label, safe='')}",
            params={"namespace": namespace or self.namespace, "user": user, "project": project, "agent": agent, "run": run},
            body={
                "scope": self._scope(namespace, user, project, agent, run),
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
        return self._request("POST", f"/v1/graph/edges/{urllib.parse.quote(edge_id, safe='')}/expire", body=body)

    # --- Tier-2 Episodes & Reflection ---

    def ingest_episode(
        self,
        transcript: str,
        *,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
        source_ref: str = "",
    ) -> dict[str, Any]:
        return self._request(
            "POST",
            "/v1/episodes",
            body={"transcript": transcript, "scope": self._scope(namespace, user, project, agent, run), "source_ref": source_ref},
        )

    def reflect(
        self,
        *,
        namespace: str | None = None,
        user: str = "",
        project: str = "",
        agent: str = "",
        run: str = "",
        limit: int = 30,
    ) -> list[dict[str, Any]]:
        res = self._request("POST", "/v1/reflect", body={"scope": self._scope(namespace, user, project, agent, run), "limit": limit})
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
