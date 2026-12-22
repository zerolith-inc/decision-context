from .types import Questions, RawAnswer, RoutedAnswer, Thresholds


def resolve(*layers: Thresholds | None) -> Thresholds:
    result = {"accept": 0.8, "reject": 0.2}
    for layer in layers:
        if layer is None:
            continue
        if not isinstance(layer, dict):
            raise ValueError("invalid_thresholds")
        for key in result:
            v = layer.get(key)
            if v is not None:
                if type(v) not in (float, int) or not 0 <= v <= 1:
                    raise ValueError("invalid_thresholds")
                result[key] = v
        if result["reject"] > result["accept"]:
            raise ValueError("invalid_thresholds")
    return result


def routed(a: RawAnswer, t: Thresholds) -> RoutedAnswer:
    if a["type"] == "refusal":
        return {"status": "refusal", "thresholds": t, "answer": a}
    v = a["noul"] if a["type"] == "noul" else a["confidence"]
    return {
        "status": "accepted"
        if v >= t["accept"]
        else "rejected"
        if v <= t["reject"]
        else "uncertain",
        "thresholds": t,
        "answer": a,
    }


def route(
    questions: Questions,
    answers: dict[str, RawAnswer],
    defaults: Thresholds | None = None,
    request: Thresholds | None = None,
) -> dict[str, RoutedAnswer]:
    return {
        k: routed(answers[k], resolve(defaults, request, q.get("thresholds")))
        for k, q in questions.items()
    }
