import os

import httpx

from ..types import Obj
from .base import Adapter
from .normalize import normalize_usage
from .retry import retry_async, validate_retry_config
from .transport import post_json, session

DEFAULT_TIMEOUT_MS = 10000
SYSTEM_ONE_PATH = "/v1/systemone"


def _strip_suffix(root: str, suffix: str) -> str:
    if suffix and root.endswith(suffix):
        return root[: -len(suffix)].rstrip("/")
    return root


def resolve_endpoint(
    default_base_url: str,
    base_url: str | None,
    api_key: str | None,
    env_api_key: str,
    *,
    strip_suffix: str = "",
) -> tuple[str, dict[str, str]]:
    raw_base = base_url.strip() if base_url and base_url.strip() else default_base_url
    root = raw_base.rstrip("/")
    default_root = default_base_url.strip().rstrip("/")
    cmp_root = _strip_suffix(root, strip_suffix)
    cmp_default = _strip_suffix(default_root, strip_suffix)
    key = os.getenv(env_api_key) if api_key is None else api_key
    if not key and cmp_root == cmp_default:
        raise ValueError("missing_api_key")
    headers = {"Authorization": f"Bearer {key}"} if key else {}
    return root, headers


def build_system_one_adapter(
    *,
    root: str,
    headers: dict[str, str],
    default_model: str,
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
    url = root if root.endswith(SYSTEM_ONE_PATH) else root + SYSTEM_ONE_PATH
    resolved_timeout_ms = DEFAULT_TIMEOUT_MS if timeout_ms is None else timeout_ms
    timeout_seconds = resolved_timeout_ms / 1000.0

    async def decide(request: Obj) -> Obj:
        chosen = request["model"] or model or default_model
        payload = {**request, "model": chosen}

        async with session(client, transport) as http:
            data, _ = await retry_async(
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


def system_one_adapter(
    base_url: str,
    *,
    model: str,
    api_key: str | None = None,
    client: httpx.AsyncClient | None = None,
    transport: httpx.AsyncBaseTransport | None = None,
    timeout_ms: int | None = None,
    max_retries: int = 2,
    backoff_initial_ms: int = 500,
    backoff_max_ms: int = 5000,
    backoff_jitter: float = 0.25,
    max_retry_after_ms: int = 60000,
) -> Adapter:
    root = base_url.strip().rstrip("/")
    if not root:
        raise ValueError("missing_base_url")
    headers = {"Authorization": f"Bearer {api_key}"} if api_key else {}
    return build_system_one_adapter(
        root=root,
        headers=headers,
        default_model=model,
        client=client,
        transport=transport,
        timeout_ms=timeout_ms,
        max_retries=max_retries,
        backoff_initial_ms=backoff_initial_ms,
        backoff_max_ms=backoff_max_ms,
        backoff_jitter=backoff_jitter,
        max_retry_after_ms=max_retry_after_ms,
    )
