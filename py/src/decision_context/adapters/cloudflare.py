import json
import os
from urllib.parse import quote

import httpx

from ..errors import AdapterError, AdapterProtocolError
from ..types import Obj
from .base import Adapter
from .normalize import normalize_usage
from .retry import retry_async, validate_retry_config
from .system_one import DEFAULT_TIMEOUT_MS, resolve_endpoint
from .transport import post_json, session, truncate_utf8_bytes


def _extract_cloudflare_errors(data: Obj) -> str:
    errors = data.get("errors")
    if not isinstance(errors, list):
        return "cloudflare_error"
    messages: list[str] = []
    for item in errors:
        if isinstance(item, dict):
            msg = item.get("message")
            if isinstance(msg, str) and msg.strip():
                messages.append(msg.strip())
        elif isinstance(item, str) and item.strip():
            messages.append(item.strip())
    return "; ".join(messages) or "cloudflare_error"


def cloudflare_adapter(
    *,
    api_key: str | None = None,
    account_id: str | None = None,
    base_url: str | None = None,
    model: str | None = None,
    client: httpx.AsyncClient | None = None,
    transport: httpx.AsyncBaseTransport | None = None,
    timeout_ms: int | None = None,
    max_retries: int = 2,
    backoff_initial_ms: int = 500,
    backoff_max_ms: int = 5000,
    backoff_jitter: float = 0.25,
    max_retry_after_ms: int = 60000,
) -> Adapter:
    validate_retry_config(max_retries)
    resolved_account = (
        os.getenv("CLOUDFLARE_ACCOUNT_ID") if account_id is None else account_id
    )
    trimmed_account = resolved_account.strip() if resolved_account is not None else ""
    if not trimmed_account:
        raise ValueError("missing_account_id")
    encoded_account = quote(trimmed_account, safe="")
    root, headers = resolve_endpoint(
        "https://api.cloudflare.com/client/v4",
        base_url,
        api_key,
        "CLOUDFLARE_API_TOKEN",
    )
    resolved_timeout_ms = DEFAULT_TIMEOUT_MS if timeout_ms is None else timeout_ms
    timeout_seconds = resolved_timeout_ms / 1000.0
    default_model = "@cf/typesafe/jev"

    async def decide(request: Obj) -> Obj:
        chosen = request["model"] or model or default_model
        path = f"/accounts/{encoded_account}/ai/run/{chosen}"
        url = root if root.endswith(path) else root + path
        payload = {key: value for key, value in request.items() if key != "model"}

        async with session(client, transport) as http:
            data, status_code = await retry_async(
                lambda: post_json(
                    http,
                    url,
                    payload,
                    headers,
                    timeout_seconds,
                    max_retry_after_ms=max_retry_after_ms,
                ),
                max_retries=max_retries,
                backoff_initial_ms=backoff_initial_ms,
                backoff_max_ms=backoff_max_ms,
                backoff_jitter=backoff_jitter,
                max_retry_after_ms=max_retry_after_ms,
            )

        if "success" in data:
            if not data["success"]:
                raise AdapterError(
                    _extract_cloudflare_errors(data),
                    status_code=status_code,
                    body=truncate_utf8_bytes(
                        json.dumps(data, ensure_ascii=False).encode("utf-8")
                    ),
                )
            unwrapped = data.get("result")
            if not isinstance(unwrapped, dict):
                raise AdapterProtocolError(
                    "adapter_protocol_error: missing Cloudflare result object"
                )
            data = unwrapped

        result: Obj = {
            "model": data.get("model") or chosen,
            "calibrated": True,
            "answers": data.get("answers", data),
        }
        usage = normalize_usage(data)
        if usage is not None:
            result["usage"] = usage
        return result

    return Adapter(decide, system_one=True)
