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
    ["typesafe", "cloudflare", "vercel", "openrouter", "orcarouter"],
)
async def test_builtin_adapters(kind: str) -> None:
    attempts = 0

    def reply(r: httpx.Request) -> httpx.Response:
        nonlocal attempts
        attempts += 1
        if attempts == 1:
            return httpx.Response(429, headers={"Retry-After": "0"})
        data = json.loads(r.content)
        assert "thresholds" not in str(data)
        assert data["state"].endswith("A B")
        answers = {
            "q": {"noul": 1.5},
            "c": {"choice": "a", "scores": {"a": 0.9, "b": 0.1}},
            "s": {"score": 0.7, "probabilities": {"low": 0.3, "high": 0.7}},
        }
        if kind == "cloudflare":
            assert r.url.path.endswith("/accounts/id/ai/run/@cf/typesafe/jev")
            assert "model" not in data
            return httpx.Response(
                200, json={"success": True, "result": {"answers": answers}}
            )
        assert r.url.path.endswith("/v1/systemone")
        return httpx.Response(200, json={"answers": answers})

    opts: dict[str, Any] = {"account_id": "id"} if kind == "cloudflare" else {}
    adapter = getattr(dc, kind + "_adapter")(
        api_key="key", transport=httpx.MockTransport(reply), **opts
    )
    result = await dc.create_decisions(
        adapter, providers=[dc.inline_provider({"a": "A\x00B"})]
    ).decide(questions)
    assert result["calibrated"] is True
    assert attempts == 2
    assert result["answers"]["q"]["answer"]["noul"] == 1
    assert result["answers"]["c"]["answer"]["confidence"] == 0.9
    assert result["answers"]["s"]["answer"]["probabilities"] == {"0": 0.3, "1": 0.7}


async def test_upstream_error_body_extraction() -> None:
    cases: list[tuple[int, bytes, dict[str, str], str]] = [
        (
            400,
            json.dumps({"error": {"message": "bad prompt"}}).encode(),
            {},
            "HTTP 400: bad prompt",
        ),
        (
            403,
            json.dumps({"errors": [{"message": "forbidden key"}]}).encode(),
            {},
            "HTTP 403: forbidden key",
        ),
        (
            404,
            json.dumps({"message": "model missing"}).encode(),
            {},
            "HTTP 404: model missing",
        ),
        (
            422,
            json.dumps({"detail": "invalid schema"}).encode(),
            {},
            "HTTP 422: invalid schema",
        ),
        (500, b"  gateway boom  ", {}, "HTTP 500: gateway boom"),
        (502, b"", {}, "HTTP 502"),
        (429, b"slow down", {"retry-after-ms": "250"}, "HTTP 429: slow down"),
    ]
    for status, content, headers, expected in cases:

        def reply(
            _: httpx.Request,
            s: int = status,
            c: bytes = content,
            h: dict[str, str] = headers,
        ) -> httpx.Response:
            return httpx.Response(s, content=c, headers=h)

        adapter = dc.typesafe_adapter(
            api_key="k",
            transport=httpx.MockTransport(reply),
            max_retries=0,
        )
        with pytest.raises(dc.AdapterError) as exc_info:
            await adapter.decide("ctx", {"q": questions["q"]})
        err = exc_info.value
        assert err.status_code == status
        assert str(err) == expected
        assert err.body == content.decode("utf-8")
        if status == 429:
            assert err.retry_after_ms == 250.0


async def test_upstream_error_body_truncated_utf8_safe() -> None:
    # 4095 ASCII bytes + 3-byte UTF-8 char straddles the 4096-byte boundary.
    raw = (b"a" * 4095) + "あ".encode()

    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(500, content=raw)

    adapter = dc.typesafe_adapter(
        api_key="k", transport=httpx.MockTransport(reply), max_retries=0
    )
    with pytest.raises(dc.AdapterError) as exc_info:
        await adapter.decide("ctx", {"q": questions["q"]})
    assert exc_info.value.status_code == 500
    assert len(exc_info.value.body) == 4096
    assert exc_info.value.body.startswith("a" * 4095)
    assert exc_info.value.body.endswith("\ufffd")


