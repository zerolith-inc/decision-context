from .schemas import validate_budget, validate_chunks
from .types import ContextChunk, ProviderConfig, StateStats

Output = tuple[ProviderConfig, list[ContextChunk]]
TRUNCATION_SUFFIX = "\n...[truncated]"


def _normalize_body(text: str) -> str:
    return text.replace("\r\n", "\n").replace("\r", "\n")


def _sanitize_header(text: str) -> str:
    return _normalize_body(text).replace("\n", " ")


def _format_header(provider_name: str, chunk: ContextChunk, *, has_prefix: bool) -> str:
    sep = "\n\n" if has_prefix else ""
    lines = [
        f"{sep}### [{_sanitize_header(provider_name)}] {_sanitize_header(chunk['id'])}\n"
    ]
    metadata = chunk.get("metadata") or {}
    for key in sorted(metadata):
        lines.append(f"{_sanitize_header(key)}: {_sanitize_header(metadata[key])}\n")
    return "".join(lines)


def pack_state(outputs: list[Output], max_chars: int = 24000) -> tuple[str, StateStats]:
    remaining = validate_budget(max_chars)
    unique: dict[str, tuple[int, int, int, str, ContextChunk]] = {}
    for provider_idx, (config, chunks) in enumerate(outputs):
        validate_chunks(chunks)
        for chunk_idx, chunk in enumerate(chunks):
            priority = chunk.get("priority")
            effective = config.priority if priority is None else priority
            rank = -effective
            chunk_id = chunk["id"]
            if chunk_id not in unique or rank < unique[chunk_id][0]:
                unique[chunk_id] = (rank, provider_idx, chunk_idx, config.name, chunk)

    stats: StateStats = {
        "charCount": 0,
        "maxChars": max_chars,
        "includedChunks": [],
        "truncatedChunks": [],
        "droppedChunks": [],
    }
    parts: list[str] = []
    for _, _, _, provider_name, chunk in sorted(
        unique.values(), key=lambda entry: entry[:3]
    ):
        chunk_id = chunk["id"]
        header = _format_header(provider_name, chunk, has_prefix=bool(parts))
        body = _normalize_body(chunk["content"])
        available = remaining - len(header)
        if len(body) <= available:
            stats["includedChunks"].append(chunk_id)
        elif available > len(TRUNCATION_SUFFIX):
            body = body[: available - len(TRUNCATION_SUFFIX)] + TRUNCATION_SUFFIX
            stats["truncatedChunks"].append(chunk_id)
        else:
            stats["droppedChunks"].append(chunk_id)
            continue
        piece = header + body
        parts.append(piece)
        remaining -= len(piece)

    stats["charCount"] = max_chars - remaining
    return "".join(parts), stats
