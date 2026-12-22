# decision-context for Python

Python 3.11+, async core built on `httpx`, `pydantic` v2, and `tenacity`.
Install with `uv add decision-context` or `pip install decision-context`.

## Quickstart with a custom provider

Set `TYPESAFE_API_KEY` (or pass `base_url` for a custom endpoint without an API
key). Questions share one deterministic packed state, and only uncertain or
refused answers escalate to stage 2.

```python
import asyncio
import decision_context as dc


@dc.provider(name="ticket", timeout_ms=500, required=True)
async def fetch_ticket(data: dict[str, str]) -> list[dc.ContextChunk]:
    return [{"id": "ticket", "content": data["text"]}]


@dc.provider(name="runbook", timeout_ms=1000)
async def fetch_runbook(data: dict[str, str]) -> list[dc.ContextChunk]:
    return [{"id": "runbook", "content": "Escalate any production data loss."}]


traces: list[dc.DecisionTrace] = []
engine = dc.create_decisions(
    dc.typesafe_adapter(),
    providers=[
        fetch_ticket,
        dc.inline_provider({"policy": "Prioritize outages."}, priority=10),
    ],
    escalate_providers=[fetch_runbook],
    trace_sink=traces.append,
)


async def main() -> None:
    result = await engine.decide(
        {
            "urgent": dc.noul("Does this need immediate attention?"),
            "area": dc.choice({"docs": "Documentation", "code": "Implementation"}),
            "severity": dc.score(["low", "medium", "high"], "Impact?"),
        },
        input={"text": "Checkout webhook returning 502"},
    )
    print(result["answers"], result["metadata"]["warnings"])


if __name__ == "__main__":
    asyncio.run(main())
```

Optional provider failures are recorded in `metadata["warnings"]`; required
failures abort immediately. Set `thresholds={"accept": 0.9, "reject": 0.1}` on
the engine, a call, or a question (most specific wins).

## Adapters

Built-in adapters:

- `dc.typesafe_adapter()`
- `dc.vercel_adapter()`
- `dc.openrouter_adapter()`
- `dc.orcarouter_adapter()`
- `dc.cloudflare_adapter()` (requires `CLOUDFLARE_ACCOUNT_ID` / `account_id`)
- `dc.system_one_adapter("https://example.com", model="my-model")` for any custom System One endpoint

For any other model API, wrap an async function with `@dc.define_adapter` and
return `{"model": ..., "calibrated": bool, "answers": ...}`.

## Offline replay

Re-evaluate stored traces against new thresholds without calling a model.
Traces omit raw `state` unless `include_raw_state_in_trace=True`.

```python
report = dc.replay(traces, {"accept": 0.95, "reject": 0.1})
print(report["counts"], report["uncalibratedTraces"])
```

## ASGI

Expose the engine at `POST /v1/decisions` through any ASGI server such as
Uvicorn:

```python
app = engine.to_asgi()
```
