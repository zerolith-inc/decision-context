import json
from typing import Any

import httpx
import pytest

import decision_context as dc


async def test_asgi_error_contract() -> None:
    @dc.provider(name="db", required=True)
    async def fetch(data: Any) -> list[dc.ContextChunk]:
        if data == "slow":
            raise TimeoutError("db timed out")
        if data == "error":
            raise RuntimeError("db unavailable")
        return []

    @dc.define_adapter
    async def model(req: dict[str, Any]) -> dict[str, Any]:
        assert req["state"] == "### [request] a\nx"
        return {"model": "mock", "calibrated": True, "answers": {"q": {"noul": 0.9}}}

    app = dc.create_decisions(model, providers=[fetch]).to_asgi()
    url = "/v1/decisions"
    body = {"questions": {"q": dc.noul("ok?")}, "chunks": [{"id": "a", "content": "x"}]}
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url="http://test"
    ) as client:
        r404 = await client.get("/other")
        assert r404.status_code == 404
        assert r404.json()["error"]["code"] == "not_found"
        assert r404.json()["error"]["message"]

        r405 = await client.get(url)
        assert r405.status_code == 405
        assert r405.headers["allow"] == "POST"
        assert r405.json()["error"]["code"] == "method_not_allowed"
        assert r405.json()["error"]["message"]

        r400 = await client.post(url, content=b"x")
        assert r400.status_code == 400
        assert r400.json()["error"]["code"] == "invalid_json"
        assert r400.json()["error"]["message"]

        r413 = await client.post(url, content=b"x" * (4194304 + 1))
        assert r413.status_code == 413
        assert r413.json()["error"]["code"] == "body_too_large"
        assert r413.json()["error"]["message"]

        invalid: dict[str, Any]
        for invalid in (
            {},
            {"questions": {}},
            {"questions": {"a": {"type": "score", "criteria": [""]}}},
            {**body, "thresholds": {"accept": -1}},
            {**body, "chunks": [{}]},
        ):
            r422 = await client.post(url, json=invalid)
            assert r422.status_code == 422
            assert r422.json()["error"]["code"] == "validation_error"
            assert r422.json()["error"]["message"]

        r502 = await client.post(url, json={**body, "input": "error"})
        assert r502.status_code == 502
        assert r502.json()["error"]["code"] == "upstream_error"
        assert r502.json()["error"]["message"]

        r504 = await client.post(url, json={**body, "input": "slow"})
        assert r504.status_code == 504
        assert r504.json()["error"]["code"] == "timeout"
        assert r504.json()["error"]["message"]

        r200 = await client.post(url, json={**body, "input": None})
        assert r200.status_code == 200


async def test_asgi_adapter_error_does_not_leak_upstream_body() -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            401, json={"error": {"message": "leaked super-secret-token"}}
        )

    adapter = dc.typesafe_adapter(
        api_key="super-secret-token",
        transport=httpx.MockTransport(reply),
        max_retries=0,
    )
    app = dc.create_decisions(adapter).to_asgi()
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url="http://test"
    ) as client:
        r = await client.post(
            "/v1/decisions", json={"questions": {"q": dc.noul("ok?")}}
        )
    assert r.status_code == 502
    payload = r.json()["error"]
    assert payload["code"] == "upstream_error"
    assert payload["message"] == "Upstream model request failed (HTTP 401)"
    assert "super-secret-token" not in payload["message"]
    assert "leaked" not in payload["message"]


async def test_asgi_custom_adapter_value_error_returns_502() -> None:
    @dc.define_adapter
    async def broken(_: dict[str, Any]) -> dict[str, Any]:
        json.loads("not json")
        return {"model": "m", "calibrated": True, "answers": {}}

    app = dc.create_decisions(broken).to_asgi()
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url="http://test"
    ) as client:
        r = await client.post(
            "/v1/decisions", json={"questions": {"q": dc.noul("ok?")}}
        )
    assert r.status_code == 502
    payload = r.json()["error"]
    assert payload["code"] == "upstream_error"
    assert payload["message"] == "Upstream model request failed"


async def test_huge_int_threshold_returns_422_and_validation_error() -> None:
    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        pytest.fail("model invoked")

    engine = dc.create_decisions(model)
    with pytest.raises(dc.ValidationError, match="invalid_thresholds"):
        await engine.decide(
            {"q": dc.noul("ok?")},
            thresholds={"accept": 10**309},
        )

    app = engine.to_asgi()
    raw = (
        '{"questions":{"q":{"type":"noul","instructions":"ok?"}},'
        f'"thresholds":{{"accept":{10**309}}}}}'
    )
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url="http://test"
    ) as client:
        r = await client.post("/v1/decisions", content=raw)
    assert r.status_code == 422
    assert r.json()["error"]["code"] == "validation_error"


def test_validation() -> None:
    with pytest.raises(dc.ValidationError):
        dc.choice({"a": "yes"})
    with pytest.raises(dc.ValidationError):
        dc.score(["a"] * 11)
    with pytest.raises(dc.ValidationError):
        dc.noul(" ")


async def test_batch_limits_and_opt_in_trace() -> None:
    traces: list[dc.DecisionTrace] = []

    @dc.define_adapter
    async def model(req: dict[str, Any]) -> dict[str, Any]:
        return {
            "model": "m",
            "calibrated": True,
            "answers": {k: {"noul": 0.7} for k in req["questions"]},
        }

    engine = dc.create_decisions(
        model, trace_sink=traces.append, include_raw_state_in_trace=True
    )
    questions = {str(i): dc.noul("ok?") for i in range(100)}
    with pytest.raises(ValueError):
        await engine.decide({**questions, "extra": dc.noul("ok?")})
    assert not traces
    await engine.decide(questions, chunks=[{"id": "x", "content": "sample"}])
    assert traces[0]["state"] == "### [request] x\nsample"


async def test_invalid_inputs_before_model() -> None:
    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        pytest.fail("model invoked")

    app = dc.create_decisions(model).to_asgi()
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url="https://test"
    ) as client:
        url = "/v1/decisions"
        for constant in ("NaN", "Infinity", "-Infinity"):
            r = await client.post(
                url,
                content='{"questions":{"q":{"type":"noul","instructions":"ok"}},"input":'
                + constant
                + "}",
            )
            assert (r.status_code, r.json()["error"]["code"]) == (400, "invalid_json")
        r_array = await client.post(url, json=[1, 2, 3])
        assert (r_array.status_code, r_array.json()["error"]["code"]) == (
            422,
            "validation_error",
        )


@pytest.mark.parametrize(
    "chunk",
    [
        {"id": "x"},
        {"content": "x"},
        {"id": None, "content": "x"},
        {"id": "x", "content": None},
        {"id": "x", "content": "", "metadata": None},
        {"id": "x", "content": "", "metadata": {"a": 1}},
    ],
)
async def test_invalid_chunks(chunk: dict[str, Any]) -> None:
    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        pytest.fail("model invoked")

    app = dc.create_decisions(model).to_asgi()
    async with httpx.AsyncClient(
        transport=httpx.ASGITransport(app=app), base_url="https://test"
    ) as client:
        r = await client.post(
            "/v1/decisions", json={"questions": {"q": dc.noul("ok")}, "chunks": [chunk]}
        )
        assert (r.status_code, r.json()["error"]["code"]) == (422, "validation_error")
