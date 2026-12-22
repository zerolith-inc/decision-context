import asyncio
import codecs
import json
from collections.abc import AsyncIterator
from contextlib import asynccontextmanager

import httpx

from ..errors import AdapterError, AdapterProtocolError
from ..types import Obj
from .retry import parse_retry_after_ms

MAX_ERROR_BYTES = 4096


@asynccontextmanager
async def session(
    client: httpx.AsyncClient | None,
    transport: httpx.AsyncBaseTransport | None,
) -> AsyncIterator[httpx.AsyncClient]:
    if client is not None:
        yield client
    else:
        async with httpx.AsyncClient(transport=transport, timeout=None) as owned:
            yield owned


def _extract_json_message(data: object) -> str:
    if not isinstance(data, dict):
        return ""
    error = data.get("error")
    if isinstance(error, dict):
        msg = error.get("message")
        if isinstance(msg, str) and msg.strip():
            return msg.strip()
    errors = data.get("errors")
    if isinstance(errors, list) and errors:
        first = errors[0]
        if isinstance(first, dict):
            msg = first.get("message")
            if isinstance(msg, str) and msg.strip():
                return msg.strip()
        elif isinstance(first, str) and first.strip():
            return first.strip()
    for field in ("message", "detail"):
        value = data.get(field)
        if isinstance(value, str) and value.strip():
            return value.strip()
    return ""


def truncate_utf8_bytes(raw: bytes, max_bytes: int = MAX_ERROR_BYTES) -> str:
    decoder = codecs.getincrementaldecoder("utf-8")(errors="replace")
    return decoder.decode(raw[:max_bytes], final=len(raw) < max_bytes)


def extract_error_detail(raw: bytes) -> tuple[str, str]:
    body = truncate_utf8_bytes(raw)
    trimmed = body.strip()
    if not trimmed:
        return body, ""
    try:
        parsed = json.loads(trimmed)
    except ValueError:
        return body, trimmed
    detail = _extract_json_message(parsed)
    return body, detail or trimmed


async def _read_error_bytes(response: httpx.Response, timeout_seconds: float) -> bytes:
    buf = bytearray()
    try:
        async with asyncio.timeout(timeout_seconds):
            async for chunk in response.aiter_bytes():
                buf.extend(chunk[: MAX_ERROR_BYTES - len(buf)])
                if len(buf) >= MAX_ERROR_BYTES:
                    break
    except (httpx.HTTPError, TimeoutError):
        pass
    return bytes(buf)


async def post_json(
    http: httpx.AsyncClient,
    url: str,
    payload: Obj,
    headers: dict[str, str],
    timeout_seconds: float,
    *,
    max_retry_after_ms: int = 60000,
) -> tuple[Obj, int]:
    loop = asyncio.get_running_loop()
    deadline = loop.time() + timeout_seconds
    stream_cm = http.stream(
        "POST",
        url,
        json=payload,
        headers=headers,
        timeout=timeout_seconds,
    )
    async with asyncio.timeout_at(deadline):
        response = await stream_cm.__aenter__()
    try:
        status_code = response.status_code
        if not 200 <= status_code < 300:
            raw = await _read_error_bytes(response, max(0.0, deadline - loop.time()))
            body, detail = extract_error_detail(raw)
            message = (
                f"HTTP {status_code}: {detail}" if detail else f"HTTP {status_code}"
            )
            retry_after_ms = parse_retry_after_ms(response.headers, max_retry_after_ms)
            raise AdapterError(
                message,
                status_code=status_code,
                body=body,
                retry_after_ms=retry_after_ms,
            )
        async with asyncio.timeout_at(deadline):
            await response.aread()
    finally:
        await stream_cm.__aexit__(None, None, None)
    try:
        data = response.json()
    except ValueError as exc:
        raise AdapterProtocolError(
            "adapter_protocol_error: invalid JSON response"
        ) from exc
    if not isinstance(data, dict):
        raise AdapterProtocolError(
            "adapter_protocol_error: response must be a JSON object"
        )
    return data, status_code
