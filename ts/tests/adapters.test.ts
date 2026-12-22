import { afterEach, test, expect, vi, expectTypeOf } from "vitest";
import {
  choice,
  noul,
  score,
  createDecisions,
  typesafeAdapter,
  cloudflareAdapter,
  vercelAdapter,
  openrouterAdapter,
  orcarouterAdapter,
  openaiCompatAdapter,
  defineAdapter,
  type DecisionTrace,
} from "../src/index.js";
afterEach(() => vi.unstubAllGlobals());
const questions = {
  team: choice({ billing: "payments", infra: "servers" }),
  sev: score(["low", "mid", "high"] as const),
  urgent: noul("urgent?", { thresholds: { accept: 0.9 } }),
};
const answers = {
  team: { choice: "infra", scores: { billing: 0.1, infra: 0.9 } },
  sev: { score: 2, probabilities: { low: 0, mid: 0, high: 1 } },
  urgent: { noul: 1 },
};
for (const factory of [
  typesafeAdapter,
  cloudflareAdapter,
  vercelAdapter,
  openrouterAdapter,
  orcarouterAdapter,
])
  test(factory.name, async () => {
    const mock = vi
      .fn()
      .mockResolvedValueOnce(new Response("", { status: 429, headers: { "Retry-After": "0" } }))
      .mockResolvedValueOnce(
        Response.json(
          factory === cloudflareAdapter ? { success: true, result: { answers } } : { answers },
        ),
      );
    vi.stubGlobal("fetch", mock);
    const traces: DecisionTrace[] = [];
    const result = await createDecisions({
      adapter: factory({ apiKey: "key", accountId: "abc" }),
      onTrace: (t) => {
        traces.push(t);
      },
    }).decide({ questions, chunks: [{ id: "1", content: "a\0b" }] });
    expect(mock).toHaveBeenCalledTimes(2);
    expect(mock.mock.calls[1][0]).toMatch(
      factory === cloudflareAdapter ? /abc\/ai\/run\/@cf\/typesafe\/jev$/ : /\/v1\/systemone$/,
    );
    const body = JSON.parse(mock.mock.calls[1][1].body);
    expect(body.state).toContain("a b");
    expect(body.questions.urgent).not.toHaveProperty("thresholds");
    expect(traces[0]).not.toHaveProperty("state");
    expect(result.calibrated).toBe(true);
    const { team, sev, urgent } = result.answers;
    if (team.status !== "refusal")
      expectTypeOf(team.answer.choice).toEqualTypeOf<"billing" | "infra">();
    if (sev.answer.type === "score")
      expectTypeOf<keyof typeof sev.answer.probabilities>().toEqualTypeOf<"0" | "1" | "2">();
    expect(team.answer).toMatchObject({ confidence: 0.9 });
    expect(sev.answer).toMatchObject({ probabilities: { 0: 0, 1: 0, 2: 1 } });
    expect(urgent.answer).toEqual({ type: "noul", noul: 1 });
  });
