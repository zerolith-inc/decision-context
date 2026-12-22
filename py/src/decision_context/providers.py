import asyncio
import base64
import glob
import json
import os
import re
from collections.abc import AsyncIterator, Awaitable, Callable
from contextlib import asynccontextmanager
from dataclasses import dataclass
from html.parser import HTMLParser
from pathlib import Path
from typing import Any, ClassVar
from urllib.parse import urlsplit

import httpx

from .types import ContextChunk, Obj, ProviderConfig

Fetch = Callable[[Any], Awaitable[list[ContextChunk]]]


@dataclass(frozen=True)
class Provider:
    config: ProviderConfig
    fetch: Fetch


def provider(
    *, name: str, priority: int = 0, timeout_ms: int = 5000, required: bool = False
) -> Callable[[Fetch], Provider]:
    config = ProviderConfig(name, priority, timeout_ms, required)
    return lambda fn: Provider(config, fn)


def inline_provider(
    values: Obj | list[ContextChunk], *, timeout_ms: int = 1000, **options: Any
) -> Provider:
    @provider(name=options.pop("name", "inline"), timeout_ms=timeout_ms, **options)
    async def fetch(_: Any) -> list[ContextChunk]:
        if isinstance(values, list):
            return values
        return [
            {
                "id": k,
                "content": v
                if isinstance(v, str)
                else json.dumps(v, sort_keys=True, ensure_ascii=False, indent=2),
            }
            for k, v in values.items()
        ]

    return fetch


@asynccontextmanager
async def session(
    client: httpx.AsyncClient | None, transport: httpx.AsyncBaseTransport | None
) -> AsyncIterator[httpx.AsyncClient]:
    if client is not None:
        yield client
    else:
        async with httpx.AsyncClient(transport=transport, timeout=None) as owned:
            yield owned


class HTMLText(HTMLParser):
    blocks: ClassVar[set[str]] = {
        "address",
        "article",
        "aside",
        "blockquote",
        "br",
        "div",
        "dl",
        "dt",
        "dd",
        "fieldset",
        "footer",
        "form",
        "h1",
        "h2",
        "h3",
        "h4",
        "h5",
        "h6",
        "header",
        "hr",
        "li",
        "main",
        "nav",
        "ol",
        "p",
        "pre",
        "section",
        "table",
        "td",
        "th",
        "tr",
        "ul",
    }
    hidden = frozenset({"script", "style", "noscript"})

    def __init__(self) -> None:
        super().__init__()
        self.depth = 0
        self.parts: list[str] = []

    def handle_starttag(self, tag: str, attrs: list[tuple[str, str | None]]) -> None:
        if tag in self.hidden:
            self.depth += 1
        if not self.depth and tag in self.blocks:
            self.parts.append("\n")

    def handle_endtag(self, tag: str) -> None:
        if tag in self.hidden:
            self.depth = max(0, self.depth - 1)
        if not self.depth and tag in self.blocks:
            self.parts.append("\n")

    def handle_data(self, data: str) -> None:
        if not self.depth:
            self.parts.append(re.sub(r"\s+", " ", data))

    def extract(self, text: str) -> str:
        self.feed(text)
        self.close()
        return "\n".join(
            " ".join(line.split())
            for line in "".join(self.parts).splitlines()
            if line.strip()
        )


def http_provider(
    url: str,
    *,
    method: str = "GET",
    headers: dict[str, str] | None = None,
    body: str | bytes | None = None,
    id: str | None = None,
    extract_text: bool = True,
    max_bytes: int = 2 * 1024**2,
    client: httpx.AsyncClient | None = None,
    transport: httpx.AsyncBaseTransport | None = None,
    **options: Any,
) -> Provider:
    if max_bytes < 1:
        raise ValueError("invalid_max_bytes")

    @provider(name="http", **options)
    async def fetch(_: Any) -> list[ContextChunk]:
        async with (
            session(client, transport) as http,
            http.stream(method, url, headers=headers, content=body) as r,
        ):
            r.raise_for_status()
            mime = r.headers.get("content-type", "")
            buf = bytearray()
            async for part in r.aiter_bytes():
                buf.extend(part[: max_bytes - len(buf)])
                if len(buf) >= max_bytes:
                    break
            text = buf.decode(r.encoding or "utf-8", "replace")
            if extract_text and mime.split(";")[0].strip().lower() in {
                "text/html",
                "application/xhtml+xml",
            }:
                text = HTMLText().extract(text)
            return [
                {
                    "id": id if id is not None else url,
                    "content": text,
                    "metadata": {
                        "url": url,
                        "status": str(r.status_code),
                        "content_type": mime,
                    },
                }
            ]

    return fetch


