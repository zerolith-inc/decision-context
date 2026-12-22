import asyncio
import inspect
import time
from collections.abc import Callable, Sequence
from datetime import UTC, datetime
from typing import Any

import httpx

from .adapters import Adapter
from .asgi import App, handler
from .packer import Output, budget, pack_state
from .providers import Provider, inline_provider
from .replay import compute_input_hash
from .router import resolve, route
from .types import (
    ContextChunk,
    DecisionTrace,
    Obj,
    ProviderStat,
    ProviderWarning,
    Questions,
    RoutedAnswer,
    Thresholds,
    validate,
    validate_chunks,
)


def elapsed(start: float) -> int:
    return int((time.monotonic() - start) * 1000)


async def fetch(
    p: Provider, data: Any, stage: int
) -> tuple[Output, ProviderStat, ProviderWarning | None]:
    start = time.monotonic()
    config = p.config
    stat: ProviderStat = {
        "name": config.name,
        "stage": stage,
        "status": "ok",
        "chunkCount": 0,
        "latencyMs": 0,
    }
    warning: ProviderWarning | None = None
    try:
        chunks = await asyncio.wait_for(p.fetch(data), config.timeout_ms / 1000)
        validate_chunks(chunks)
    except Exception as exc:
        timeout = isinstance(exc, (TimeoutError, httpx.TimeoutException))
        if config.required:
            if timeout:
                raise TimeoutError("required_provider_timeout") from exc
            raise RuntimeError("required_provider_failed") from exc
        chunks = []
        code = "timeout" if timeout else "error"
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
    stat["latencyMs"] = elapsed(start)
    return (config, chunks), stat, warning


class DecisionEngine:
    def __init__(
        self,
        adapter: Adapter,
        *,
        providers: Sequence[Provider] = (),
        escalate_providers: Sequence[Provider] = (),
        escalate_on: Sequence[str] = ("uncertain", "refusal"),
        re_evaluate: str = "unresolved",
        max_chars: int = 24000,
        thresholds: Thresholds | None = None,
        trace_sink: Callable[[DecisionTrace], Any] | None = None,
        include_raw_state_in_trace: bool = False,
    ) -> None:
        if re_evaluate not in ("unresolved", "all"):
            raise ValueError("invalid_re_evaluate")
        self.adapter = adapter
        self.providers = tuple(providers)
        self.extra = tuple(escalate_providers)
        self.trigger = set(escalate_on)
        self.re_evaluate = re_evaluate
        self.max_chars = budget(max_chars)
        self.defaults = resolve(thresholds)
        self.sink = trace_sink
        self.include_state = include_raw_state_in_trace

    async def decide(
        self,
        questions: Questions,
        *,
        chunks: list[ContextChunk] | None = None,
        input: Any = None,
        model: str | None = None,
        thresholds: Thresholds | None = None,
        state_budget: dict[str, int] | None = None,
    ) -> Obj:
        start = time.monotonic()
        validate(questions)
        for q in questions.values():
            resolve(self.defaults, thresholds, q.get("thresholds"))
        if state_budget is not None and not isinstance(state_budget, dict):
            raise ValueError("invalid_budget")
        if model is not None and not isinstance(model, str):
            raise ValueError("invalid_model")
        limit = budget((state_budget or {}).get("maxChars", self.max_chars))
        initial = self.providers
        if chunks is not None:
            validate_chunks(chunks)
            if chunks:
                initial += (inline_provider(chunks, name="request"),)
        outputs: list[Output] = []
        stats: list[ProviderStat] = []
        warnings: list[ProviderWarning] = []
        answers: dict[str, RoutedAnswer] = {}
        batch = questions
        timings = []
        calibrated = True
        for stage, providers in enumerate((initial, self.extra), 1):
            stage_start = time.monotonic()
            tasks = [asyncio.create_task(fetch(p, input, stage)) for p in providers]
            try:
                results = await asyncio.gather(*tasks)
            except BaseException:
                for task in tasks:
                    task.cancel()
                await asyncio.gather(*tasks, return_exceptions=True)
                raise
            for output, stat, warning in results:
                outputs.append(output)
                stats.append(stat)
                if warning:
                    warnings.append(warning)
            state, packed = pack_state(outputs, limit)
            try:
                result = await self.adapter.decide(state, batch, model)
            except (TimeoutError, httpx.TimeoutException) as exc:
                raise TimeoutError("model_timeout") from exc
            except Exception as exc:
                raise RuntimeError("model_failed") from exc
            calibrated = calibrated and result["calibrated"]
            answers.update(route(batch, result["answers"], self.defaults, thresholds))
            timings.append(elapsed(stage_start))
            unresolved = {
                k: q
                for k, q in questions.items()
                if answers[k]["status"] in self.trigger
            }
            if not self.extra or not unresolved:
                break
            batch = questions if self.re_evaluate == "all" else unresolved
        trace: DecisionTrace = {
            "traceVersion": "0.1",
            "timestamp": datetime.now(UTC).isoformat(),
            "inputHash": compute_input_hash(state, questions),
            "model": result["model"],
            "calibrated": calibrated,
            "escalated": len(timings) > 1,
            "stateStats": packed,
            "providerStats": stats,
            "answers": {k: v["answer"] for k, v in answers.items()},
            "latencyMs": elapsed(start),
            "stage1LatencyMs": timings[0],
            "stage2LatencyMs": timings[1] if len(timings) > 1 else None,
        }
        metadata = {
            k: v
            for k, v in trace.items()
            if k not in {"traceVersion", "timestamp", "model", "calibrated", "answers"}
        }
        metadata["warnings"] = warnings
        if self.sink:
            if self.include_state:
                trace["state"] = state
            pending = self.sink(trace)
            if inspect.isawaitable(pending):
                await pending
        return {
            "model": result["model"],
            "calibrated": calibrated,
            "answers": answers,
            "metadata": metadata,
        }

    def to_asgi(self, path: str = "/v1/decisions") -> App:
        return handler(self, path)


create_decisions = DecisionEngine
