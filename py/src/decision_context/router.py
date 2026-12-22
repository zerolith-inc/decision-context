from typing import Literal

from .errors import ValidationError
from .schemas import validate_thresholds
from .types import Questions, RawAnswer, RoutedAnswer, Thresholds

DEFAULT_THRESHOLDS: Thresholds = {"accept": 0.8, "reject": 0.2}


def resolve_thresholds(*layers: Thresholds | None) -> Thresholds:
    result: Thresholds = dict(DEFAULT_THRESHOLDS)
    for layer in layers:
        if layer is None:
            continue
        validated = validate_thresholds(layer)
        result.update(validated)
    if result["reject"] > result["accept"]:
        raise ValidationError("invalid_thresholds")
    return result


def route_answer(answer: RawAnswer, thresholds: Thresholds) -> RoutedAnswer:
    if answer["type"] == "refusal":
        return {"status": "refusal", "thresholds": thresholds, "answer": answer}
    value = answer["noul"] if answer["type"] == "noul" else answer["confidence"]
    status: Literal["accepted", "rejected", "uncertain"]
    if value >= thresholds["accept"]:
        status = "accepted"
    elif value <= thresholds["reject"]:
        status = "rejected"
    else:
        status = "uncertain"
    return {"status": status, "thresholds": thresholds, "answer": answer}


def route(
    questions: Questions,
    answers: dict[str, RawAnswer],
    defaults: Thresholds | None = None,
    request: Thresholds | None = None,
) -> dict[str, RoutedAnswer]:
    return {
        key: route_answer(
            answers[key], resolve_thresholds(defaults, request, q.get("thresholds"))
        )
        for key, q in questions.items()
    }