def github_provider(
    target: str | Obj | None = None,
    *,
    owner: str = "",
    repo: str = "",
    kind: str = "repo",
    number: int | None = None,
    token: str | None = None,
    include_comments: bool = False,
    include_files: bool = False,
    api_base_url: str = "https://api.github.com",
    timeout_ms: int = 8000,
    client: httpx.AsyncClient | None = None,
    transport: httpx.AsyncBaseTransport | None = None,
    **options: Any,
) -> Provider:
    if isinstance(target, dict):
        owner, repo, kind, number = (
            target["owner"],
            target["repo"],
            target.get("kind") or target.get("type") or "repo",
            target.get("number"),
        )
    elif target:
        u = urlsplit(target)
        if u.hostname != "github.com":
            raise ValueError("invalid_github_url")
        owner, repo, *tail = u.path.strip("/").split("/")
        if tail and tail[0] in ("issues", "pull") and len(tail) >= 2:
            kind = "issue" if tail[0] == "issues" else "pull"
            number = int(tail[1])
        elif u.fragment.lower() == "readme" or (
            tail and tail[-1].lower() in ("readme", "readme.md")
        ):
            kind = "readme"
        elif tail:
            raise ValueError("invalid_github_url")
    if not all(
        re.fullmatch(r"[\w.-]+", v) and v not in (".", "..") for v in (owner, repo)
    ):
        raise ValueError("invalid_repo")
    if kind in ("issue", "pull") and (type(number) is not int or number < 1):
        raise ValueError("invalid_number")
    suffix, label = {
        "issue": (f"/issues/{number}", f"issue-{number}"),
        "pull": (f"/pulls/{number}", f"pr-{number}"),
        "repo": ("", "repo"),
        "readme": ("/readme", "readme"),
    }[kind]
    url = f"{api_base_url.rstrip('/')}/repos/{owner}/{repo}{suffix}"
    headers = {
        "Accept": "application/vnd.github+json",
        "User-Agent": "decision-context/0.1",
        "X-GitHub-Api-Version": "2022-11-28",
    }
    key = os.getenv("GITHUB_TOKEN") if token is None else token
    if key:
        headers["Authorization"] = "Bearer " + key

    @provider(name="github", timeout_ms=timeout_ms, **options)
    async def fetch(_: Any) -> list[ContextChunk]:
        async with session(client, transport) as http:
            data = (await http.get(url, headers=headers)).raise_for_status().json()
            if kind == "readme":
                text = base64.b64decode(data["content"]).decode("utf-8", "replace")
            elif kind == "repo":
                name = data.get("full_name") or f"{owner}/{repo}"
                text = f"# {name}\n\n{data.get('description') or ''}".rstrip()
                fields = [
                    ("Language", "language"),
                    ("Stars", "stargazers_count"),
                    ("Default branch", "default_branch"),
                ]
                details = [
                    f"- {label}: {data[key]}"
                    for label, key in fields
                    if data.get(key) is not None
                ]
                if details:
                    text += "\n\n" + "\n".join(details)
            else:
                text = f"# {data['title']}\n\n{data.get('body') or ''}".rstrip()
                if kind == "issue" and include_comments:
                    comments = (
                        (await http.get(url + "/comments", headers=headers))
                        .raise_for_status()
                        .json()
                    )
                    if comments:
                        text += "\n\n## Comments\n\n" + "\n".join(
                            f"- {(c.get('user') or {}).get('login', 'unknown')}: {c.get('body') or ''}"
                            for c in comments
                        )
                if kind == "pull" and include_files:
                    files = (
                        (await http.get(url + "/files", headers=headers))
                        .raise_for_status()
                        .json()
                    )
                    if files:
                        text += "\n\n## Files\n\n" + "\n".join(
                            f"- {f['filename']} ({f['status']}, +{f['additions']}/-{f['deletions']})"
                            for f in files
                        )
        return [
            {
                "id": f"github:{owner}/{repo}#{label}",
                "content": text,
                "metadata": {"url": data.get("html_url") or url},
            }
        ]

    return fetch


def files_provider(
    paths: list[str | Path],
    *,
    base_dir: str | Path | None = None,
    max_bytes_per_file: int = 512 * 1024,
    **options: Any,
) -> Provider:
    root = Path(base_dir or ".").resolve()
    if max_bytes_per_file < 1:
        raise ValueError("invalid_max_bytes")

    def check(path: Path) -> None:
        if base_dir is not None and not path.resolve().is_relative_to(root):
            raise ValueError("outside_base_dir")

    def read() -> list[ContextChunk]:
        files: dict[str, Path] = {}
        for pattern in paths:
            p = root / pattern
            check(p)
            for path in (
                map(Path, glob.iglob(str(p), recursive=True))
                if glob.has_magic(str(p))
                else [p]
            ):
                check(path)
                if path.is_dir():
                    continue
                key = (
                    path.relative_to(root)
                    if not Path(pattern).is_absolute() or base_dir is not None
                    else path
                ).as_posix()
                files[os.path.normpath(key).replace(os.sep, "/")] = path.resolve()
        chunks: list[ContextChunk] = []
        for key, path in sorted(files.items()):
            with path.open("rb") as f:
                raw = f.read(max_bytes_per_file)
            if b"\0" not in raw:
                chunks.append(
                    {
                        "id": "file:" + key,
                        "content": raw.decode("utf-8", "ignore"),
                        "metadata": {"path": key},
                    }
                )
        return chunks

    @provider(name="files", **options)
    async def fetch(_: Any) -> list[ContextChunk]:
        return await asyncio.to_thread(read)

    return fetch
