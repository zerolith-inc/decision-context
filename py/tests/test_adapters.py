import asyncio
import json
from typing import Any

import httpx
import pytest

import decision_context as dc

questions = {
    "q": dc.noul("ok?", thresholds={"accept": 0.9}),
    "c": dc.choice({"a": "", "b": None}),
    "s": dc.score(["low", "high"]),
}


@pytest.mark.parametrize(
    "kind",
    ["typesafe", "cloudflare", "vercel", "openrouter", "orcarouter", "openai_compat"],
)
async def test_models(kind: str) -> None:
    attempts = 0

    def reply(r: httpx.Request) -> httpx.Response:
        nonlocal attempts
        attempts += 1
        if attempts == 1:
            return httpx.Response(429, headers={"Retry-After": "0"})
        data = json.loads(r.content)
        assert "thresholds" not in str(data)
        answers = {
            "q": {"noul": 1 if kind == "openai_compat" else 1.5},
            "c": {"choice": "a", "scores": {"a": 0.9, "b": 0.1}},
            "s": {"score": 0.7, "probabilities": {"low": 0.3, "high": 0.7}},
        }
        if kind == "openai_compat":
            assert data["response_format"]["json_schema"]["strict"]
            assert r.url.path == "/v1/chat/completions"
            return httpx.Response(
                200,
                json={
                    "choices": [
                        {
                            "message": {
                                "content": "```json\n"
                                + json.dumps({"answers": answers})
                                + "\n```"
                            }
                        }
                    ],
                    "calibrated": True,
                },
            )
        assert data["state"].endswith("A B")
        if kind == "cloudflare":
            assert r.url.path.endswith("/accounts/id/ai/run/@cf/typesafe/jev")
            return httpx.Response(
                200, json={"success": True, "result": {"answers": answers}}
            )
        assert r.url.path.endswith("/v1/systemone")
        return httpx.Response(200, json={"answers": answers})

    opts: dict[str, Any] = {"account_id": "id"} if kind == "cloudflare" else {}
    a = getattr(dc, kind + "_adapter")(
        api_key="key", transport=httpx.MockTransport(reply), **opts
    )
    result = await dc.create_decisions(
        a, providers=[dc.inline_provider({"a": "A\x00B"})]
    ).decide(questions)
    assert result["calibrated"] is (kind != "openai_compat")
    assert attempts == 2
    assert result["answers"]["q"]["answer"]["noul"] == 1
    assert result["answers"]["c"]["answer"]["confidence"] == 0.9
    assert result["answers"]["s"]["answer"]["probabilities"] == {"0": 0.3, "1": 0.7}


async def test_timeout_cancel() -> None:
    started = asyncio.Event()

    async def wait(_: httpx.Request) -> httpx.Response:
        started.set()
        await asyncio.Event().wait()
        raise AssertionError

    def make(ms: int) -> dc.DecisionEngine:
        return dc.create_decisions(
            dc.typesafe_adapter(
                api_key="k",
                transport=httpx.MockTransport(wait),
                timeout_ms=ms,
                max_retries=0,
            )
        )

    with pytest.raises(TimeoutError):
        await make(5).decide(questions)
    started.clear()
    task = asyncio.create_task(make(5000).decide(questions))
    await started.wait()
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await task


@pytest.mark.parametrize("compat", [True, False])
async def test_refusal(compat: bool) -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            json={"choices": [{"message": {"refusal": "blocked"}}]}
            if compat
            else {"answers": {k: {"refusal": True} for k in questions}},
        )

    a = (dc.openai_compat_adapter if compat else dc.typesafe_adapter)(
        api_key="k", transport=httpx.MockTransport(reply)
    )
    r = await dc.create_decisions(a).decide(questions)
    assert all(v["status"] == "refusal" for v in r["answers"].values())


async def test_missing_answer_and_nonretryable_status() -> None:
    seen: list[str] = []

    def reply(r: httpx.Request) -> httpx.Response:
        seen.append(r.url.path)
        if len(seen) == 1:
            return httpx.Response(422)
        return httpx.Response(200, json={"answers": {}})

    async with httpx.AsyncClient(transport=httpx.MockTransport(reply)) as client:
        a = dc.typesafe_adapter(
            api_key="key", client=client, base_url="https://example.org/v1/systemone/"
        )
        with pytest.raises(httpx.HTTPStatusError):
            await a.decide("", questions)
        with pytest.raises(RuntimeError, match="adapter_protocol_error"):
            await a.decide("", questions)
        assert seen == ["/v1/systemone"] * 2
        assert not client.is_closed


async def test_cancel_backoff() -> None:
    started = asyncio.Event()

    def reply(_: httpx.Request) -> httpx.Response:
        started.set()
        return httpx.Response(429, headers={"retry-after-ms": "60000"})

    adapter = dc.typesafe_adapter(api_key="key", transport=httpx.MockTransport(reply))
    task = asyncio.create_task(adapter.decide("", questions))
    await started.wait()
    task.cancel()
    with pytest.raises(asyncio.CancelledError):
        await asyncio.wait_for(task, 1)


