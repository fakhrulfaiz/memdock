"""Opt-in Google ADK MemoryService adapter backed by memdock (zero extra dependencies)."""

from __future__ import annotations

from typing import Any

from ..client import Memdock


class MemdockADKMemoryService:
    """Duck-typed Google ADK MemoryService (add_session_to_memory / search_memory) backed by memdock."""

    def __init__(self, client: Memdock, *, infer: bool = True) -> None:
        self.client = client
        self.infer = infer

    def add_session_to_memory(self, session: Any) -> list[dict[str, Any]]:
        """Extract messages from an ADK Session object (or dict) and ingest into memdock."""
        app_name = getattr(session, "app_name", None) or (session.get("app_name") if isinstance(session, dict) else "default")
        user_id = getattr(session, "user_id", None) or (session.get("user_id") if isinstance(session, dict) else "")
        run_id = getattr(session, "id", None) or (session.get("id") if isinstance(session, dict) else "")
        events = getattr(session, "events", None) or (session.get("events") if isinstance(session, dict) else []) or []

        messages: list[dict[str, str]] = []
        for ev in events:
            if isinstance(ev, dict):
                role = str(ev.get("author") or ev.get("role") or "user")
                raw_content = ev.get("content")
                if isinstance(raw_content, dict) and isinstance(raw_content.get("parts"), list):
                    text = " ".join(
                        str(p.get("text", "")) for p in raw_content["parts"] if isinstance(p, dict) and p.get("text")
                    )
                else:
                    text = str(raw_content or ev.get("text") or "")
            else:
                role = str(getattr(ev, "author", "user"))
                content = getattr(ev, "content", None)
                parts = getattr(content, "parts", None) or []
                text = " ".join(str(getattr(p, "text", "")) for p in parts if getattr(p, "text", ""))
            if text.strip():
                messages.append({"role": role, "content": text.strip()})

        if not messages:
            return []
        return self.client.add_messages(
            messages,
            namespace=str(app_name or self.client.namespace),
            user_id=str(user_id or ""),
            run_id=str(run_id or ""),
            infer=self.infer,
        )

    def search_memory(
        self,
        *,
        app_name: str,
        user_id: str,
        query: str,
        limit: int = 10,
    ) -> dict[str, Any]:
        hits = self.client.recall(query, namespace=app_name or self.client.namespace, user=user_id, limit=limit)
        memories = [
            {
                "id": (h.get("memory") or {}).get("id", ""),
                "content": (h.get("memory") or {}).get("content", ""),
                "author": (h.get("memory") or {}).get("scope", {}).get("agent", ""),
                "timestamp": (h.get("memory") or {}).get("created_at", ""),
                "score": (h.get("score") or {}).get("final_score", 0.0),
            }
            for h in hits
        ]
        return {"memories": memories}
