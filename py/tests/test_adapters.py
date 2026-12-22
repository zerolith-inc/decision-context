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
            "q": {"noul": 1.5},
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
