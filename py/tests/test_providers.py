import asyncio
from pathlib import Path
from typing import Any

import httpx
import pytest

import decision_context as dc


async def test_files(tmp_path: Path) -> None:
    base = tmp_path / "base"
    base.mkdir()
    (base / "a").write_text("a😀")
    (base / "b").write_bytes(b"x\0")
    (tmp_path / "outside").write_text("secret")
    p = dc.files_provider(["**/*", "a"], base_dir=base, max_bytes_per_file=3)
    assert await p.fetch(None) == [
        {"id": "file:a", "content": "a", "metadata": {"path": "a"}}
    ]
    (base / "link").symlink_to(tmp_path / "outside")
    for path in ("link", "../outside", "**/*"):
        with pytest.raises(ValueError):
            await dc.files_provider([path], base_dir=base).fetch(None)


async def test_http() -> None:
    def reply(r: httpx.Request) -> httpx.Response:
        assert r.method == "POST" and r.content == b"x"
        return httpx.Response(
            200,
            headers={"content-type": "text/html"},
            text='<p>hi &amp; &#65;</p><!--foo--><script>test</script><noscript>skip</noscript><style>x</style><script src="/app.js" /><div>end</div>',
        )

    p = dc.http_provider(
        "https://example.org",
        method="POST",
        body="x",
        transport=httpx.MockTransport(reply),
    )
    assert (await p.fetch(None))[0]["content"] == "hi & A\nend"
    assert (await dc.inline_provider({"a": {"b": 2, "a": 1}}).fetch(None))[0][
        "content"
    ].startswith('{\n  "a"')


@pytest.mark.parametrize(
    "path,api,id",
    [
        ("issues/2", "issues/2", "issue-2"),
        ("pull/1", "pulls/1", "pr-1"),
        ("", "", "repo"),
        ("readme", "readme", "readme"),
    ],
)
async def test_github(path: str, api: str, id: str) -> None:
    def reply(r: httpx.Request) -> httpx.Response:
        assert r.url.path == ("/repos/o/r/" + api).rstrip("/")
        assert r.headers["Authorization"] == "Bearer test"
        assert r.headers["Accept"] == "application/vnd.github+json"
        return httpx.Response(
            200, json={"content": "aGk=", "encoding": "base64", "title": "test"}
        )

    p = dc.github_provider(
        "https://github.com/o/r/" + path,
        token="test",
        transport=httpx.MockTransport(reply),
    )
    c = (await p.fetch(None))[0]
    assert c["id"] == "github:o/r#" + id
    if id == "readme":
        assert c["content"] == "hi"


async def test_parallel() -> None:
    event = asyncio.Event()

    @dc.provider(name="slow", timeout_ms=5)
    async def slow(_: Any) -> list[dc.ContextChunk]:
        await asyncio.Event().wait()
        return []

    @dc.provider(name="first")
    async def first(_: Any) -> list[dc.ContextChunk]:
        await event.wait()
        return [{"id": "a", "content": "first"}]

    @dc.provider(name="last")
    async def last(_: Any) -> list[dc.ContextChunk]:
        event.set()
        return [{"id": "a", "content": "last"}]

    @dc.define_adapter
    async def decide(req: dict[str, Any]) -> dict[str, Any]:
        assert req["state"] == "### [first] a\nfirst"
        return {"model": "m", "calibrated": True, "answers": {"a": {"noul": 1}}}

    result = await dc.create_decisions(decide, providers=[first, slow, last]).decide(
        {"a": dc.noul("ok?")}
    )
    assert [p["name"] for p in result["metadata"]["providerStats"]] == [
        "first",
        "slow",
        "last",
    ]
    assert result["metadata"]["warnings"][0]["code"] == "timeout"


async def test_html_comparisons() -> None:
    def reply(_: httpx.Request) -> httpx.Response:
        return httpx.Response(
            200,
            headers={"content-type": "text/html"},
            text='5 < 10 and 20 > 15 <span title="a > b">hello</span> &amp; &copy; &#65;',
        )

    provider = dc.http_provider("https://test", transport=httpx.MockTransport(reply))
    assert (await provider.fetch(None))[0][
        "content"
    ] == "5 < 10 and 20 > 15 hello & © A"


@pytest.mark.parametrize(
    "kind,expected",
    [
        (
            "repo",
            "# o/r\n\nAbout\n\n- Language: Python\n- Stars: 0\n- Default branch: main",
        ),
        ("issue", "# Title\n\nBody\n\n## Comments\n\n- alice: Hello"),
        ("pull", "# Title\n\nBody\n\n## Files\n\n- a.py (modified, +2/-1)"),
    ],
)
async def test_github_markdown(kind: str, expected: str) -> None:
    def reply(r: httpx.Request) -> httpx.Response:
        assert r.headers["Accept"] == "application/vnd.github+json"
        if r.url.path == "/repos/o/r/issues/1/comments":
            return httpx.Response(
                200, json=[{"user": {"login": "alice"}, "body": "Hello"}]
            )
        if r.url.path == "/repos/o/r/pulls/1/files":
            return httpx.Response(
                200,
                json=[
                    {
                        "filename": "a.py",
                        "status": "modified",
                        "additions": 2,
                        "deletions": 1,
                    }
                ],
            )
        return httpx.Response(
            200,
            json={
                "title": "Title",
                "body": "Body",
                "full_name": "o/r",
                "description": "About",
                "language": "Python",
                "stargazers_count": 0,
                "default_branch": "main",
                "events_url": "omit",
            },
        )

    provider = dc.github_provider(
        owner="o",
        repo="r",
        kind=kind,
        number=1,
        include_comments=True,
        include_files=True,
        transport=httpx.MockTransport(reply),
    )
    assert (await provider.fetch(None))[0]["content"] == expected
