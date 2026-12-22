import asyncio
import math
import random
import time
from collections.abc import Awaitable, Callable
from email.utils import parsedate_to_datetime
from typing import TypeVar

import httpx
from tenacity import (
    AsyncRetrying,
    RetryCallState,
    retry_if_exception,
    stop_after_attempt,
)

from ..errors import AdapterError, ValidationError

T = TypeVar("T")

RETRYABLE_STATUS_CODES = frozenset({408, 429})


def validate_retry_config(max_retries: int) -> None:
    if type(max_retries) is not int or max_retries < 0:
        raise ValidationError("invalid_adapter_config")


def is_retryable_status(status_code: int) -> bool:
    return status_code in RETRYABLE_STATUS_CODES or 500 <= status_code <= 599


def is_retryable(exc: BaseException) -> bool:
    if isinstance(exc, AdapterError):
        return is_retryable_status(exc.status_code)
    if isinstance(exc, httpx.HTTPStatusError):
        return is_retryable_status(exc.response.status_code)
    return isinstance(exc, (TimeoutError, httpx.TransportError))


def parse_retry_after_ms(
    headers: httpx.Headers,
    max_retry_after_ms: int = 60000,
) -> float | None:
    for header_name, scale in (("retry-after-ms", 1.0), ("retry-after", 1000.0)):
        raw = headers.get(header_name)
        if raw is None:
            continue
        try:
            ms = float(raw) * scale
        except ValueError:
            if header_name == "retry-after-ms":
                continue
            try:
                ms = (parsedate_to_datetime(raw).timestamp() - time.time()) * 1000.0
            except (ValueError, OverflowError, TypeError):
                continue
        if math.isfinite(ms) and 0 <= ms <= max_retry_after_ms:
            return ms
    return None


def _compute_backoff_seconds(
    attempt_index: int,
    backoff_initial_ms: int,
    backoff_max_ms: int,
    backoff_jitter: float,
) -> float:
    base_ms = min(backoff_initial_ms * (2**attempt_index), backoff_max_ms)
    return round(base_ms * (1 - random.random() * backoff_jitter)) / 1000.0


def _headers_from_exception(exc: BaseException | None) -> httpx.Headers:
    if isinstance(exc, httpx.HTTPStatusError):
        return exc.response.headers
    if isinstance(exc, AdapterError) and exc.retry_after_ms is not None:
        return httpx.Headers({"retry-after-ms": str(exc.retry_after_ms)})
    return httpx.Headers()


async def _async_sleep(seconds: float) -> None:
    await asyncio.sleep(seconds)


async def retry_async(
    fn: Callable[[], Awaitable[T]],
    *,
    max_retries: int = 2,
    backoff_initial_ms: int = 500,
    backoff_max_ms: int = 5000,
    backoff_jitter: float = 0.25,
    max_retry_after_ms: int = 60000,
) -> T:
    validate_retry_config(max_retries)

    def wait_strategy(state: RetryCallState) -> float:
        exc = state.outcome.exception() if state.outcome is not None else None
        headers = _headers_from_exception(exc)
        retry_after = parse_retry_after_ms(headers, max_retry_after_ms)
        if retry_after is not None:
            return retry_after / 1000.0
        return _compute_backoff_seconds(
            state.attempt_number - 1,
            backoff_initial_ms,
            backoff_max_ms,
            backoff_jitter,
        )

    retrying = AsyncRetrying(
        reraise=True,
        stop=stop_after_attempt(max_retries + 1),
        retry=retry_if_exception(is_retryable),
        wait=wait_strategy,
        sleep=_async_sleep,
    )
    async for attempt in retrying:
        with attempt:
            return await fn()
    raise AssertionError("unreachable")
