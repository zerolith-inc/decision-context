from collections.abc import Awaitable, Callable
from dataclasses import dataclass
from typing import Any

from ..types import ContextChunk, ProviderConfig

Fetch = Callable[[Any], Awaitable[list[ContextChunk]]]


@dataclass(frozen=True)
class Provider:
    config: ProviderConfig
    fetch: Fetch


def provider(
    *,
    name: str,
    priority: int = 0,
    timeout_ms: int = 5000,
    required: bool = False,
) -> Callable[[Fetch], Provider]:
    config = ProviderConfig(name, priority, timeout_ms, required)
    return lambda fn: Provider(config, fn)
