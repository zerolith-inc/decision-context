import inspect
import time
from collections.abc import Callable, Sequence
from datetime import UTC, datetime
from typing import Any

import httpx

from .adapters import Adapter
from .asgi import App, to_asgi
from .errors import ValidationError
from .hash import compute_input_hash
from .packer import Output, pack_state
from .providers import Provider, inline_provider
from .router import resolve_thresholds, route
from .runner import elapsed_ms, run_stage
from .schemas import validate_budget, validate_chunks, validate_questions
from .types import (
    ContextChunk,
    DecisionTrace,
    Obj,
    ProviderStat,
    ProviderWarning,
    Questions,
    RoutedAnswer,
    StateStats,
    Thresholds,
)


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
            raise ValidationError("invalid_re_evaluate")
        self.adapter = adapter
        self.providers = tuple(providers)
        self.escalate_providers = tuple(escalate_providers)
        self.escalate_on = set(escalate_on)
        self.re_evaluate = re_evaluate
        self.max_chars = validate_budget(max_chars)
        self.defaults = resolve_thresholds(thresholds)
        self.trace_sink = trace_sink
        self.include_raw_state_in_trace = include_raw_state_in_trace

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
        validate_questions(questions)
        for question in questions.values():
            resolve_thresholds(self.defaults, thresholds, question.get("thresholds"))
        if state_budget is not None and not isinstance(state_budget, dict):
            raise ValidationError("invalid_budget")
        if model is not None and not isinstance(model, str):
            raise ValidationError("invalid_model")
        limit = validate_budget((state_budget or {}).get("maxChars", self.max_chars))

        stage1_providers = self.providers
        if chunks is not None:
            validate_chunks(chunks)
            if chunks:
                stage1_providers += (inline_provider(chunks, name="request"),)

        outputs: list[Output] = []
        stats: list[ProviderStat] = []
        warnings: list[ProviderWarning] = []
        answers: dict[str, RoutedAnswer] = {}
        batch = questions
        timings: list[int] = []
        calibrated = True
        state = ""
        packed: StateStats = {
            "charCount": 0,
            "maxChars": limit,
            "includedChunks": [],
            "truncatedChunks": [],
            "droppedChunks": [],
        }
        result: Obj = {}

        for stage, providers in enumerate(
            (stage1_providers, self.escalate_providers), 1
        ):
            stage_start = time.monotonic()
            stage_outputs, stage_stats, stage_warnings = await run_stage(
                providers, input, stage
            )
            outputs.extend(stage_outputs)
            stats.extend(stage_stats)
            warnings.extend(stage_warnings)

            state, packed = pack_state(outputs, limit)
            try:
                result = await self.adapter.decide(state, batch, model)
            except httpx.TimeoutException as exc:
                raise TimeoutError(str(exc) or "model_timeout") from exc

            if stage == 1 or self.re_evaluate == "all" or len(batch) == len(questions):
                calibrated = bool(result["calibrated"])
            else:
                calibrated = calibrated and bool(result["calibrated"])

            answers.update(route(batch, result["answers"], self.defaults, thresholds))
            timings.append(elapsed_ms(stage_start))

            unresolved = {
                key: question
                for key, question in questions.items()
                if answers[key]["status"] in self.escalate_on
            }
            if not self.escalate_providers or not unresolved:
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
            "answers": {key: value["answer"] for key, value in answers.items()},
            "latencyMs": elapsed_ms(start),
            "stage1LatencyMs": timings[0],
            "stage2LatencyMs": timings[1] if len(timings) > 1 else None,
        }
        metadata: Obj = {
            "inputHash": trace["inputHash"],
            "escalated": trace["escalated"],
            "latencyMs": trace["latencyMs"],
            "stage1LatencyMs": trace["stage1LatencyMs"],
            "stage2LatencyMs": trace["stage2LatencyMs"],
            "stateStats": trace["stateStats"],
            "providerStats": trace["providerStats"],
            "warnings": warnings,
        }
        if self.trace_sink is not None:
            if self.include_raw_state_in_trace:
                trace["state"] = state
            pending = self.trace_sink(trace)
            if inspect.isawaitable(pending):
                await pending
        return {
            "model": result["model"],
            "calibrated": calibrated,
            "answers": answers,
            "metadata": metadata,
        }

    def to_asgi(self, path: str = "/v1/decisions") -> App:
        return to_asgi(self, path)


create_decisions = DecisionEngine