@pytest.mark.parametrize(
    "batch",
    [
        {},
        {str(i): dc.noul("x") for i in range(101)},
        {"": dc.noul("x")},
        {"q": {"type": "bad"}},
        {"q": {"type": "noul", "criteria": {"true": "ok", "other": "bad"}}},
    ],
)
async def test_direct_validation(batch: dict[str, Any]) -> None:
    async def fail(_: dict[str, Any]) -> dict[str, Any]:
        pytest.fail("callback invoked")

    def post(_: httpx.Request) -> httpx.Response:
        pytest.fail("model invoked")

    for adapter in (
        dc.define_adapter(fail),
        dc.typesafe_adapter(api_key="k", transport=httpx.MockTransport(post)),
    ):
        with pytest.raises(ValueError):
            await adapter.decide("", batch)


async def test_custom_wire_and_missing_answer() -> None:
    @dc.define_adapter
    async def model(req: dict[str, Any]) -> dict[str, Any]:
        assert req["state"] == "a �"
        assert req["questions"] == {"q": dc.score(["a ", "b�"], "x �")}
        return {"model": "m", "calibrated": True, "answers": {}}

    with pytest.raises(RuntimeError, match="adapter_protocol_error"):
        await model.decide(
            "a\x00\ud800",
            {
                "q": dc.score(
                    ["a\x01", "b\udfff"], "x\x02\ud800", thresholds={"accept": 0.8}
                )
            },
        )


@pytest.mark.parametrize("keys", [("0", "1"), ("1", "2"), ("1", "2", "bad"), ("1",)])
async def test_numeric_score(keys: tuple[str, ...]) -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        probabilities = dict(zip(keys, [0.9, 0.1, 0.3], strict=False))
        return httpx.Response(
            200, json={"answers": {"q": {"score": 1, "probabilities": probabilities}}}
        )

    model = dc.typesafe_adapter(api_key="k", transport=httpx.MockTransport(reply))
    result = model.decide("", {"q": dc.score(["1", "2"])})
    if "bad" in keys:
        with pytest.raises(RuntimeError, match="adapter_protocol_error"):
            await result
    else:
        answer = (await result)["answers"]["q"]
        assert answer["probabilities"] == (
            {"0": 0.9, "1": 0.1} if len(keys) == 2 else {"1": 0.9}
        )
        assert answer["confidence"] == 0.9


@pytest.mark.parametrize("selected,extra", [("bad", {}), ("a", {"bad": 0.9})])
async def test_undeclared_choice(selected: str, extra: dict[str, float]) -> None:
    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        return {
            "model": "m",
            "calibrated": True,
            "answers": {
                "q": {
                    "choice": selected,
                    "confidence": 0.2,
                    "probabilities": {"a": 0.1, "b": 0.2, **extra},
                }
            },
        }

    with pytest.raises(RuntimeError, match="adapter_protocol_error"):
        await model.decide("", {"q": questions["c"]})


async def test_custom_retry(monkeypatch: pytest.MonkeyPatch) -> None:
    waits: list[float] = []

    async def sleep(seconds: float) -> None:
        waits.append(seconds)

    monkeypatch.setattr(asyncio, "sleep", sleep)
    calls = 0

    async def model(_: dict[str, Any]) -> dict[str, Any]:
        nonlocal calls
        calls += 1
        if calls == 1:
            raise dc.AdapterError(status_code=429, retry_after_ms=50)
        if calls == 2:
            httpx.Response(
                429,
                request=httpx.Request("GET", "https://test"),
                headers={"Retry-After": "2"},
            ).raise_for_status()
        return {"model": "m", "calibrated": True, "answers": {"q": {"noul": 1}}}

    await dc.define_adapter(model).decide("", {"q": questions["q"]})
    assert waits == [0.05, 2]
    calls = 0
    with pytest.raises(dc.AdapterError):
        await dc.define_adapter(model, max_retries=0).decide("", {"q": questions["q"]})
    assert calls == 1


async def test_custom_retry_limit(monkeypatch: pytest.MonkeyPatch) -> None:
    waits: list[float] = []
    calls = 0

    async def sleep(seconds: float) -> None:
        waits.append(seconds)

    async def model(_: dict[str, Any]) -> dict[str, Any]:
        nonlocal calls
        calls += 1
        raise dc.AdapterError(status_code=429, retry_after_ms=60001)

    monkeypatch.setattr(asyncio, "sleep", sleep)
    adapter = dc.define_adapter(model, backoff_max_ms=750, backoff_jitter=0)
    with pytest.raises(dc.AdapterError):
        await adapter.decide("", {"q": questions["q"]})
    assert calls == 3
    assert waits == [0.5, 0.75]