async def test_cloudflare_success_false_and_account_escaping() -> None:
    seen_path = ""

    def reply(r: httpx.Request) -> httpx.Response:
        nonlocal seen_path
        seen_path = r.url.raw_path.decode("ascii")
        return httpx.Response(
            200,
            json={
                "success": False,
                "errors": [{"message": "bad token"}, {"message": "rate limited"}],
            },
        )

    adapter = dc.cloudflare_adapter(
        api_key="k",
        account_id="acct/with spaces?",
        transport=httpx.MockTransport(reply),
        max_retries=0,
    )
    with pytest.raises(dc.AdapterError) as exc_info:
        await adapter.decide("ctx", {"q": questions["q"]})
    assert not isinstance(exc_info.value, dc.AdapterProtocolError)
    assert str(exc_info.value) == "bad token; rate limited"
    assert exc_info.value.status_code == 200
    assert "/accounts/acct%2Fwith%20spaces%3F/ai/run/@cf/typesafe/jev" in seen_path


def test_api_key_and_account_id_requirements(monkeypatch: pytest.MonkeyPatch) -> None:
    for var in (
        "TYPESAFE_API_KEY",
        "TYPESAFE_BASE_URL",
        "CLOUDFLARE_API_TOKEN",
        "CLOUDFLARE_ACCOUNT_ID",
        "OPENROUTER_API_KEY",
        "ORCAROUTER_API_KEY",
        "AI_GATEWAY_API_KEY",
        "VERCEL_AI_GATEWAY_API_KEY",
    ):
        monkeypatch.delenv(var, raising=False)

    with pytest.raises(dc.ValidationError, match="missing_api_key"):
        dc.typesafe_adapter()
    with pytest.raises(dc.ValidationError, match="missing_account_id"):
        dc.cloudflare_adapter(api_key="k")
    with pytest.raises(dc.ValidationError, match="missing_account_id"):
        dc.cloudflare_adapter(api_key="k", account_id="   ")
    with pytest.raises(dc.ValidationError, match="missing_api_key"):
        dc.cloudflare_adapter(account_id="acct")

    # Custom base_url allows omitted/empty api_key without Authorization header.
    adapter = dc.typesafe_adapter(base_url="http://localhost:8080")
    assert adapter is not None
    cf_custom = dc.cloudflare_adapter(
        account_id="acct", base_url="http://localhost:8080"
    )
    assert cf_custom is not None


async def test_custom_base_url_omits_auth_header() -> None:
    seen_headers: list[httpx.Headers] = []

    def reply(r: httpx.Request) -> httpx.Response:
        seen_headers.append(r.headers)
        return httpx.Response(200, json={"answers": {"q": {"noul": 0.8}}})

    adapter = dc.typesafe_adapter(
        base_url="http://localhost:8080",
        api_key="",
        transport=httpx.MockTransport(reply),
    )
    await adapter.decide("ctx", {"q": questions["q"]})
    assert "authorization" not in {k.lower() for k in seen_headers[0]}


async def test_engine_propagates_adapter_and_protocol_errors() -> None:
    def fail_http(_: httpx.Request) -> httpx.Response:
        return httpx.Response(403, json={"error": {"message": "denied"}})

    engine = dc.create_decisions(
        dc.typesafe_adapter(
            api_key="k", transport=httpx.MockTransport(fail_http), max_retries=0
        )
    )
    with pytest.raises(dc.AdapterError, match="HTTP 403: denied"):
        await engine.decide({"q": questions["q"]})

    def fail_protocol(_: httpx.Request) -> httpx.Response:
        return httpx.Response(200, json={"answers": {}})

    engine_proto = dc.create_decisions(
        dc.typesafe_adapter(
            api_key="k", transport=httpx.MockTransport(fail_protocol), max_retries=0
        )
    )
    with pytest.raises(dc.AdapterProtocolError, match="adapter_protocol_error"):
        await engine_proto.decide({"q": questions["q"]})


