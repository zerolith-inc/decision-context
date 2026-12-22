import copy
from collections.abc import Awaitable, Callable

from ..errors import AdapterProtocolError
from ..schemas import validate_questions
from ..types import Obj, Questions
from .normalize import normalize_answer, sanitize_request
from .retry import retry_async, validate_retry_config

AdapterFn = Callable[[Obj], Awaitable[Obj]]


class Adapter:
    def __init__(self, fn: AdapterFn, *, system_one: bool = False) -> None:
        self.fn = fn
        self._system_one = system_one

    async def decide(
        self,
        state: str,
        questions: Questions,
        model: str | None = None,
    ) -> Obj:
        validate_questions(questions)
        clean_state, wire = sanitize_request(state, questions)
        result = await self.fn(
            {
                "state": clean_state,
                "questions": copy.deepcopy(wire),
                "model": model,
            }
        )
        try:
            if (
                not isinstance(result["model"], str)
                or type(result["calibrated"]) is not bool
            ):
                raise ValueError("invalid adapter metadata")
            return {
                **result,
                "answers": {
                    key: normalize_answer(
                        result["answers"][key],
                        question,
                        system_one=self._system_one,
                    )
                    for key, question in wire.items()
                },
            }
        except (ValueError, KeyError, TypeError, AttributeError, OverflowError) as exc:
            raise AdapterProtocolError() from exc


def define_adapter(
    fn: AdapterFn,
    *,
    max_retries: int = 2,
    backoff_initial_ms: int = 500,
    backoff_max_ms: int = 5000,
    backoff_jitter: float = 0.25,
    max_retry_after_ms: int = 60000,
) -> Adapter:
    validate_retry_config(max_retries)

    async def invoke(request: Obj) -> Obj:
        return await retry_async(
            lambda: fn(copy.deepcopy(request)),
            max_retries=max_retries,
            backoff_initial_ms=backoff_initial_ms,
            backoff_max_ms=backoff_max_ms,
            backoff_jitter=backoff_jitter,
            max_retry_after_ms=max_retry_after_ms,
        )

    return Adapter(invoke, system_one=False)
