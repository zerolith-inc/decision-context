from typing import Any

import httpx
import pytest

import decision_context as dc


async def test_asgi() -> None:
    @dc.provider(name="db", required=True)
    async def fetch(data: Any) -> list[dc.ContextChunk]:
        if data == "slow":
            raise TimeoutError()
        if data == "error":
            raise RuntimeError()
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
        assert (await client.get("/other")).status_code == 404
        response = await client.get(url)
        assert response.status_code == 405 and response.headers["allow"] == "POST"
        assert (await client.post(url, content=b"x")).status_code == 400
        assert (await client.post(url, content=b"x" * (4194304 + 1))).status_code == 413
        invalid: dict[str, Any]
        for invalid in (
            {},
            {"questions": {}},
            {"questions": {"a": {"type": "score", "criteria": [""]}}},
            {**body, "thresholds": {"accept": -1}},
            {**body, "chunks": [{}]},
        ):
            assert (await client.post(url, json=invalid)).status_code == 422
        for data, status in (("error", 502), ("slow", 504), (None, 200)):
            assert (
                await client.post(url, json={**body, "input": data})
            ).status_code == status


def test_validation() -> None:
    with pytest.raises(ValueError):
        dc.choice({"a": "yes"})
    with pytest.raises(ValueError):
        dc.score(["a"] * 11)
    with pytest.raises(ValueError):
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
