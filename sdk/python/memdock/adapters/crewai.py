"""Opt-in CrewAI memory storage adapter backed by memdock (zero extra dependencies)."""

from __future__ import annotations

from typing import Any

from ..client import Memdock


class MemdockCrewStorage:
    """Drop-in CrewAI storage adapter (save / search / reset) backed by memdock."""

    def __init__(
        self,
        client: Memdock,
        *,
        namespace: str | None = None,
        agent: str = "",
        user: str = "",
    ) -> None:
        self.client = client
        self.namespace = namespace or client.namespace
        self.agent = agent
        self.user = user

    def save(self, value: str, metadata: dict[str, Any] | None = None, agent: str | None = None) -> dict[str, Any]:
        return self.client.remember(
            value,
            namespace=self.namespace,
            agent=agent or self.agent,
            user=self.user,
            metadata=metadata,
        )

    def search(
        self,
        query: str,
        limit: int = 5,
        score_threshold: float = 0.0,
        filters: dict[str, Any] | None = None,
    ) -> list[dict[str, Any]]:
        hits = self.client.recall(
            query,
            namespace=self.namespace,
            agent=self.agent,
            user=self.user,
            filters=filters,
            min_score=score_threshold,
            limit=limit,
        )
        return [
            {
                "id": (h.get("memory") or {}).get("id", ""),
                "context": (h.get("memory") or {}).get("content", ""),
                "metadata": (h.get("memory") or {}).get("metadata") or {},
                "score": (h.get("score") or {}).get("final_score", 0.0),
            }
            for h in hits
        ]

    def reset(self, *, confirm_all: bool = False) -> dict[str, Any]:
        return self.client.delete_all(
            namespace=self.namespace,
            agent=self.agent,
            user=self.user,
            confirm_all=confirm_all,
            actor="crewai",
        )
