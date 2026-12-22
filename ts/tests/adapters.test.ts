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
  urgent: { noul: 2 },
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
