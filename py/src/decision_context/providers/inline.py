import json
from typing import Any

from ..types import ContextChunk, Obj
from .base import Provider, provider


def inline_provider(
    values: Obj | list[ContextChunk],
    *,
    name: str = "inline",
    priority: int = 0,
    timeout_ms: int = 1000,
    required: bool = False,
) -> Provider:
    @provider(name=name, priority=priority, timeout_ms=timeout_ms, required=required)
    async def fetch(_: Any) -> list[ContextChunk]:
        if isinstance(values, list):
            return values
        return [
            {
                "id": key,
                "content": value
                if isinstance(value, str)
                else json.dumps(value, sort_keys=True, ensure_ascii=False, indent=2),
            }
            for key, value in values.items()
        ]

    return fetch
