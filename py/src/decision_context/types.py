import re
from dataclasses import dataclass
from typing import Any, Literal, NotRequired, TypedDict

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


def priority_valid(v: object) -> bool:
    return type(v) is int and -(2**31) <= v < 2**31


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
            or not priority_valid(self.priority)
            or type(self.timeout_ms) is not int
            or not 0 <= self.timeout_ms < 2**64
            or type(self.required) is not bool
        ):
            raise ValueError("invalid_provider")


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


def validate_chunks(chunks: list[ContextChunk]) -> None:
    if not isinstance(chunks, list):
        raise ValueError("invalid_chunks")
    for c in chunks:
        if (
            not isinstance(c, dict)
            or not isinstance(c.get("id"), str)
            or not c["id"].strip()
            or not isinstance(c.get("content"), str)
        ):
            raise ValueError("invalid_chunk")
        m = c.get("metadata", {})
        if (
            not isinstance(m, dict)
            or any(not isinstance(x, str) for pair in m.items() for x in pair)
            or (c.get("priority") is not None and not priority_valid(c["priority"]))
        ):
            raise ValueError("invalid_chunk")


def validate(questions: Questions) -> None:
    if not isinstance(questions, dict) or not 1 <= len(questions) <= 100:
        raise ValueError("invalid_questions")
    for k, q in questions.items():
        if not isinstance(k, str) or not k or not isinstance(q, dict):
            raise ValueError("invalid_question")
        t, c, i = q.get("type"), q.get("criteria"), q.get("instructions")
        if i is not None and not isinstance(i, str):
            raise ValueError("invalid_instructions")
        if t == "score":
            valid = (
                isinstance(c, list)
                and 2 <= len(c) <= 10
                and all(isinstance(x, str) and x.strip() for x in c)
            )
        else:
            if t == "noul" and c is None:
                c = {}
            if not isinstance(c, dict) or any(
                not isinstance(x, str)
                or not x
                or (v is not None and not isinstance(v, str))
                for x, v in c.items()
            ):
                raise ValueError("invalid_criteria")
            valid = (t == "choice" and 2 <= len(c) <= 255) or (
                t == "noul"
                and set(c) <= {"true", "false"}
                and any((v or "").strip() for v in [i, *c.values()])
            )
        if not valid:
            raise ValueError("invalid_question")


def _question(
    kind: str, instructions: str | None, criteria: Any, thresholds: Thresholds | None
) -> Obj:
    q: Obj = {"type": kind, "instructions": instructions, "criteria": criteria}
    if thresholds is not None:
        q["thresholds"] = thresholds
    validate({"q": q})
    return q


def noul(
    instructions: str,
    *,
    criteria: dict[str, str | None] | None = None,
    thresholds: Thresholds | None = None,
) -> Obj:
    if not isinstance(instructions, str) or not instructions.strip():
        raise ValueError("invalid_instructions")
    return _question("noul", instructions, criteria, thresholds)


def choice(
    criteria: dict[str, str | None],
    instructions: str | None = None,
    *,
    thresholds: Thresholds | None = None,
) -> Obj:
    return _question("choice", instructions, criteria, thresholds)


def score(
    criteria: list[str],
    instructions: str | None = None,
    *,
    thresholds: Thresholds | None = None,
) -> Obj:
    return _question("score", instructions, criteria, thresholds)


def replace_surrogates(text: str) -> str:
    return re.sub(r"[\ud800-\udfff]", "�", text)


def canonical(questions: Questions) -> Questions:
    result = {}
    for name, q in questions.items():
        t, c = q["type"], q.get("criteria")
        if t == "choice":
            c = {k: v or None for k, v in q["criteria"].items()}
        if t == "noul":
            c = {k: c.get(k) for k in ("true", "false")} if c else None
        result[name] = {"type": t, "criteria": c, "instructions": q.get("instructions")}
    return result
