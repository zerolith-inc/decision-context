# decision-context for Python

Python 3.11+, async, with only HTTPX at runtime. Install with
`uv add decision-context` or `pip install decision-context`.

## Triage a GitHub issue

Set `TYPESAFE_API_KEY` and optionally `GITHUB_TOKEN`. The two questions
share one packed state. Only uncertain answers and refusals get a second
pass with the README.

```python
import asyncio
import decision_context as dc

traces: list[dc.DecisionTrace] = []
engine = dc.create_decisions(
    dc.typesafe_adapter(),
    providers=[
        dc.github_provider(
            "https://github.com/python/cpython/issues/100000", required=True
        ),
        dc.inline_provider({"policy": "Escalate data loss immediately."}, priority=10),
    ],
    escalate_providers=[dc.github_provider("https://github.com/python/cpython#readme")],
    trace_sink=traces.append,
)


async def main():
    result = await engine.decide(
        {
            "urgent": dc.noul("Does this need immediate attention?"),
            "area": dc.choice({"docs": "Documentation", "code": "Implementation"}),
        }
    )
    print(result["answers"], result["metadata"]["warnings"])


if __name__ == "__main__":
    asyncio.run(main())
```

Use `dc.score(["low", "medium", "high"], "Impact?")` for ordered levels,
lowest first. Set `thresholds={"accept": 0.9, "reject": 0.1}` on the
engine, a call or a question. The most specific value wins. For HTTP
sources use `dc.http_provider("https://example.org")`. For local files use
`dc.files_provider(["**/*.md"], base_dir="docs")`.

## Custom provider

```python
@dc.provider(name="ticket", timeout_ms=500, required=True)
async def ticket(data: dict[str, str]) -> list[dc.ContextChunk]:
    return [{"id": "ticket", "content": data["text"]}]


tickets = dc.create_decisions(dc.typesafe_adapter(), providers=[ticket])
# await tickets.decide({"urgent": dc.noul("Urgent?")}, input={"text": "Service down"})
```

Optional provider failures appear in metadata. Required failures abort the call.
Use `@dc.define_adapter` on an async function taking a dict of state,
questions and model and returning a dict of model, calibrated and answers.
Built-ins include TypeSafe, Cloudflare, Vercel, OpenRouter, OrcaRouter and
`dc.openai_compat_adapter()`. The last always reports `calibrated=False`.

## Offline replay

After running the example, change thresholds without calling a model.
Traces omit state unless you set `include_raw_state_in_trace=True`.

```python
report = dc.replay(traces, {"accept": 0.95, "reject": 0.1})
print(report["counts"])
```

## ASGI

Expose the engine through an ASGI server such as Uvicorn. Send JSON
like `{"questions":{"urgent":{"type":"noul","instructions":"Urgent?"}}}`
to `POST /v1/decisions`.

```python
app = engine.to_asgi()
```