const input = { state: "", questions: { q: noul("ok?") } };
test("compat refusal and fenced JSON", async () => {
  const adapter = openaiCompatAdapter({ baseUrl: "http://localhost/v1/chat/completions/" });
  for (const message of [
    { refusal: "policy" },
    { content: '```json\n{"answers":{"q":{"noul":1}}}\n```' },
  ]) {
    vi.stubGlobal("fetch", async () => Response.json({ choices: [{ message }] }));
    const result = await adapter.decide(input);
    expect(result.calibrated).toBe(false);
    expect(result.answers.q.type).toBe(message.refusal ? "refusal" : "noul");
  }
});
test("timeout and cancellation", async () => {
  const mock = vi.fn(
    (_url: string, { signal }: RequestInit) =>
      new Promise((_, reject) => signal!.addEventListener("abort", () => reject(signal!.reason))),
  );
  vi.stubGlobal("fetch", mock);
  const adapter = typesafeAdapter({ apiKey: "x", timeoutMs: 10, maxRetries: 0 });
  await expect(adapter.decide(input)).rejects.toMatchObject({ name: "TimeoutError" });
  await expect(adapter.decide(input, { signal: AbortSignal.abort() })).rejects.toMatchObject({
    name: "AbortError",
  });
  expect(mock).toHaveBeenCalledTimes(1);
});
test("missing answer", async () => {
  const adapter = defineAdapter({
    async decide() {
      return { model: "x", calibrated: true, answers: {} };
    },
  });
  await expect(createDecisions({ adapter }).decide(input)).rejects.toThrow(/protocol/);
});
test("caller cancellation interrupts backoff", async () => {
  const control = new AbortController();
  const fetcher = vi
    .fn()
    .mockResolvedValue(new Response(null, { status: 429, headers: { "retry-after-ms": "5000" } }));
  vi.stubGlobal("fetch", fetcher);
  const result = typesafeAdapter({ apiKey: "test" }).decide(input, { signal: control.signal });
  setTimeout(() => control.abort(), 5);
  await expect(result).rejects.toMatchObject({ name: "AbortError" });
  expect(fetcher).toHaveBeenCalledTimes(1);
});
test("non-retryable responses and upstream refusals", async () => {
  const mock = vi
    .fn()
    .mockResolvedValueOnce(new Response(null, { status: 422 }))
    .mockResolvedValueOnce(Response.json({ answers: { q: { refusal: "policy" } } }));
  vi.stubGlobal("fetch", mock);
  const adapter = typesafeAdapter({ apiKey: "key" });
  await expect(adapter.decide(input)).rejects.toThrow("422");
  expect((await adapter.decide(input)).answers.q).toEqual({ type: "refusal", reason: "policy" });
  expect(mock).toHaveBeenCalledTimes(2);
});
test("direct adapters validate batches before dispatch", async () => {
  const decide = vi.fn();
  vi.stubGlobal("fetch", decide);
  for (const adapter of [typesafeAdapter(), defineAdapter({ decide })]) {
    for (const batch of [
      {},
      Object.fromEntries(Array.from({ length: 101 }, (_, i) => [i, noul("ok")])),
      { q: score(["x"]) },
      { q: choice({ x: null }) },
      { q: { type: "noul", criteria: { true: "ok", extra: "bad" } } },
    ])
      await expect(adapter.decide({ state: "", questions: batch as never })).rejects.toThrow(
        /invalid_question/,
      );
  }
  expect(decide).not.toHaveBeenCalled();
});
test("custom adapter receives sanitized wire input and must answer", async () => {
  const decide = vi.fn().mockResolvedValue({ answers: {} });
  await expect(
    defineAdapter({ decide }).decide({
      state: "a\0b",
      questions: { q: noul("x\x7fy", { thresholds: { accept: 1 }, criteria: { true: "a\0b" } }) },
    }),
  ).rejects.toMatchObject({ name: "AdapterProtocolError" });
  expect(decide.mock.calls[0][0]).toEqual({
    state: "a b",
    questions: { q: { type: "noul", instructions: "x y", criteria: { true: "a b", false: null } } },
  });
});
test("custom adapter retries 429 within budget and cancels backoff", async () => {
  const err = { status: 429, retryAfterMs: 0 };
  const decide = vi.fn().mockRejectedValue(err);
  await expect(defineAdapter({ decide }).decide(input)).rejects.toBe(err);
  expect(decide).toHaveBeenCalledTimes(3);
  await expect(defineAdapter({ decide }, { maxRetries: 0 }).decide(input)).rejects.toBe(err);
  expect(decide).toHaveBeenCalledTimes(4);
  const control = new AbortController();
  decide.mockRejectedValue({ status: 429, retryAfterMs: 5000 });
  const result = defineAdapter({ decide }).decide(input, { signal: control.signal });
  setTimeout(() => control.abort(), 10);
  await expect(result).rejects.toMatchObject({ name: "AbortError" });
  expect(decide).toHaveBeenCalledTimes(5);
});
test("score indexes take precedence over numeric labels and reject extra keys", async () => {
  for (const probabilities of [
    { 0: 0.9, 1: 0.1 },
    { 1: 0.9, 2: 0.1 },
    { 0: 0.9, 1: 0.1, extra: 0 },
  ]) {
    const result = {
      answers: { q: { type: "score", score: 0.1, confidence: 0.9, probabilities } },
    };
    vi.stubGlobal("fetch", async () =>
      Response.json({ ...result, choices: [{ message: { content: JSON.stringify(result) } }] }),
    );
    for (const adapter of [
      typesafeAdapter(),
      openaiCompatAdapter(),
      defineAdapter({ decide: vi.fn().mockResolvedValue(result) }),
    ]) {
      const output = adapter.decide({ state: "", questions: { q: score(["1", "2"]) } });
      if ("extra" in probabilities)
        await expect(output).rejects.toMatchObject({ name: "AdapterProtocolError" });
      else expect((await output).answers.q).toMatchObject({ probabilities: { 0: 0.9, 1: 0.1 } });
    }
  }
});
test("choice rejects undeclared winners and probability keys", async () => {
  for (const winner of ["other", "a"]) {
    const result = {
      answers: {
        q: {
          type: "choice",
          choice: winner,
          confidence: 1,
          probabilities: { a: 1, b: 0, ...(winner === "a" ? { other: 0 } : {}) },
        },
      },
    };
    vi.stubGlobal("fetch", async () =>
      Response.json({ ...result, choices: [{ message: { content: JSON.stringify(result) } }] }),
    );
    for (const adapter of [
      typesafeAdapter(),
      openaiCompatAdapter(),
      defineAdapter({ decide: vi.fn().mockResolvedValue(result) }),
    ])
      await expect(
        adapter.decide({ state: "", questions: { q: choice({ a: null, b: null }) } }),
      ).rejects.toMatchObject({ name: "AdapterProtocolError" });
  }
});
test("custom retry honors retryAfterMs then exponential delay", async () => {
  vi.useFakeTimers();
  try {
    const decide = vi
      .fn()
      .mockRejectedValueOnce({ status: 429, retryAfterMs: 12 })
      .mockRejectedValueOnce({ retryable: true })
      .mockResolvedValue({
        model: "m",
        calibrated: true,
        answers: { q: { type: "noul", noul: 1 } },
      });
    const result = defineAdapter({ decide }, { backoffInitialMs: 50, backoffJitter: 0 }).decide(
      input,
    );
    await vi.advanceTimersByTimeAsync(11);
    expect(decide).toHaveBeenCalledTimes(1);
    await vi.advanceTimersByTimeAsync(100);
    expect(decide).toHaveBeenCalledTimes(2);
    await vi.advanceTimersByTimeAsync(1);
    expect((await result).answers.q).toEqual({ type: "noul", noul: 1 });
  } finally {
    vi.useRealTimers();
  }
});
const sparseChoice = {
  type: "choice",
  choice: "infra",
  confidence: 1,
  probabilities: { infra: 1 },
};
const sparseScore = { type: "score", score: 2, confidence: 1, probabilities: { 2: 1 } };
test.each([
  [questions.team, sparseChoice, true],
  [questions.sev, sparseScore, true],
  [questions.urgent, { type: "noul", noul: 2 }, false],
  [questions.urgent, { type: "noul", noul: -1 }, false],
  [questions.team, { ...sparseChoice, confidence: 1.1 }, false],
  [questions.team, { ...sparseChoice, probabilities: {} }, false],
  [questions.team, { ...sparseChoice, probabilities: { infra: -1, billing: 1 } }, false],
  [questions.sev, { ...sparseScore, score: -1 }, false],
  [questions.sev, { ...sparseScore, score: 2.1 }, false],
  [questions.sev, { ...sparseScore, confidence: -1 }, false],
  [questions.sev, { ...sparseScore, probabilities: { 3: 1 } }, false],
  [questions.sev, { ...sparseScore, probabilities: { 2: 1.1 } }, false],
  [questions.sev, { ...sparseScore, probabilities: {} }, false],
] as const)("shared answer validation %#", async (q, answer, valid) => {
  const result = { answers: { q: answer } };
  vi.stubGlobal("fetch", async () =>
    Response.json({ ...result, choices: [{ message: { content: JSON.stringify(result) } }] }),
  );
  for (const adapter of [
    typesafeAdapter(),
    openaiCompatAdapter(),
    defineAdapter({ decide: vi.fn().mockResolvedValue(result) }),
  ]) {
    const output = adapter.decide({ state: "", questions: { q } });
    if (valid) expect((await output).answers.q).toEqual(answer);
    else await expect(output).rejects.toMatchObject({ name: "AdapterProtocolError" });
  }
});
test("custom adapter honors Retry-After header on thrown Response and rejects mutated questions", async () => {
  vi.useFakeTimers();
  try {
    let calls = 0;
    const retrying = defineAdapter(
      {
        async decide() {
          calls++;
          if (calls === 1) {
            throw new Response(null, { status: 429, headers: { "Retry-After": "2" } });
          }
          return { model: "m", calibrated: true, answers: { q: { type: "noul", noul: 0.9 } } };
        },
      },
      { backoffInitialMs: 10, backoffJitter: 0 },
    );
    const pending = retrying.decide({ state: "", questions: { q: noul("ok?") } });
    await vi.advanceTimersByTimeAsync(1500);
    expect(calls).toBe(1);
    await vi.advanceTimersByTimeAsync(600);
    expect((await pending).answers.q).toEqual({ type: "noul", noul: 0.9 });
    expect(calls).toBe(2);
  } finally {
    vi.useRealTimers();
  }

  const mutating = defineAdapter({
    async decide({ questions: qs }) {
      delete qs.q;
      return { model: "m", calibrated: true, answers: {} };
    },
  });
  await expect(mutating.decide({ state: "", questions: { q: noul("ok?") } })).rejects.toMatchObject(
    { name: "AdapterProtocolError" },
  );
});
