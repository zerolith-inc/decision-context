import asyncio
import time
from collections.abc import Sequence
from typing import Any

import httpx

from .packer import Output
from .providers import Provider
from .schemas import validate_chunks
from .types import ProviderStat, ProviderWarning


def elapsed_ms(start: float) -> int:
    return int((time.monotonic() - start) * 1000)


async def fetch_provider(
    provider: Provider,
    data: Any,
    stage: int,
) -> tuple[Output, ProviderStat, ProviderWarning | None]:
    start = time.monotonic()
    config = provider.config
    stat: ProviderStat = {
        "name": config.name,
        "stage": stage,
        "status": "ok",
        "chunkCount": 0,
        "latencyMs": 0,
    }
    warning: ProviderWarning | None = None
    try:
        chunks = await asyncio.wait_for(provider.fetch(data), config.timeout_ms / 1000)
        validate_chunks(chunks)
    except Exception as exc:
        is_timeout = isinstance(exc, (TimeoutError, httpx.TimeoutException))
        if config.required:
            if is_timeout:
                raise TimeoutError("required_provider_timeout") from exc
            raise RuntimeError("required_provider_failed") from exc
        chunks = []
        code = "timeout" if is_timeout else "error"
        message = str(exc) or code
        stat["status"] = code
        stat["error"] = message
        warning = {
            "provider": config.name,
            "stage": stage,
            "code": code,
            "message": message,
        }
    stat["chunkCount"] = len(chunks)
    stat["latencyMs"] = elapsed_ms(start)
    return (config, chunks), stat, warning


async def run_stage(
    providers: Sequence[Provider],
    data: Any,
    stage: int,
) -> tuple[list[Output], list[ProviderStat], list[ProviderWarning]]:
    tasks = [asyncio.create_task(fetch_provider(p, data, stage)) for p in providers]
    try:
        results = await asyncio.gather(*tasks)
    except BaseException:
        for task in tasks:
            task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        raise
    outputs: list[Output] = []
    stats: list[ProviderStat] = []
    warnings: list[ProviderWarning] = []
    for output, stat, warning in results:
        outputs.append(output)
        stats.append(stat)
        if warning is not None:
            warnings.append(warning)
    return outputs, stats, warnings
