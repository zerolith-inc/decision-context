import os
from typing import Any

import httpx

from ..errors import ValidationError
from ..types import Obj
from .base import Adapter
from .normalize import normalize_usage
from .retry import retry_async, validate_retry_config
from .transport import post_json, session

SYSTEM_ONE_PATH = "/v1/systemone"


def resolve_endpoint(
    default_base_url: str,
    base_url: str | None,
    api_key: str | None,
    env_api_key: str,
) -> tuple[str, dict[str, str]]:
    has_custom_base = bool(base_url and base_url.strip())
    key = os.getenv(env_api_key) if api_key is None else api_key
    if not key and not has_custom_base:
        raise ValidationError("missing_api_key")
    root = (
        base_url.strip() if base_url and has_custom_base else default_base_url
    ).rstrip("/")
    headers = {"Authorization": f"Bearer {key}"} if key else {}
    return root, headers


def system_one_adapter(
    *,
    default_base_url: str,
    env_api_key: str,
    default_model: str,
    api_key: str | None = None,
    base_url: str | None = None,
    model: str | None = None,
    client: httpx.AsyncClient | None = None,
    transport: httpx.AsyncBaseTransport | None = None,
    timeout_ms: int = 10000,
    max_retries: int = 2,
    backoff_initial_ms: int = 500,
    backoff_max_ms: int = 5000,
    backoff_jitter: float = 0.25,
    max_retry_after_ms: int = 60000,
) -> Adapter:
    validate_retry_config(max_retries)
    root, headers = resolve_endpoint(default_base_url, base_url, api_key, env_api_key)
    url = root if root.endswith(SYSTEM_ONE_PATH) else root + SYSTEM_ONE_PATH
    timeout_seconds = timeout_ms / 1000.0

    async def decide(request: Obj) -> Obj:
        chosen = request["model"] or model or default_model
        payload = {**request, "model": chosen}

        async with session(client, transport) as http:
            data = await retry_async(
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


def typesafe_adapter(**kwargs: Any) -> Adapter:
    kwargs.setdefault("base_url", os.getenv("TYPESAFE_BASE_URL"))
    return system_one_adapter(
        default_base_url="https://api.typesafe.ai",
        env_api_key="TYPESAFE_API_KEY",
        default_model=os.getenv("TYPESAFE_DEFAULT_MODEL") or "jev-latest",
        **kwargs,
    )


def vercel_adapter(**kwargs: Any) -> Adapter:
    if kwargs.get("api_key") is None:
        kwargs["api_key"] = os.getenv("AI_GATEWAY_API_KEY") or os.getenv(
            "VERCEL_AI_GATEWAY_API_KEY"
        )
    return system_one_adapter(
        default_base_url="https://ai-gateway.vercel.sh/typesafe",
        env_api_key="AI_GATEWAY_API_KEY",
        default_model="jev-latest",
        **kwargs,
    )


def openrouter_adapter(**kwargs: Any) -> Adapter:
    return system_one_adapter(
        default_base_url="https://openrouter.ai/api",
        env_api_key="OPENROUTER_API_KEY",
        default_model="typesafe/jev-latest",
        **kwargs,
    )


def orcarouter_adapter(**kwargs: Any) -> Adapter:
    return system_one_adapter(
        default_base_url="https://api.orcarouter.ai",
        env_api_key="ORCAROUTER_API_KEY",
        default_model="typesafe/jev-latest",
        **kwargs,
    )
