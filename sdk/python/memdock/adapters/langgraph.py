"""Opt-in LangGraph BaseStore-compatible adapter backed by memdock (zero extra dependencies)."""

from __future__ import annotations

import json
from dataclasses import dataclass
from typing import Any

from ..client import Memdock


@dataclass
class StoreItem:
    """Matches LangGraph's Item shape (namespace, key, value, score)."""

    namespace: tuple[str, ...]
    key: str
    value: dict[str, Any]
    score: float | None = None


class MemdockLangGraphStore:
    """Duck-typed LangGraph Store adapter (put / get / search / delete) backed by memdock."""

    def __init__(self, client: Memdock) -> None:
        self.client = client

    @staticmethod
    def _ns_str(namespace: tuple[str, ...]) -> str:
        return "/".join(p.strip() for p in namespace if p and p.strip()) or "default"

    def put(self, namespace: tuple[str, ...], key: str, value: dict[str, Any]) -> StoreItem:
        ns = self._ns_str(namespace)
        content = str(value.get("text") or value.get("content") or json.dumps(value, sort_keys=True))
        meta = {"_lg_key": key, **{k: v for k, v in value.items() if k not in ("text", "content")}}
        # Update existing item with same key if present, else add new memory.
        existing = self.get(namespace, key)
        if existing is not None:
            mem_id = existing.value.get("_memdock_id", "")
            if mem_id:
                self.client.update(mem_id, content=content, metadata=meta, actor="langgraph")
                return StoreItem(namespace=namespace, key=key, value=value)
        self.client.remember(content, namespace=ns, metadata=meta)
        return StoreItem(namespace=namespace, key=key, value=value)

    def get(self, namespace: tuple[str, ...], key: str) -> StoreItem | None:
        ns = self._ns_str(namespace)
        mems = self.client.list_memories(namespace=ns, limit=200)
        for m in mems:
            meta = m.get("metadata") or {}
            if meta.get("_lg_key") == key:
                val = {k: v for k, v in meta.items() if k != "_lg_key"}
                val["content"] = m.get("content", "")
                val["_memdock_id"] = m.get("id", "")
                return StoreItem(namespace=namespace, key=key, value=val)
        return None

    def search(
        self,
        namespace_prefix: tuple[str, ...],
        *,
        query: str | None = None,
        filter: dict[str, Any] | None = None,
        limit: int = 10,
    ) -> list[StoreItem]:
        ns = self._ns_str(namespace_prefix)
        if query:
            hits = self.client.recall(query, namespace=ns, filters=filter, limit=limit)
            out: list[StoreItem] = []
            for h in hits:
                m = h.get("memory", {})
                meta = m.get("metadata") or {}
                key = str(meta.get("_lg_key") or m.get("id", ""))
                val = {k: v for k, v in meta.items() if k != "_lg_key"}
                val["content"] = m.get("content", "")
                out.append(
                    StoreItem(
                        namespace=namespace_prefix,
                        key=key,
                        value=val,
                        score=(h.get("score") or {}).get("final_score"),
                    )
                )
            return out
        mems = self.client.list_memories(namespace=ns, limit=max(limit, 100))
        out = []
        for m in mems:
            meta = m.get("metadata") or {}
            if filter and any(meta.get(fk) != fv for fk, fv in filter.items()):
                continue
            val = {k: v for k, v in meta.items() if k != "_lg_key"}
            val["content"] = m.get("content", "")
            out.append(
                StoreItem(
                    namespace=namespace_prefix,
                    key=str(meta.get("_lg_key") or m.get("id", "")),
                    value=val,
                )
            )
            if len(out) >= limit:
                break
        return out

    def delete(self, namespace: tuple[str, ...], key: str) -> None:
        existing = self.get(namespace, key)
        if existing and existing.value.get("_memdock_id"):
            self.client.forget(existing.value["_memdock_id"], actor="langgraph")
