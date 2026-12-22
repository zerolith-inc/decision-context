import json
from collections.abc import Awaitable, Callable, MutableMapping
from typing import TYPE_CHECKING, Any

from .errors import AdapterError, ValidationError
from .types import Obj

if TYPE_CHECKING:
    from .engine import DecisionEngine

Message = MutableMapping[str, Any]
Receive = Callable[[], Awaitable[Message]]
Send = Callable[[Message], Awaitable[None]]
App = Callable[[Message, Receive, Send], Awaitable[None]]

MAX_BODY_BYTES = 4 * 1024 * 1024


def _reject_constant(value: str) -> None:
    raise ValueError(f"invalid JSON constant: {value}")


def _error_body(code: str, message: str) -> Obj:
    return {"error": {"code": code, "message": message or code.replace("_", " ")}}


def to_asgi(engine: "DecisionEngine", path: str = "/v1/decisions") -> App:
    async def app(scope: Message, receive: Receive, send: Send) -> None:
        if scope["type"] != "http":
            raise NotImplementedError("Only HTTP scope is supported")

        async def respond(status: int, body: Obj) -> None:
            headers = [(b"content-type", b"application/json")]
            if status == 405:
                headers.append((b"allow", b"POST"))
            await send(
                {"type": "http.response.start", "status": status, "headers": headers}
            )
            await send(
                {"type": "http.response.body", "body": json.dumps(body).encode("utf-8")}
            )

        if scope["path"] != path:
            return await respond(
                404, _error_body("not_found", f"Route not found: {scope['path']}")
            )
        if scope["method"] != "POST":
            return await respond(
                405, _error_body("method_not_allowed", "Only POST is allowed")
            )

        raw = bytearray()
        while True:
            event = await receive()
            if event["type"] == "http.disconnect":
                return
            raw.extend(event.get("body", b""))
            if len(raw) > MAX_BODY_BYTES:
                return await respond(
                    413,
                    _error_body(
                        "body_too_large", f"Request body exceeds {MAX_BODY_BYTES} bytes"
                    ),
                )
            if not event.get("more_body"):
                break

        try:
            payload = json.loads(raw, parse_constant=_reject_constant)
        except (ValueError, RecursionError) as exc:
            detail = str(exc) or "Request body must be valid JSON"
            return await respond(400, _error_body("invalid_json", detail))

        if not isinstance(payload, dict):
            return await respond(
                422,
                _error_body("validation_error", "Request body must be a JSON object"),
            )

        try:
            result = await engine.decide(
                payload.get("questions", {}),
                chunks=payload.get("chunks"),
                input=payload.get("input"),
                thresholds=payload.get("thresholds"),
                model=payload.get("model"),
                state_budget=payload.get("stateBudget"),
            )
        except ValidationError as exc:
            return await respond(
                422,
                _error_body("validation_error", str(exc) or "Invalid request payload"),
            )
        except TimeoutError as exc:
            return await respond(
                504,
                _error_body("timeout", str(exc) or "Upstream request timed out"),
            )
        except AdapterError as exc:
            return await respond(
                502,
                _error_body(
                    "upstream_error",
                    f"Upstream model request failed (HTTP {exc.status_code})",
                ),
            )
        except Exception:
            return await respond(
                502,
                _error_body("upstream_error", "Upstream model request failed"),
            )
        await respond(200, result)

    return app
