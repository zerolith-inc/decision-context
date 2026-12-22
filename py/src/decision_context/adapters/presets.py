import os
from typing import Any

from .base import Adapter
from .system_one import SYSTEM_ONE_PATH, build_system_one_adapter, resolve_endpoint


def _preset_adapter(
    *,
    default_base_url: str,
    env_api_key: str,
    default_model: str,
    api_key: str | None = None,
    base_url: str | None = None,
    timeout_ms: int | None = None,
    **kwargs: Any,
) -> Adapter:
    root, headers = resolve_endpoint(
        default_base_url,
        base_url,
        api_key,
        env_api_key,
        strip_suffix=SYSTEM_ONE_PATH,
    )
    return build_system_one_adapter(
        root=root,
        headers=headers,
        default_model=default_model,
        timeout_ms=timeout_ms,
        **kwargs,
    )


def typesafe_adapter(
    *,
    api_key: str | None = None,
    base_url: str | None = None,
    timeout_ms: int | None = None,
    **kwargs: Any,
) -> Adapter:
    resolved_base_url = os.getenv("TYPESAFE_BASE_URL") if base_url is None else base_url
    return _preset_adapter(
        default_base_url="https://api.typesafe.ai",
        env_api_key="TYPESAFE_API_KEY",
        default_model=os.getenv("TYPESAFE_DEFAULT_MODEL") or "jev-latest",
        api_key=api_key,
        base_url=resolved_base_url,
        timeout_ms=timeout_ms,
        **kwargs,
    )


def vercel_adapter(
    *,
    api_key: str | None = None,
    base_url: str | None = None,
    timeout_ms: int | None = None,
    **kwargs: Any,
) -> Adapter:
    resolved_api_key = (
        (os.getenv("AI_GATEWAY_API_KEY") or os.getenv("VERCEL_AI_GATEWAY_API_KEY"))
        if api_key is None
        else api_key
    )
    return _preset_adapter(
        default_base_url="https://ai-gateway.vercel.sh/typesafe",
        env_api_key="AI_GATEWAY_API_KEY",
        default_model="jev-latest",
        api_key=resolved_api_key,
        base_url=base_url,
        timeout_ms=timeout_ms,
        **kwargs,
    )


def openrouter_adapter(
    *,
    api_key: str | None = None,
    base_url: str | None = None,
    timeout_ms: int | None = None,
    **kwargs: Any,
) -> Adapter:
    return _preset_adapter(
        default_base_url="https://openrouter.ai/api",
        env_api_key="OPENROUTER_API_KEY",
        default_model="typesafe/jev-latest",
        api_key=api_key,
        base_url=base_url,
        timeout_ms=timeout_ms,
        **kwargs,
    )


def orcarouter_adapter(
    *,
    api_key: str | None = None,
    base_url: str | None = None,
    timeout_ms: int | None = None,
    **kwargs: Any,
) -> Adapter:
    return _preset_adapter(
        default_base_url="https://api.orcarouter.ai",
        env_api_key="ORCAROUTER_API_KEY",
        default_model="typesafe/jev-latest",
        api_key=api_key,
        base_url=base_url,
        timeout_ms=timeout_ms,
        **kwargs,
    )
