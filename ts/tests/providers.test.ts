import { test, expect, vi, afterEach } from "vitest";
import { mkdtemp, symlink, writeFile, rm, mkdir } from "node:fs/promises";
import { tmpdir } from "node:os";
import { runInNewContext } from "node:vm";
import {
  inlineProvider,
  githubProvider,
  httpProvider,
  filesProvider,
  defineProvider,
  createDecisions,
  noul,
  packState,
  type Provider,
} from "../src/index.js";
afterEach(() => vi.unstubAllGlobals());
const run = async (p: Provider) => p.fetch({}, { signal: new AbortController().signal });
test("inline and custom", async () => {
  expect((await run(inlineProvider({ item: { z: 1, a: true } })))[0].content).toBe(
    '{\n  "a": true,\n  "z": 1\n}',
  );
  const engine = createDecisions({
    providers: [
      defineProvider({ name: "custom", fetch: () => [{ id: " ", content: "" }] }),
      inlineProvider({ test: "ok" }),
    ],
    adapter: {
      async decide() {
        return { calibrated: true, model: "x", answers: { q: { type: "refusal" } } };
      },
    },
  });
  const { metadata } = await engine.decide({ questions: { q: noul("ok?") } });
  expect(metadata.warnings[0].provider).toBe("custom");
  expect(metadata.providerStats.map((s) => s.status)).toEqual(["error", "ok"]);
});
test("html", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response("<style>bad</style><p>Hi &amp; &#65;</p><script>bad</script><div>there</div>", {
        headers: { "Content-Type": "text/html" },
      }),
  );
  expect((await run(httpProvider("https://test")))[0].content).toBe("Hi & A\nthere");
});
test("github targets", async () => {
  vi.stubGlobal("fetch", async () => Response.json({ title: "test", content: "SGk=" }));
  for (const [path, id] of [
    ["/issues/1", "issue-1"],
    ["/pull/2", "pr-2"],
    ["", "repo"],
    ["/readme", "readme"],
  ]) {
    const [chunk] = await run(githubProvider("https://github.com/a/b" + path));
    expect(chunk.id).toBe("github:a/b#" + id);
    if (path === "/readme") expect(chunk.content).toBe("Hi");
  }
});
test("glob deduplication, binary skip, UTF-8 and baseDir", async () => {
  const root = await mkdtemp(tmpdir() + "/decision-");
  try {
    const baseDir = root + "/base";
    await mkdir(baseDir + "/sub", { recursive: true });
    await writeFile(baseDir + "/sub/test", "x🚀");
    await writeFile(baseDir + "/bin", "a\0");
    await writeFile(root + "/outside", "secret");
    const read = (...paths: string[]) => run(filesProvider({ paths, baseDir, maxBytesPerFile: 3 }));
    expect(await read("**/*", "sub/test")).toEqual([
      { id: "file:sub/test", metadata: { path: "sub/test" }, content: "x" },
    ]);
    await symlink(root + "/outside", baseDir + "/link");
    await expect(read("link")).rejects.toThrow();
    await expect(read("../outside")).rejects.toThrow();
  } finally {
    await rm(root, { recursive: true });
  }
});
test("concurrent results retain registration order; raw state is opt-in", async () => {
  let release!: () => void;
  const gate = new Promise<void>((resolve) => {
    release = resolve;
  });
  const traces: unknown[] = [];
  const engine = createDecisions({
    providers: [
      defineProvider({
        name: "first",
        async fetch() {
          await gate;
          return [{ id: "first", content: "a", metadata: { "🚀": "last", "\uE000": "before" } }];
        },
      }),
      defineProvider({
        name: "second",
        fetch() {
          release();
          return [{ id: "second", content: "b" }];
        },
      }),
    ],
    adapter: {
      async decide() {
        return { model: "mock", calibrated: true, answers: { q: { type: "noul", noul: 1 } } };
      },
    },
    includeRawStateInTrace: true,
    onTrace(t) {
      traces.push(t);
    },
  });
  const { metadata } = await engine.decide({ questions: { q: noul("ok?") } });
  expect(metadata.providerStats.map((s) => s.name)).toEqual(["first", "second"]);
  expect(traces[0]).toMatchObject({
    state: "### [first] first\n\uE000: before\n🚀: last\na\n\n### [second] second\nb",
  });
});
const refusing = {
  async decide() {
    return { model: "x", calibrated: true, answers: { q: { type: "refusal" as const } } };
  },
};
test("optional provider rejects invalid metadata before packing", async () => {
  const providers = [null, [], new Date(), { a: 1 }].map((metadata, i) =>
    inlineProvider([{ id: String(i), content: "", metadata: metadata as never }]),
  );
  const { metadata } = await createDecisions({ providers, adapter: refusing }).decide({
    questions: { q: noul("ok") },
  });
  expect(metadata.warnings.map((w) => w.code)).toEqual(providers.map(() => "error"));
});
test("pending providers use a referenced timer and abort on timeout", async () => {
  const timers = vi.spyOn(globalThis, "setTimeout");
  try {
    let seen: AbortSignal | undefined;
    const provider: Provider = {
      name: "slow",
      timeoutMs: 30,
      fetch(_, { signal }) {
        seen = signal;
        return new Promise(() => {});
      },
    };
    const result = createDecisions({ providers: [provider], adapter: refusing }).decide({
      questions: { q: noul("ok") },
    });
    const timer = timers.mock.results[0]?.value;
    expect(timer?.hasRef()).toBe(true);
    expect((await result).metadata.warnings[0].code).toBe("timeout");
    expect(seen?.aborted).toBe(true);
  } finally {
    timers.mockRestore();
  }
});
test("HTML preserves comparisons, ignores quoted delimiters and decodes once", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(
        `<p>5 < 10 and 20 > 15</p><!-- > ignored --><span title="a > b" data-x='>'>hi</span><ScRiPt>if(a<b) bad()</SCRIPT><style>bad</style><NOSCRIPT>bad</noscript><br>&copy;&nbsp;&mdash;&ndash;&hellip;&euro;&#39;&#x1f600;&amp;lt;`,
        { headers: { "Content-Type": "text/html" } },
      ),
  );
  expect((await run(httpProvider("https://test")))[0].content).toBe(
    "5 < 10 and 20 > 15\nhi\n© —–…€'😀&lt;",
  );
});
test.each(["script", "style", "noscript"])("self-closing %s preserves body text", async (tag) => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response(
        `<html><head><${tag} src="/app.js" /></head><body><p>Database primary is down</p></body></html>`,
        { headers: { "Content-Type": "application/xhtml+xml" } },
      ),
  );
  expect((await run(httpProvider("https://test")))[0].content).toBe("Database primary is down");
});
test("invalid GitHub segments never reach fetch", async () => {
  const mock = vi.fn(async () => Response.json({}));
  vi.stubGlobal("fetch", mock);
  for (const segment of ["", ".", "..", "a/b", "a b", "%2e%2e", "a\\b"]) {
    for (const [owner, repo] of [
      [segment, "user"],
      ["user", segment],
    ]) {
      await expect(run(githubProvider({ owner, repo, type: "repo" }))).rejects.toThrow(/GitHub/);
      await expect(
        run(githubProvider(`https://github.com/${owner}/${repo}/readme`)),
      ).rejects.toThrow(/GitHub/);
    }
  }
  expect(mock).not.toHaveBeenCalled();
});
test("GitHub renders repositories, discussions and changed files", async () => {
  const responses: Record<string, unknown> = {
    "": {
      full_name: "a/b",
      description: "Example",
      language: "Go",
      stargazers_count: 0,
      default_branch: "main",
    },
    "/issues/1": { title: "Bug", body: "Details" },
    "/issues/1/comments": [{ user: { login: "dev" }, body: "Confirmed" }],
    "/pulls/2": { title: "Fix", body: "Patch" },
    "/pulls/2/files": [{ filename: "main.go", status: "modified", additions: 2, deletions: 1 }],
    "/readme": { content: "SGk=" },
  };
  vi.stubGlobal("fetch", async (url: string, init: RequestInit) => {
    expect(new Headers(init.headers).get("Accept")).toBe("application/vnd.github+json");
    return Response.json(responses[url.slice("https://api.github.com/repos/a/b".length)]);
  });
  for (const [path, expected] of [
    ["", "# a/b\n\nExample\n\nLanguage: Go\nStars: 0\nDefault branch: main"],
    ["/issues/1", "# Bug\n\nDetails\n\n## Comments\n\n- dev: Confirmed"],
    ["/pull/2", "# Fix\n\nPatch\n\n## Files\n\n- main.go (modified, +2/-1)"],
    ["/readme", "Hi"],
  ]) {
    const url = "https://github.com/a/b" + path;
    expect(
      (await run(githubProvider(url, { includeComments: true, includeFiles: true })))[0].content,
    ).toBe(expected);
    expect((await run(githubProvider(url)))[0].content).toBe(expected.split("\n\n## ")[0]);
  }
});
test("HTML decodes standard named entities and packer accepts cross-realm plain metadata", async () => {
  vi.stubGlobal(
    "fetch",
    async () =>
      new Response("<p>Espa&ntilde;a: a &le; b &rarr; c &amp; d</p><p>&NotEqualTilde;</p>", {
        headers: { "content-type": "text/html; charset=utf-8" },
      }),
  );
  expect((await run(httpProvider("https://example.invalid/entities")))[0].content).toBe(
    "España: a ≤ b → c & d\n\u2242\u0338",
  );

  const crossRealmMeta = runInNewContext('JSON.parse(\'{"source":"vm"}\')') as Record<
    string,
    string
  >;
  const packed = packState([
    { name: "inline", chunks: [{ id: "c1", content: "ok", metadata: crossRealmMeta }] },
  ]);
  expect(packed.state).toContain("source: vm\nok");
});
