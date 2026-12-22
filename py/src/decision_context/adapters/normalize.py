import math
import re
from typing import Any

from ..hash import replace_surrogates, wire_questions
from ..types import Obj, Questions, RawAnswer

_CONTROL_CHARS = re.compile(
    r"[\x00-\x08\x0b\x0c\x0e-\x1f\x7f-\x9f\ufdd0-\ufdef\ufffe\uffff]"
)


def sanitize_text(text: str) -> str:
    return _CONTROL_CHARS.sub(" ", replace_surrogates(text))


def sanitize_request(state: str, questions: Questions) -> tuple[str, Questions]:
    wire = wire_questions(questions)
    for question in wire.values():
        if question["instructions"]:
            question["instructions"] = sanitize_text(question["instructions"])
        criteria = question["criteria"]
        if isinstance(criteria, list):
            question["criteria"] = [sanitize_text(item) for item in criteria]
        elif isinstance(criteria, dict):
            question["criteria"] = {
                key: sanitize_text(val) if val else val for key, val in criteria.items()
            }
    return sanitize_text(state), wire


def normalize_probability(value: Any, *, clamp: bool = False) -> float:
    if type(value) not in (int, float):
        raise ValueError("invalid_probability")
    try:
        numeric = float(value)
    except OverflowError as exc:
        raise ValueError("invalid_probability") from exc
    if not math.isfinite(numeric):
        raise ValueError("invalid_probability")
    if not clamp and not 0.0 <= numeric <= 1.0:
        raise ValueError("invalid_probability")
    return max(0.0, min(1.0, numeric))


def normalize_answer(answer: Obj, question: Obj, *, system_one: bool) -> RawAnswer:
    refusal = answer.get("refusal")
    if answer.get("type") == "refusal" or refusal:
        reason = answer.get("reason") or (refusal if isinstance(refusal, str) else None)
        if reason:
            return {"type": "refusal", "reason": reason}
        return {"type": "refusal"}

    kind = question["type"]
    if answer.get("type", kind) != kind:
        raise ValueError("unexpected_answer_type")
    if kind == "noul":
        return {
            "type": "noul",
            "noul": normalize_probability(answer["noul"], clamp=system_one),
        }

    scores = answer.get("probabilities")
    if scores is None and system_one:
        scores = answer.get("scores")
    if not isinstance(scores, dict) or not scores:
        raise ValueError("invalid_probabilities")

    criteria = question["criteria"]
    if kind == "choice":
        if not scores.keys() <= criteria.keys():
            raise ValueError("invalid_choice_probabilities")
    elif not scores.keys() <= {str(i) for i in range(len(criteria))}:
        if not system_one:
            raise ValueError("invalid_score_probabilities")
        labels = {label: str(i) for i, label in enumerate(criteria)}
        scores = {labels[key]: value for key, value in scores.items()}

    probs = {key: normalize_probability(val) for key, val in scores.items()}
    if not system_one or answer.get("confidence") is not None:
        confidence = normalize_probability(answer["confidence"])
    else:
        confidence = max(probs.values())

    if kind == "choice":
        if answer["choice"] not in criteria:
            raise ValueError("invalid_choice")
        return {
            "type": "choice",
            "choice": answer["choice"],
            "confidence": confidence,
            "probabilities": probs,
        }

    value = answer["score"]
    if type(value) not in (int, float) or not 0 <= value <= len(criteria) - 1:
        raise ValueError("invalid_score")
    return {
        "type": "score",
        "score": value,
        "confidence": confidence,
        "probabilities": probs,
    }


def _first_int(mapping: Obj, keys: tuple[str, ...]) -> int | None:
    for key in keys:
        value = mapping.get(key)
        if type(value) is int:
            return value
    return None


def normalize_usage(data: Obj) -> dict[str, int] | None:
    raw = data.get("usage")
    if not isinstance(raw, dict):
        return None
    usage: dict[str, int] = {}
    input_tokens = _first_int(raw, ("inputTokens", "input_tokens", "prompt_tokens"))
    if input_tokens is not None:
        usage["inputTokens"] = input_tokens
    output_tokens = _first_int(
        raw, ("outputTokens", "output_tokens", "completion_tokens")
    )
    if output_tokens is not None:
        usage["outputTokens"] = output_tokens
    return usage or None