@pytest.mark.parametrize(
    "re_evaluate,stage1_answers,stage1_cal,stage2_cal,expected_cal",
    [
        # Partial unresolved -> stage1 and stage2
        (
            "unresolved",
            {"q1": {"noul": 0.95}, "q2": {"noul": 0.5}},
            False,
            True,
            False,
        ),
        (
            "unresolved",
            {"q1": {"noul": 0.95}, "q2": {"noul": 0.5}},
            True,
            False,
            False,
        ),
        # All unresolved -> stage2 only
        (
            "unresolved",
            {"q1": {"noul": 0.5}, "q2": {"noul": 0.5}},
            False,
            True,
            True,
        ),
        # re_evaluate="all" -> stage2 only
        (
            "all",
            {"q1": {"noul": 0.95}, "q2": {"noul": 0.5}},
            False,
            True,
            True,
        ),
    ],
)
async def test_stage2_calibrated_aggregation(
    re_evaluate: str,
    stage1_answers: dict[str, Any],
    stage1_cal: bool,
    stage2_cal: bool,
    expected_cal: bool,
) -> None:
    calls = 0

    @dc.define_adapter
    async def model(req: dict[str, Any]) -> dict[str, Any]:
        nonlocal calls
        calls += 1
        if calls == 1:
            return {"model": "m1", "calibrated": stage1_cal, "answers": stage1_answers}
        return {
            "model": "m2",
            "calibrated": stage2_cal,
            "answers": {k: {"noul": 0.95} for k in req["questions"]},
        }

    engine = dc.create_decisions(
        model,
        escalate_providers=[dc.inline_provider({"extra": "context"})],
        re_evaluate=re_evaluate,
    )
    out = await engine.decide({"q1": dc.noul("q1?"), "q2": dc.noul("q2?")})
    assert calls == 2
    assert out["metadata"]["escalated"] is True
    assert out["calibrated"] is expected_cal


@pytest.mark.parametrize(
    "raw_usage,expected",
    [
        (
            {"inputTokens": 10, "outputTokens": 5},
            {"inputTokens": 10, "outputTokens": 5},
        ),
        (
            {"input_tokens": 0, "output_tokens": 7},
            {"inputTokens": 0, "outputTokens": 7},
        ),
        (
            {"prompt_tokens": 12, "completion_tokens": 3},
            {"inputTokens": 12, "outputTokens": 3},
        ),
    ],
)
async def test_usage_normalization(
    raw_usage: dict[str, int], expected: dict[str, int]
) -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200, json={"answers": {"q": {"noul": 0.9}}, "usage": raw_usage}
        )

    adapter = dc.typesafe_adapter(api_key="k", transport=httpx.MockTransport(reply))
    out = await adapter.decide("ctx", {"q": questions["q"]})
    assert out["usage"] == expected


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


async def test_refusal() -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200, json={"answers": {k: {"refusal": True} for k in questions}}
        )

    adapter = dc.typesafe_adapter(api_key="k", transport=httpx.MockTransport(reply))
    result = await dc.create_decisions(adapter).decide(questions)
    assert all(v["status"] == "refusal" for v in result["answers"].values())


async def test_missing_answer_and_nonretryable_status() -> None:
    seen: list[str] = []

    def reply(r: httpx.Request) -> httpx.Response:
        seen.append(r.url.path)
        if len(seen) == 1:
            return httpx.Response(422, json={"detail": "bad request"})
        return httpx.Response(200, json={"answers": {}})

    async with httpx.AsyncClient(transport=httpx.MockTransport(reply)) as client:
        adapter = dc.typesafe_adapter(
            api_key="key", client=client, base_url="https://example.org/v1/systemone/"
        )
        with pytest.raises(dc.AdapterError) as exc_info:
            await adapter.decide("", questions)
        assert exc_info.value.status_code == 422
        with pytest.raises(dc.AdapterProtocolError, match="adapter_protocol_error"):
            await adapter.decide("", questions)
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
        with pytest.raises(dc.ValidationError):
            await adapter.decide("", batch)


async def test_custom_wire_and_missing_answer() -> None:
    @dc.define_adapter
    async def model(req: dict[str, Any]) -> dict[str, Any]:
        assert req["state"] == "a \ufffd"
        assert req["questions"] == {"q": dc.score(["a ", "b\ufffd"], "x \ufffd")}
        return {"model": "m", "calibrated": True, "answers": {}}

    with pytest.raises(dc.AdapterProtocolError, match="adapter_protocol_error"):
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
        with pytest.raises(dc.AdapterProtocolError, match="adapter_protocol_error"):
            await result
    else:
        answer = (await result)["answers"]["q"]
        assert answer["probabilities"] == (
            {"0": 0.9, "1": 0.1} if len(keys) == 2 else {"1": 0.9}
        )
        assert answer["confidence"] == 0.9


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


@pytest.mark.parametrize("source", ["custom", "typesafe"])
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
        return httpx.Response(200, content=json.dumps(payload))

    adapter = (
        dc.define_adapter(custom)
        if source == "custom"
        else dc.typesafe_adapter(api_key="k", transport=httpx.MockTransport(reply))
    )
    result = adapter.decide("", {key: questions[key]})
    if source == "typesafe" and answer.get("noul") == -0.1:
        assert (await result)["answers"][key]["noul"] == 0
    else:
        with pytest.raises(dc.AdapterProtocolError, match="adapter_protocol_error"):
            await result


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
