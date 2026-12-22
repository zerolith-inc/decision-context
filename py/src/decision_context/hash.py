import hashlib
import json
import re

from .types import Questions

_SURROGATES = re.compile(r"[\ud800-\udfff]")


def replace_surrogates(text: str) -> str:
    return _SURROGATES.sub("\ufffd", text)


def wire_questions(questions: Questions) -> Questions:
    result: Questions = {}
    for name, question in questions.items():
        kind = question["type"]
        criteria = question.get("criteria")
        if kind == "choice":
            criteria = {
                key: value or None for key, value in question["criteria"].items()
            }
        elif kind == "noul":
            criteria = (
                {key: criteria.get(key) for key in ("true", "false")}
                if criteria
                else None
            )
        result[name] = {
            "type": kind,
            "criteria": criteria,
            "instructions": question.get("instructions"),
        }
    return result


def compute_input_hash(state: str, questions: Questions) -> str:
    canonical = json.dumps(
        {"state": state, "questions": wire_questions(questions)},
        sort_keys=True,
        separators=(",", ":"),
        ensure_ascii=False,
    )
    return hashlib.sha256(replace_surrogates(canonical).encode("utf-8")).hexdigest()
