from dataclasses import dataclass
from typing import Any, Literal, NotRequired, TypedDict

from .errors import ValidationError

Obj = dict[str, Any]
Questions = dict[str, Obj]
Thresholds = dict[str, float]


class NoulAnswer(TypedDict):
    type: Literal["noul"]
    noul: float


class ChoiceAnswer(TypedDict):
    type: Literal["choice"]
    choice: str
    probabilities: dict[str, float]
    confidence: float


class ScoreAnswer(TypedDict):
    type: Literal["score"]
    score: float
    probabilities: dict[str, float]
    confidence: float


class RefusalAnswer(TypedDict):
    type: Literal["refusal"]
    reason: NotRequired[str]


RawAnswer = NoulAnswer | ChoiceAnswer | ScoreAnswer | RefusalAnswer


class RoutedAnswer(TypedDict):
    status: Literal["accepted", "rejected", "uncertain", "refusal"]
    thresholds: Thresholds
    answer: RawAnswer


class ContextChunk(TypedDict):
    id: str
    content: str
    metadata: NotRequired[dict[str, str]]
    priority: NotRequired[int | None]


class ProviderStat(TypedDict):
    name: str
    stage: int
    status: str
    chunkCount: int
    latencyMs: int
    error: NotRequired[str]


class ProviderWarning(TypedDict):
    provider: str
    stage: int
    code: str
    message: str


class StateStats(TypedDict):
    charCount: int
    maxChars: int
    includedChunks: list[str]
    truncatedChunks: list[str]
    droppedChunks: list[str]


class DecisionTrace(TypedDict):
    traceVersion: str
    timestamp: str
    inputHash: str
    model: str
    calibrated: bool
    escalated: bool
    stateStats: StateStats
    providerStats: list[ProviderStat]
    answers: dict[str, RawAnswer]
    latencyMs: int
    stage1LatencyMs: int
    stage2LatencyMs: int | None
    state: NotRequired[str]


class Distribution(TypedDict):
    total: int
    counts: dict[str, int]
    rates: dict[str, float]


class ReplayReport(TypedDict):
    thresholds: Thresholds
    totalTraces: int
    uncalibratedTraces: int
    totalAnswers: int
    counts: dict[str, int]
    rates: dict[str, float]
    byQuestion: dict[str, Distribution]


def is_int32(value: object) -> bool:
    return type(value) is int and -(2**31) <= value < 2**31


@dataclass(frozen=True)
class ProviderConfig:
    name: str
    priority: int = 0
    timeout_ms: int = 5000
    required: bool = False

    def __post_init__(self) -> None:
        if (
            not isinstance(self.name, str)
            or not self.name
            or not is_int32(self.priority)
            or type(self.timeout_ms) is not int
            or not 0 <= self.timeout_ms < 2**64
            or type(self.required) is not bool
        ):
            raise ValidationError("invalid_provider")


def _build_question(
    kind: str,
    instructions: str | None,
    criteria: Any,
    thresholds: Thresholds | None,
) -> Obj:
    from .schemas import validate_questions

    question: Obj = {"type": kind, "instructions": instructions, "criteria": criteria}
    if thresholds is not None:
        question["thresholds"] = thresholds
    validate_questions({"q": question})
    return question


def noul(
    instructions: str,
    *,
    criteria: dict[str, str | None] | None = None,
    thresholds: Thresholds | None = None,
) -> Obj:
    if not isinstance(instructions, str) or not instructions.strip():
        raise ValidationError("invalid_instructions")
    return _build_question("noul", instructions, criteria, thresholds)


def choice(
    criteria: dict[str, str | None],
    instructions: str | None = None,
    *,
    thresholds: Thresholds | None = None,
) -> Obj:
    return _build_question("choice", instructions, criteria, thresholds)


def score(
    criteria: list[str],
    instructions: str | None = None,
    *,
    thresholds: Thresholds | None = None,
) -> Obj:
    return _build_question("score", instructions, criteria, thresholds)
