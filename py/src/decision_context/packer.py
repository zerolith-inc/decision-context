from .types import ContextChunk, ProviderConfig, StateStats, validate_chunks

Output = tuple[ProviderConfig, list[ContextChunk]]
SUFFIX = "\n...[truncated]"


def normalize(s: str) -> str:
    return s.replace("\r\n", "\n").replace("\r", "\n")


def clean(s: str) -> str:
    return normalize(s).replace("\n", " ")


def budget(n: int) -> int:
    if type(n) is not int or n < 1:
        raise ValueError("invalid_budget")
    return n


def pack_state(outputs: list[Output], max_chars: int = 24000) -> tuple[str, StateStats]:
    remaining = budget(max_chars)
    unique: dict[str, tuple[int, int, int, str, ContextChunk]] = {}
    for i, (p, chunks) in enumerate(outputs):
        validate_chunks(chunks)
        for j, c in enumerate(chunks):
            priority = c.get("priority")
            rank = -(p.priority if priority is None else priority)
            if c["id"] not in unique or rank < unique[c["id"]][0]:
                unique[c["id"]] = (rank, i, j, p.name, c)
    stats: StateStats = {
        "charCount": 0,
        "maxChars": max_chars,
        "includedChunks": [],
        "truncatedChunks": [],
        "droppedChunks": [],
    }
    parts: list[str] = []
    for _, _, _, name, c in sorted(unique.values(), key=lambda x: x[:3]):
        key = c["id"]
        header = ("\n\n" if parts else "") + f"### [{clean(name)}] {clean(key)}\n"
        header += "".join(
            f"{clean(k)}: {clean(v)}\n"
            for k, v in sorted(c.get("metadata", {}).items())
        )
        body = normalize(c["content"])
        space = remaining - len(header)
        if len(body) <= space:
            stats["includedChunks"].append(key)
        elif space > len(SUFFIX):
            body = body[: space - len(SUFFIX)] + SUFFIX
            stats["truncatedChunks"].append(key)
        else:
            stats["droppedChunks"].append(key)
            continue
        parts.append(header + body)
        remaining -= len(parts[-1])
    stats["charCount"] = max_chars - remaining
    return "".join(parts), stats
