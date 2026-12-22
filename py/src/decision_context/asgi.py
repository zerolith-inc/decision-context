import json
from collections.abc import Awaitable, Callable, MutableMapping
from typing import TYPE_CHECKING, Any

from .types import Obj

if TYPE_CHECKING:
    from .engine import DecisionEngine

Message = MutableMapping[str, Any]
Receive = Callable[[], Awaitable[Message]]
Send = Callable[[Message], Awaitable[None]]
App = Callable[[Message, Receive, Send], Awaitable[None]]


def _reject_constant(value: str) -> None:
    raise ValueError(value)


def handler(engine: "DecisionEngine", path: str) -> App:
    async def app(scope: Message, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            raise NotImplementedError

        async def respond(status: int, data: Obj | str) -> None:
            if isinstance(data, str):
                data = {"error": {"code": data, "message": data.replace("_", " ")}}
            headers = [(b"content-type", b"application/json")]
            if status == 405:
                headers.append((b"allow", b"POST"))
            await send(
                {"type": "http.response.start", "status": status, "headers": headers}
            )
            await send(
                {"type": "http.response.body", "body": json.dumps(data).encode()}
            )

        if scope["path"] != path:
            return await respond(404, "not_found")
        if scope["method"] != "POST":
            return await respond(405, "method_not_allowed")
        body = bytearray()
        while True:
            event = await receive()
            if event["type"] == "http.disconnect":
                return
            body.extend(event.get("body", b""))
            if len(body) > 4194304:
                return await respond(413, "body_too_large")
            if not event.get("more_body"):
                break
        try:
            data = json.loads(body, parse_constant=_reject_constant)
        except (ValueError, RecursionError):
            return await respond(400, "invalid_json")
        if not isinstance(data, dict):
            return await respond(422, "invalid_request")
        try:
            result = await engine.decide(
                data.get("questions", {}),
                chunks=data.get("chunks"),
                input=data.get("input"),
                thresholds=data.get("thresholds"),
                model=data.get("model"),
                state_budget=data.get("stateBudget"),
            )
        except ValueError as exc:
            if str(exc) in ("invalid_chunks", "invalid_chunk"):
                return await respond(422, "validation_error")
            return await respond(422, str(exc))
        except TimeoutError:
            return await respond(504, "upstream_timeout")
        except Exception:
            return await respond(502, "upstream_error")
        await respond(200, result)

    return app