@pytest.mark.parametrize("source", ["custom", "typesafe", "openai_compat"])
@pytest.mark.parametrize(
    "key,answer",
    [
        ("q", {"noul": -0.1}),
        ("q", {"noul": float("nan")}),
        ("c", {"choice": "a", "probabilities": {"a": 1.1, "b": 0}}),
        ("c", {"choice": "a", "probabilities": {"a": 1, "b": 0}, "confidence": -0.1}),
        ("c", {"choice": "a", "probabilities": {}}),
        ("c", {"choice": "x", "probabilities": {"a": 1}}),
        ("c", {"choice": "a", "probabilities": {"x": 1}}),
        ("s", {"score": -0.1, "probabilities": {"0": 1}}),
        ("s", {"score": 1.1, "probabilities": {"1": 1}}),
        ("s", {"score": 1, "probabilities": {"1": -0.1}}),
        ("s", {"score": 1, "probabilities": {"1": 1}, "confidence": 1.1}),
        ("s", {"score": 1, "probabilities": {"1": float("inf")}}),
        ("s", {"score": 1, "probabilities": {"2": 1}}),
        ("s", {"score": 1, "probabilities": {}}),
    ],
)
async def test_answer_bounds(source: str, key: str, answer: dict[str, Any]) -> None:
    payload = {
        "model": "m",
        "calibrated": True,
        "answers": {key: {"type": questions[key]["type"], "confidence": 1, **answer}},
    }

    async def custom(_: dict[str, Any]) -> dict[str, Any]:
        return payload

    def reply(_: httpx.Request) -> httpx.Response:
        content = json.dumps(payload)
        if source == "openai_compat":
            return httpx.Response(
                200, json={"choices": [{"message": {"content": content}}]}
            )
        return httpx.Response(200, content=content)

    adapter = (
        dc.define_adapter(custom)
        if source == "custom"
        else getattr(dc, source + "_adapter")(
            api_key="k", transport=httpx.MockTransport(reply)
        )
    )
    result = adapter.decide("", {key: questions[key]})
    if source == "typesafe" and answer.get("noul") == -0.1:
        assert (await result)["answers"][key]["noul"] == 0
    else:
        with pytest.raises(dc.AdapterProtocolError, match="adapter_protocol_error"):
            await result


async def test_sparse_choice() -> None:
    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        return {
            "model": "m",
            "calibrated": True,
            "answers": {
                "c": {"choice": "a", "probabilities": {"b": 0.2}, "confidence": 0.8}
            },
        }

    assert (await model.decide("", {"c": questions["c"]}))["answers"]["c"][
        "choice"
    ] == "a"


@pytest.mark.parametrize(
    "fields",
    [
        {"probabilities": {"low": 1}, "confidence": 1},
        {"probabilities": {"0": 1}},
        {"scores": {"0": 1}, "confidence": 1},
    ],
)
async def test_custom_score_requires_normalized_fields(fields: dict[str, Any]) -> None:
    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        return {
            "model": "m",
            "calibrated": True,
            "answers": {"s": {"type": "score", "score": 0, **fields}},
        }

    with pytest.raises(dc.AdapterProtocolError):
        await model.decide("", {"s": questions["s"]})


async def test_retry_keeps_injected_transport_open() -> None:
    class StrictTransport(httpx.AsyncBaseTransport):
        def __init__(self) -> None:
            self.closed = False
            self.calls = 0

        async def handle_async_request(self, request: httpx.Request) -> httpx.Response:
            if self.closed:
                raise RuntimeError("transport is closed")
            self.calls += 1
            if self.calls == 1:
                return httpx.Response(429, headers={"retry-after-ms": "0"})
            return httpx.Response(
                200,
                json={
                    "model": "jev-latest",
                    "answers": {"q": {"type": "noul", "noul": 0.9}},
                },
            )

        async def aclose(self) -> None:
            self.closed = True

    transport = StrictTransport()
    adapter = dc.typesafe_adapter(api_key="k", transport=transport)
    out = await adapter.decide("ctx", {"q": questions["q"]})
    assert out["answers"]["q"]["noul"] == 0.9
    assert transport.calls == 2
    assert transport.closed


async def test_null_probabilities_falls_back_to_scores() -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            json={
                "model": "jev-latest",
                "answers": {
                    "c": {
                        "type": "choice",
                        "choice": "a",
                        "probabilities": None,
                        "scores": {"a": 0.85, "b": 0.15},
                    }
                },
            },
        )

    adapter = dc.typesafe_adapter(api_key="k", transport=httpx.MockTransport(reply))
    out = await adapter.decide("ctx", {"c": questions["c"]})
    assert out["answers"]["c"]["probabilities"] == {"a": 0.85, "b": 0.15}
    assert out["answers"]["c"]["confidence"] == 0.85


async def test_custom_adapter_mutating_questions_still_enforces_missing_answer() -> (
    None
):
    @dc.define_adapter
    async def model(req: dict[str, Any]) -> dict[str, Any]:
        req["questions"].clear()
        return {"model": "m", "calibrated": True, "answers": {}}

    with pytest.raises(dc.AdapterProtocolError):
        await model.decide("ctx", {"q": questions["q"]})
