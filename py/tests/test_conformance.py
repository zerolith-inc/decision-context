import json
from contextlib import nullcontext
from pathlib import Path
from typing import Any

import pytest

import decision_context as dc

Case = dict[str, Any]


def cases(name: str, key: str = "cases") -> pytest.MarkDecorator:
    data = json.loads(
        (
            Path(__file__).parents[2] / "spec" / "conformance" / (name + ".json")
        ).read_text()
    )[key]
    return pytest.mark.parametrize("c", data, ids=[v["name"] for v in data])


def check(c: Case) -> Any:
    return (
        pytest.raises((ValueError, RuntimeError), match=c["expectedError"])
        if "expectedError" in c
        else nullcontext()
    )


@cases("state_packing")
def test_pack(c: Case) -> None:
    with check(c):
        state, stats = dc.pack_state(
            [
                (dc.ProviderConfig(p["name"], p["priority"]), p["chunks"])
                for p in c["providers"]
            ],
            c["maxChars"],
        )
        assert {"state": state, **stats} == {**c["expected"], "maxChars": c["maxChars"]}


@cases("routing")
def test_route(c: Case) -> None:
    with check(c):
        result = dc.route(
            c["questions"],
            c["rawAnswers"],
            c["defaultThresholds"],
            c["requestThresholds"],
        )
        assert result == c["expected"]


@cases("replay", "hashCases")
def test_hash(c: Case) -> None:
    assert dc.compute_input_hash(c["state"], c["questions"]) == c["expectedInputHash"]


@cases("replay", "replayCases")
def test_replay(c: Case) -> None:
    with check(c):
        result = dc.replay(c["traces"], c["thresholds"])
        assert result == c["expected"]


def source(p: Case) -> dc.Provider:
    @dc.provider(name=p["name"], priority=p["priority"], required=p["required"])
    async def fetch(_: Any) -> list[dc.ContextChunk]:
        if p["behavior"] == "error":
            raise RuntimeError()
        if p["behavior"] == "timeout":
            raise TimeoutError()
        return list(p["chunks"])

    return fetch


@cases("escalation")
async def test_escalation(c: Case) -> None:
    calls: list[Case] = []
    traces: list[dc.DecisionTrace] = []

    @dc.define_adapter
    async def model(req: Case) -> Case:
        calls.append(req)
        return {
            "model": "mock",
            "calibrated": True,
            "answers": c[f"stage{len(calls)}ModelAnswers"],
        }

    engine = dc.create_decisions(
        model,
        providers=list(map(source, c["stage1Providers"])),
        escalate_providers=list(map(source, c["escalateProviders"])),
        thresholds=c["defaultThresholds"],
        max_chars=c["maxChars"],
        escalate_on=c["escalateOn"],
        re_evaluate=c["reEvaluate"],
        trace_sink=traces.append,
    )
    with check(c):
        result = await engine.decide(c["questions"])
        e = c["expected"]
        m = result["metadata"]
        assert result["answers"] == e["answers"]
        assert m["stateStats"] == e["stateStats"]
        assert m["escalated"] == e["escalated"]
        assert (m["stage2LatencyMs"] is not None) == e["escalated"]
        assert [w["provider"] for w in m["warnings"]] == e["warningProviders"]
        assert [x["state"] for x in calls] == [
            s for s in (e["stage1State"], e["stage2State"]) if s is not None
        ]
        assert sorted(calls[1]["questions"] if len(calls) > 1 else []) == sorted(
            e["stage2EvaluatedQuestions"]
        )
        assert "state" not in traces[0]
        assert traces[0]["inputHash"] == dc.compute_input_hash(
            calls[-1]["state"], c["questions"]
        )


async def test_final_thresholds() -> None:
    @dc.define_adapter
    async def model(_: Case) -> Case:
        return {"model": "m", "calibrated": True, "answers": {"q": {"noul": 0.9}}}

    engine = dc.create_decisions(model, thresholds={"accept": 0.8, "reject": 0.2})
    batch = {"q": dc.noul("ok", thresholds={"accept": 0.9})}
    result = await engine.decide(batch, thresholds={"reject": 0.85})
    assert result["answers"]["q"]["thresholds"] == {"accept": 0.9, "reject": 0.85}
    with pytest.raises(ValueError, match="invalid_thresholds"):
        await engine.decide(
            {**batch, "other": dc.noul("ok")}, thresholds={"reject": 0.85}
        )


def test_hash_surrogates() -> None:
    assert dc.compute_input_hash(
        "\ud800", {"q": dc.noul("\udfff")}
    ) == dc.compute_input_hash("�", {"q": dc.noul("�")})
