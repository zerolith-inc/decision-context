import math
from typing import Annotated, Any, Literal

from pydantic import (
    AfterValidator,
    BaseModel,
    ConfigDict,
    Field,
    TypeAdapter,
    model_validator,
)
from pydantic import ValidationError as PydanticValidationError

from .errors import ValidationError
from .types import ContextChunk, Questions, Thresholds, is_int32


def _check_non_blank(value: str) -> str:
    if not value.strip():
        raise ValueError("must be non-empty")
    return value


def _check_int32(value: int) -> int:
    if not is_int32(value):
        raise ValueError("must be int32")
    return value


def _check_non_empty_key_map(value: dict[str, str | None]) -> dict[str, str | None]:
    if any(not key for key in value):
        raise ValueError("keys must be non-empty")
    return value


def _check_noul_criteria(
    value: dict[str, str | None] | None,
) -> dict[str, str | None] | None:
    if value is None:
        return None
    if not set(value) <= {"true", "false"}:
        raise ValueError("invalid noul criteria keys")
    return value


def _check_threshold_value(value: float | None) -> float | None:
    if value is None:
        return None
    if not math.isfinite(value) or not 0.0 <= value <= 1.0:
        raise ValueError("threshold out of range")
    return value


class _ChunkModel(BaseModel):
    model_config = ConfigDict(strict=True)

    id: Annotated[str, AfterValidator(_check_non_blank)]
    content: str
    metadata: dict[str, str] = Field(default_factory=dict)
    priority: Annotated[
        int | None, AfterValidator(lambda v: v if v is None else _check_int32(v))
    ] = None


class _NoulQuestionModel(BaseModel):
    model_config = ConfigDict(strict=True)

    type: Literal["noul"]
    instructions: str | None = None
    criteria: Annotated[
        dict[str, str | None] | None, AfterValidator(_check_noul_criteria)
    ] = None

    @model_validator(mode="after")
    def _has_prompt(self) -> "_NoulQuestionModel":
        values = [self.instructions, *(self.criteria or {}).values()]
        if not any((v or "").strip() for v in values):
            raise ValueError("noul requires instructions or criteria")
        return self


class _ChoiceQuestionModel(BaseModel):
    model_config = ConfigDict(strict=True)

    type: Literal["choice"]
    instructions: str | None = None
    criteria: Annotated[
        dict[str, str | None], AfterValidator(_check_non_empty_key_map)
    ] = Field(min_length=2, max_length=255)


class _ScoreQuestionModel(BaseModel):
    model_config = ConfigDict(strict=True)

    type: Literal["score"]
    instructions: str | None = None
    criteria: list[Annotated[str, AfterValidator(_check_non_blank)]] = Field(
        min_length=2, max_length=10
    )


class _ThresholdsModel(BaseModel):
    model_config = ConfigDict(strict=True)

    accept: Annotated[float | None, AfterValidator(_check_threshold_value)] = None
    reject: Annotated[float | None, AfterValidator(_check_threshold_value)] = None


_chunks_adapter: TypeAdapter[list[_ChunkModel]] = TypeAdapter(list[_ChunkModel])
_question_adapter: TypeAdapter[
    _NoulQuestionModel | _ChoiceQuestionModel | _ScoreQuestionModel
] = TypeAdapter(_NoulQuestionModel | _ChoiceQuestionModel | _ScoreQuestionModel)
_thresholds_adapter: TypeAdapter[_ThresholdsModel] = TypeAdapter(_ThresholdsModel)


def validate_budget(value: int) -> int:
    if type(value) is not int or value < 1:
        raise ValidationError("invalid_budget")
    return value


def validate_chunks(chunks: list[ContextChunk]) -> None:
    if not isinstance(chunks, list):
        raise ValidationError("invalid_chunks")
    try:
        _chunks_adapter.validate_python(chunks)
    except PydanticValidationError as exc:
        raise ValidationError("invalid_chunk") from exc


def validate_questions(questions: Questions) -> None:
    if not isinstance(questions, dict) or not 1 <= len(questions) <= 100:
        raise ValidationError("invalid_questions")
    for key, question in questions.items():
        if not isinstance(key, str) or not key or not isinstance(question, dict):
            raise ValidationError("invalid_question")
        instructions = question.get("instructions")
        if instructions is not None and not isinstance(instructions, str):
            raise ValidationError("invalid_instructions")
        try:
            _question_adapter.validate_python(question)
        except PydanticValidationError as exc:
            kind = question.get("type")
            if kind in ("noul", "choice", "score") and any(
                err.get("loc", ())[:1] == ("criteria",) for err in exc.errors()
            ):
                raise ValidationError("invalid_criteria") from exc
            raise ValidationError("invalid_question") from exc


def validate_thresholds(layer: Any) -> Thresholds:
    if not isinstance(layer, dict):
        raise ValidationError("invalid_thresholds")
    # Pydantic strict float accepts int/float while rejecting bool and str.
    filtered: dict[str, Any] = {}
    for key in ("accept", "reject"):
        value = layer.get(key)
        if value is not None:
            if type(value) not in (int, float):
                raise ValidationError("invalid_thresholds")
            try:
                filtered[key] = float(value)
            except OverflowError as exc:
                raise ValidationError("invalid_thresholds") from exc
    try:
        parsed = _thresholds_adapter.validate_python(filtered)
    except PydanticValidationError as exc:
        raise ValidationError("invalid_thresholds") from exc
    result: Thresholds = {}
    if parsed.accept is not None:
        result["accept"] = parsed.accept
    if parsed.reject is not None:
        result["reject"] = parsed.reject
    return result
