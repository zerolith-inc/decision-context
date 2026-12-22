import hashlib
import json
from collections.abc import Iterable

from .router import resolve, routed
from .types import (
    DecisionTrace,
    Distribution,
    Questions,
    ReplayReport,
    Thresholds,
    canonical,
    replace_surrogates,
)


def compute_input_hash(state: str, questions: Questions) -> str:
    data = json.dumps(
        {"state": state, "questions": canonical(questions)},
        sort_keys=True,
        separators=(",", ":"),
        ensure_ascii=False,
    )
    return hashlib.sha256(replace_surrogates(data).encode()).hexdigest()


def distribution() -> Distribution:
    return {
        "total": 0,
        "counts": {"accepted": 0, "rejected": 0, "uncertain": 0, "refusal": 0},
        "rates": {},
    }


def replay(traces: Iterable[DecisionTrace], thresholds: Thresholds) -> ReplayReport:
    t = resolve(thresholds)
    total = uncalibrated = 0
    overall = distribution()
    by: dict[str, Distribution] = {}
    for trace in traces:
        total += 1
        uncalibrated += not trace["calibrated"]
        for k, a in trace["answers"].items():
            status = routed(a, t)["status"]
            for d in (overall, by.setdefault(k, distribution())):
                d["total"] += 1
                d["counts"][status] += 1
    for d in (overall, *by.values()):
        d["rates"] = {k: v / (d["total"] or 1) for k, v in d["counts"].items()}
    return {
        "thresholds": t,
        "totalTraces": total,
        "uncalibratedTraces": uncalibrated,
        "totalAnswers": overall["total"],
        "counts": overall["counts"],
        "rates": overall["rates"],
        "byQuestion": by,
    }
