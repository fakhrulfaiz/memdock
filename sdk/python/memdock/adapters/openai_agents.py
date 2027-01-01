"""Opt-in OpenAI Agents SDK toolset backed by memdock (zero extra dependencies)."""

from __future__ import annotations

from typing import Any, Callable

from ..client import Memdock


def memdock_agent_tools(
    client: Memdock,
    *,
    namespace: str | None = None,
    user: str = "",
    project: str = "",
    agent: str = "",
    run: str = "",
) -> list[Callable[..., Any]]:
    """Return plain, well-typed tool callables ready for OpenAI Agents SDK (@function_tool) or direct use."""
    ns = namespace or client.namespace

    def remember(content: str, categories: list[str] | None = None, importance: float = 0.7) -> dict[str, Any]:
        """Store a durable user preference, fact, or rule in memdock."""
        return client.remember(
            content,
            categories=categories,
            importance=importance,
            namespace=ns,
            user=user,
            project=project,
            agent=agent,
            run=run,
        )

    def recall(query: str, limit: int = 5, category: str = "") -> list[dict[str, Any]]:
        """Recall relevant memories from memdock for the current query."""
        return client.recall(
            query,
            namespace=ns,
            user=user,
            project=project,
            agent=agent,
            run=run,
            category=category,
            limit=limit,
        )

    def update_memory(memory_id: str, content: str) -> dict[str, Any]:
        """Update an existing memory by ID while preserving its audit history."""
        return client.update(memory_id, content=content, actor=agent or "openai-agents")

    def forget(memory_id: str) -> dict[str, Any]:
        """Soft-expire an obsolete memory by ID."""
        return client.forget(memory_id, actor=agent or "openai-agents")

    def block_get(label: str = "") -> list[dict[str, Any]]:
        """Read one pinned working block by label, or list all blocks in scope."""
        if label:
            return [client.get_block(label, namespace=ns, user=user, project=project, agent=agent, run=run)]
        return client.list_blocks(namespace=ns, user=user, project=project, agent=agent, run=run)

    def block_set(label: str, content: str) -> dict[str, Any]:
        """Create or update a pinned working block."""
        return client.set_block(label, content, namespace=ns, user=user, project=project, agent=agent, run=run)

    return [remember, recall, update_memory, forget, block_get, block_set]
