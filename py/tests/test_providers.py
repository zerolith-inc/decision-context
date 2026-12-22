import asyncio
from typing import Any

import pytest

import decision_context as dc


async def test_inline_provider_dict_and_list() -> None:
    dict_provider = dc.inline_provider({"a": {"b": 2, "a": 1}, "text": "hello"})
    chunks = await dict_provider.fetch(None)
    assert chunks == [
        {"id": "a", "content": '{\n  "a": 1,\n  "b": 2\n}'},
        {"id": "text", "content": "hello"},
    ]

    list_provider = dc.inline_provider([{"id": "x", "content": "y"}], name="custom")
    assert list_provider.config.name == "custom"
    assert await list_provider.fetch(None) == [{"id": "x", "content": "y"}]


async def test_parallel_execution_preserves_order_and_warns_on_timeout() -> None:
    event = asyncio.Event()

    @dc.provider(name="slow", timeout_ms=5)
    async def slow(_: Any) -> list[dc.ContextChunk]:
        await asyncio.Event().wait()
        return []

    @dc.provider(name="first")
    async def first(_: Any) -> list[dc.ContextChunk]:
        await event.wait()
        return [{"id": "a", "content": "first"}]

    @dc.provider(name="last")
    async def last(_: Any) -> list[dc.ContextChunk]:
        event.set()
        return [{"id": "a", "content": "last"}]

    @dc.define_adapter
    async def decide(req: dict[str, Any]) -> dict[str, Any]:
        assert req["state"] == "### [first] a\nfirst"
        return {"model": "m", "calibrated": True, "answers": {"a": {"noul": 1}}}

    result = await dc.create_decisions(decide, providers=[first, slow, last]).decide(
        {"a": dc.noul("ok?")}
    )
    assert [p["name"] for p in result["metadata"]["providerStats"]] == [
        "first",
        "slow",
        "last",
    ]
    assert result["metadata"]["warnings"][0]["code"] == "timeout"


async def test_required_provider_cancels_siblings_and_aborts() -> None:
    cancelled = asyncio.Event()
    started = asyncio.Event()

    @dc.provider(name="blocker")
    async def blocker(_: Any) -> list[dc.ContextChunk]:
        started.set()
        try:
            await asyncio.Event().wait()
        except asyncio.CancelledError:
            cancelled.set()
            raise
        return []

    @dc.provider(name="required_fail", required=True)
    async def required_fail(_: Any) -> list[dc.ContextChunk]:
        await started.wait()
        raise RuntimeError("boom")

    @dc.define_adapter
    async def model(_: dict[str, Any]) -> dict[str, Any]:
        pytest.fail("model should not run")

    engine = dc.create_decisions(model, providers=[blocker, required_fail])
    with pytest.raises(RuntimeError, match="required_provider_failed"):
        await engine.decide({"q": dc.noul("ok?")})
    assert cancelled.is_set()
