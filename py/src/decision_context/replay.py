from collections.abc import Iterable

from .router import resolve_thresholds, route_answer
from .types import DecisionTrace, Distribution, ReplayReport, Thresholds


def _empty_distribution() -> Distribution:
    return {
        "total": 0,
        "counts": {"accepted": 0, "rejected": 0, "uncertain": 0, "refusal": 0},
        "rates": {},
    }


def replay(traces: Iterable[DecisionTrace], thresholds: Thresholds) -> ReplayReport:
    resolved = resolve_thresholds(thresholds)
    total_traces = 0
    uncalibrated_traces = 0
    overall = _empty_distribution()
    by_question: dict[str, Distribution] = {}

    for trace in traces:
        total_traces += 1
        if not trace["calibrated"]:
            uncalibrated_traces += 1
        for key, answer in trace["answers"].items():
            status = route_answer(answer, resolved)["status"]
            for dist in (overall, by_question.setdefault(key, _empty_distribution())):
                dist["total"] += 1
                dist["counts"][status] += 1

    for dist in (overall, *by_question.values()):
        denom = dist["total"] or 1
        dist["rates"] = {key: count / denom for key, count in dist["counts"].items()}

    return {
        "thresholds": resolved,
        "totalTraces": total_traces,
        "uncalibratedTraces": uncalibrated_traces,
        "totalAnswers": overall["total"],
        "counts": overall["counts"],
        "rates": overall["rates"],
        "byQuestion": by_question,
    }
