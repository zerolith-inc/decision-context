import { afterEach, test, expect, vi, expectTypeOf } from "vitest";
import {
  AdapterConfigError,
  AdapterError,
  ValidationError,
  choice,
  noul,
  score,
  replay,
  createDecisions,
  systemOneAdapter,
  typesafeAdapter,
  cloudflareAdapter,
  vercelAdapter,
  openrouterAdapter,
  orcarouterAdapter,
  defineAdapter,
  type DecisionTrace,
} from "../src/index.js";

afterEach(() => {
  vi.unstubAllGlobals();
  vi.unstubAllEnvs();
});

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

const simpleInput = { state: "", questions: { q: noul("ok?") } };

for (const factory of [
  typesafeAdapter,
  cloudflareAdapter,
  vercelAdapter,
  openrouterAdapter,
  orcarouterAdapter,
]) {
  test(factory.name, async () => {
    const capturedUrls: string[] = [];
    const capturedBodies: string[] = [];
    let callCount = 0;
    const mock = vi.fn<typeof fetch>(async (input, init) => {
      const request = input instanceof Request ? input : undefined;
      capturedUrls.push(request ? request.url : String(input));
      capturedBodies.push(request ? await request.clone().text() : String(init?.body));
      callCount++;
      if (callCount === 1) {
        return new Response("", { status: 429, headers: { "Retry-After": "0" } });
      }
      return Response.json(
        factory === cloudflareAdapter ? { success: true, result: { answers } } : { answers },
      );
    });
    vi.stubGlobal("fetch", mock);
    const traces: DecisionTrace[] = [];
    const adapter =
      factory === cloudflareAdapter
        ? cloudflareAdapter({ apiKey: "key", accountId: "org/123" })
        : factory({ apiKey: "key" });

    const result = await createDecisions({
      adapter,
      onTrace: (trace) => {
        traces.push(trace);
      },
    }).decide({ questions, chunks: [{ id: "1", content: "a\0b" }] });

    expect(mock).toHaveBeenCalledTimes(2);
    expect(capturedUrls[1]).toMatch(
      factory === cloudflareAdapter
        ? /\/accounts\/org%2F123\/ai\/run\/@cf\/typesafe\/jev$/
        : /\/v1\/systemone$/,
    );

    const body = JSON.parse(capturedBodies[1]);
    expect(body.state).toContain("a b");
    expect(body.questions.urgent).not.toHaveProperty("thresholds");
    expect(traces[0]).not.toHaveProperty("state");
    expect(result.calibrated).toBe(true);

    const { team, sev, urgent } = result.answers;
    if (team.status !== "refusal") {
      expectTypeOf(team.answer.choice).toEqualTypeOf<"billing" | "infra">();
    }
    if (sev.answer.type === "score") {
      expectTypeOf<keyof typeof sev.answer.probabilities>().toEqualTypeOf<"0" | "1" | "2">();
    }
    expect(team.answer).toMatchObject({ confidence: 0.9 });
    expect(sev.answer).toMatchObject({ probabilities: { 0: 0, 1: 0, 2: 1 } });
    expect(urgent.answer).toEqual({ type: "noul", noul: 1 });
  });
}

test("systemOneAdapter supports custom fetch injection and omits Authorization for custom baseUrl without apiKey", async () => {
  const customFetch = vi.fn<typeof fetch>(async () =>
    Response.json({ answers: { q: { noul: 0.7 } } }),
  );
  const adapter = systemOneAdapter(
    { baseUrl: "https://api.example.com", defaultModel: "custom-model" },
    { baseUrl: "http://localhost:8080/v1/systemone/", fetch: customFetch },
  );
  const result = await adapter.decide(simpleInput);
  expect(result.calibrated).toBe(true);
  expect(result.model).toBe("custom-model");
  expect(customFetch).toHaveBeenCalledTimes(1);
  const request = customFetch.mock.calls[0][0] as Request;
  expect(request.url).toBe("http://localhost:8080/v1/systemone");
  expect(request.headers.get("authorization")).toBeNull();
});

test("default public endpoints require apiKey and cloudflare requires accountId", async () => {
  vi.stubEnv("TYPESAFE_API_KEY", "");
  vi.stubEnv("CLOUDFLARE_API_TOKEN", "");
  vi.stubEnv("CLOUDFLARE_ACCOUNT_ID", "");
  vi.stubEnv("OPENROUTER_API_KEY", "");

  await expect(typesafeAdapter().decide(simpleInput)).rejects.toThrow(AdapterConfigError);
  await expect(typesafeAdapter().decide(simpleInput)).rejects.toThrow("missing_api_key");
  await expect(
    typesafeAdapter({ baseUrl: "https://api.typesafe.ai/v1/systemone" }).decide(simpleInput),
  ).rejects.toThrow(AdapterConfigError);
  await expect(
    typesafeAdapter({ baseUrl: "https://api.typesafe.ai/v1/systemone/" }).decide(simpleInput),
  ).rejects.toThrow("missing_api_key");
  await expect(
    vercelAdapter({ baseUrl: "https://ai-gateway.vercel.sh/typesafe/v1/systemone/" }).decide(
      simpleInput,
    ),
  ).rejects.toThrow("missing_api_key");
  await expect(
    openrouterAdapter({ baseUrl: "https://openrouter.ai/api/v1/systemone" }).decide(simpleInput),
  ).rejects.toThrow("missing_api_key");
  await expect(
    orcarouterAdapter({ baseUrl: "https://api.orcarouter.ai/v1/systemone/" }).decide(simpleInput),
  ).rejects.toThrow("missing_api_key");
  await expect(cloudflareAdapter({ apiKey: "k" }).decide(simpleInput)).rejects.toThrow(
    AdapterConfigError,
  );
  await expect(cloudflareAdapter({ apiKey: "k" }).decide(simpleInput)).rejects.toThrow(
    "missing_account_id",
  );
  await expect(cloudflareAdapter({ accountId: "acc" }).decide(simpleInput)).rejects.toThrow(
    "missing_api_key",
  );
});

test("direct systemOneAdapter allows omitted apiKey even when baseUrl matches config.baseUrl", async () => {
  const customFetch = vi.fn<typeof fetch>(async () =>
    Response.json({ answers: { q: { noul: 0.4 } } }),
  );
  const adapter = systemOneAdapter(
    { baseUrl: "http://localhost:8080", defaultModel: "local-jev" },
    { fetch: customFetch },
  );
  const result = await adapter.decide(simpleInput);
  expect(result.answers.q).toEqual({ type: "noul", noul: 0.4 });
  const request = customFetch.mock.calls[0][0] as Request;
  expect(request.url).toBe("http://localhost:8080/v1/systemone");
  expect(request.headers.get("authorization")).toBeNull();
});

test("upstream error bodies are extracted up to 4 KiB UTF-8 safely into AdapterError", async () => {
  const cases: Array<{
    body: string;
    status: number;
    expectedMessage: string;
    retryAfter?: string;
    expectedRetryMs?: number;
  }> = [
    {
      status: 400,
      body: JSON.stringify({ error: { message: "bad input field" } }),
      expectedMessage: "HTTP 400: bad input field",
    },
    {
      status: 403,
      body: JSON.stringify({ errors: [{ message: "forbidden scope" }] }),
      expectedMessage: "HTTP 403: forbidden scope",
    },
    {
      status: 422,
      body: JSON.stringify({ message: "unprocessable batch" }),
      expectedMessage: "HTTP 422: unprocessable batch",
    },
    {
      status: 404,
      body: JSON.stringify({ detail: "model not found" }),
      expectedMessage: "HTTP 404: model not found",
    },
    {
      status: 401,
      body: "  plain auth failure  ",
      expectedMessage: "HTTP 401: plain auth failure",
    },
    {
      status: 400,
      body: "",
      expectedMessage: "HTTP 400",
    },
    {
      status: 429,
      body: JSON.stringify({ message: "rate limited" }),
      retryAfter: "2500",
      expectedMessage: "HTTP 429: rate limited",
      expectedRetryMs: 2500,
    },
  ];

  for (const item of cases) {
    const headers: Record<string, string> = {};
    if (item.retryAfter) headers["retry-after-ms"] = item.retryAfter;
    const customFetch = vi.fn<typeof fetch>(
      async () => new Response(item.body, { status: item.status, headers }),
    );
    const adapter = typesafeAdapter({ apiKey: "k", maxRetries: 0, fetch: customFetch });
    const caught = await adapter.decide(simpleInput).catch((err) => err);
    expect(caught).toBeInstanceOf(AdapterError);
    expect(caught.status).toBe(item.status);
    expect(caught.message).toBe(item.expectedMessage);
    expect(caught.body).toBe(item.body);
    expect(caught.retryAfterMs).toBe(item.expectedRetryMs);
  }

  // Verify 4 KiB UTF-8 safe truncation splits cleanly without broken replacement chars.
  const largeUtf8 = "あ".repeat(2000); // 6000 bytes (3 bytes per char -> 4096 cuts mid-char)
  const utf8Fetch = vi.fn<typeof fetch>(async () => new Response(largeUtf8, { status: 400 }));
  const utf8Err = await typesafeAdapter({ apiKey: "k", maxRetries: 0, fetch: utf8Fetch })
    .decide(simpleInput)
    .catch((err) => err);
  expect(utf8Err).toBeInstanceOf(AdapterError);
  expect(Buffer.byteLength(utf8Err.body, "utf8")).toBeLessThanOrEqual(4096);
  expect(utf8Err.body).not.toContain("\uFFFD");
  expect(utf8Err.body.length).toBe(Math.floor(4096 / 3));
});

test("cloudflare success:false throws AdapterError joining error messages", async () => {
  const customFetch = vi.fn<typeof fetch>(async () =>
    Response.json({
      success: false,
      errors: [
        { code: 1000, message: "Invalid account" },
        { code: 1001, message: "Quota exceeded" },
      ],
    }),
  );
  const adapter = cloudflareAdapter({
    apiKey: "k",
    accountId: "acc",
    maxRetries: 0,
    fetch: customFetch,
  });
  const caught = await adapter.decide(simpleInput).catch((err) => err);
  expect(caught).toBeInstanceOf(AdapterError);
  expect(caught.name).toBe("AdapterError");
  expect(caught.status).toBe(200);
  expect(caught.message).toBe("Invalid account; Quota exceeded");

  // Truncate UTF-8 emoji bodies at 4096 bytes without splitting surrogate pairs.
  const emojiBody = "a" + "🚀".repeat(1500);
  const emojiFetch = vi.fn<typeof fetch>(async () =>
    Response.json({
      success: false,
      errors: [{ message: emojiBody }],
    }),
  );
  const emojiErr = await cloudflareAdapter({
    apiKey: "k",
    accountId: "acc",
    maxRetries: 0,
    fetch: emojiFetch,
  })
    .decide(simpleInput)
    .catch((err) => err);
  expect(emojiErr).toBeInstanceOf(AdapterError);
  expect(Buffer.byteLength(emojiErr.body, "utf8")).toBeLessThanOrEqual(4096);
  expect(emojiErr.body.isWellFormed()).toBe(true);
  expect(emojiErr.body).not.toContain("\uFFFD");
});

test("usage normalization supports camelCase, snake_case, and OpenAI prompt/completion tokens", async () => {
  for (const [usage, expected] of [
    [
      { inputTokens: 10, outputTokens: 2 },
      { inputTokens: 10, outputTokens: 2 },
    ],
    [
      { input_tokens: 11, output_tokens: 3 },
      { inputTokens: 11, outputTokens: 3 },
    ],
    [
      { prompt_tokens: 12, completion_tokens: 4 },
      { inputTokens: 12, outputTokens: 4 },
    ],
    [
      { inputTokens: 0, prompt_tokens: 99, output_tokens: 5 },
      { inputTokens: 0, outputTokens: 5 },
    ],
  ] as const) {
    const customFetch = vi.fn<typeof fetch>(async () =>
      Response.json({ answers: { q: { noul: 0.5 } }, usage }),
    );
    const result = await typesafeAdapter({ apiKey: "k", fetch: customFetch }).decide(simpleInput);
    expect(result.usage).toEqual(expected);
  }
});

test("Stage 2 calibrated aggregation follows reEvaluate and unresolved coverage", async () => {
  const runCase = async (
    reEvaluate: "unresolved" | "all",
    questionKeys: string[],
    stage1Calibrated: boolean,
    stage2Calibrated: boolean,
    stage1Answers: Record<string, { type: "noul"; noul: number }>,
  ) => {
    let call = 0;
    const engine = createDecisions({
      reEvaluate,
      escalateProviders: [{ name: "extra", fetch: () => [{ id: "e", content: "more" }] }],
      adapter: {
        async decide({ questions: qs }) {
          call++;
          if (call === 1) {
            return { model: "m1", calibrated: stage1Calibrated, answers: stage1Answers };
          }
          return {
            model: "m2",
            calibrated: stage2Calibrated,
            answers: Object.fromEntries(
              Object.keys(qs).map((k) => [k, { type: "noul" as const, noul: 0.9 }]),
            ),
          };
        },
      },
    });
    return engine.decide({
      questions: Object.fromEntries(questionKeys.map((k) => [k, noul("ok?")])),
    });
  };

  // Partial unresolved with reEvaluate="unresolved": stage1 && stage2
  expect(
    (
      await runCase("unresolved", ["a", "b"], true, false, {
        a: { type: "noul", noul: 0.95 },
        b: { type: "noul", noul: 0.5 },
      })
    ).calibrated,
  ).toBe(false);
  expect(
    (
      await runCase("unresolved", ["a", "b"], false, true, {
        a: { type: "noul", noul: 0.95 },
        b: { type: "noul", noul: 0.5 },
      })
    ).calibrated,
  ).toBe(false);

  // reEvaluate="all": stage2.calibrated wins even if stage1 was uncalibrated
  expect(
    (
      await runCase("all", ["a", "b"], false, true, {
        a: { type: "noul", noul: 0.95 },
        b: { type: "noul", noul: 0.5 },
      })
    ).calibrated,
  ).toBe(true);

  // All unresolved: stage2.calibrated wins even with reEvaluate="unresolved"
  expect(
    (
      await runCase("unresolved", ["a", "b"], false, true, {
        a: { type: "noul", noul: 0.5 },
        b: { type: "noul", noul: 0.5 },
      })
    ).calibrated,
  ).toBe(true);
});

test("timeout and caller cancellation", async () => {
  const mock = vi.fn<typeof fetch>(
    (input, init) =>
      new Promise((_, reject) => {
        const signal = input instanceof Request ? input.signal : init?.signal;
        signal?.addEventListener("abort", () => reject(signal.reason));
      }),
  );
  const adapter = typesafeAdapter({ apiKey: "x", timeoutMs: 10, maxRetries: 0, fetch: mock });
  await expect(adapter.decide(simpleInput)).rejects.toMatchObject({ name: "TimeoutError" });
  await expect(adapter.decide(simpleInput, { signal: AbortSignal.abort() })).rejects.toMatchObject({
    name: "AbortError",
  });
  expect(mock).toHaveBeenCalledTimes(1);
});

test("slow response body times out per attempt and retries", async () => {
  let calls = 0;
  const mock = vi.fn<typeof fetch>(async () => {
    calls++;
    if (calls === 1) {
      const stalled = new ReadableStream<Uint8Array>({
        start() {
          // Headers arrive immediately; body never finishes.
        },
      });
      return new Response(stalled, { status: 200 });
    }
    return Response.json({ answers: { q: { noul: 0.75 } } });
  });
  const adapter = typesafeAdapter({
    apiKey: "x",
    timeoutMs: 25,
    maxRetries: 1,
    backoffInitialMs: 5,
    backoffJitter: 0,
    fetch: mock,
  });
  const result = await adapter.decide(simpleInput);
  expect(result.answers.q).toEqual({ type: "noul", noul: 0.75 });
  expect(mock).toHaveBeenCalledTimes(2);
});

test("slow error response body times out and retries", async () => {
  let calls = 0;
  const mock = vi.fn<typeof fetch>(async () => {
    calls++;
    if (calls === 1) {
      return new Response(new ReadableStream<Uint8Array>({ start() {} }), { status: 500 });
    }
    return Response.json({ answers: { q: { noul: 0.6 } } });
  });
  const adapter = typesafeAdapter({
    apiKey: "x",
    timeoutMs: 25,
    maxRetries: 1,
    backoffInitialMs: 5,
    backoffJitter: 0,
    fetch: mock,
  });
  const result = await adapter.decide(simpleInput);
  expect(result.answers.q).toEqual({ type: "noul", noul: 0.6 });
  expect(mock).toHaveBeenCalledTimes(2);
});

test("transient socket errors retry while config/validation/syntax/abort errors do not", async () => {
  for (const err of [
    Object.assign(new Error("socket hang up"), { code: "ECONNRESET" }),
    Object.assign(new Error("connect failed"), { code: "ETIMEDOUT" }),
    Object.assign(new Error("fetch failed"), { cause: { code: "UND_ERR_SOCKET" } }),
  ]) {
    let calls = 0;
    const mock = vi.fn<typeof fetch>(async () => {
      calls++;
      if (calls === 1) throw err;
      return Response.json({ answers: { q: { noul: 0.5 } } });
    });
    const adapter = typesafeAdapter({
      apiKey: "x",
      maxRetries: 1,
      backoffInitialMs: 1,
      backoffJitter: 0,
      fetch: mock,
    });
    const res = await adapter.decide(simpleInput);
    expect(res.answers.q).toEqual({ type: "noul", noul: 0.5 });
    expect(calls).toBe(2);
  }

  for (const nonRetryable of [
    new ValidationError("bad"),
    new AdapterConfigError("missing_api_key"),
    new SyntaxError("bad json"),
    new DOMException("aborted", "AbortError"),
  ]) {
    const mock = vi.fn<typeof fetch>(async () => {
      throw nonRetryable;
    });
    const adapter = typesafeAdapter({
      apiKey: "x",
      maxRetries: 2,
      backoffInitialMs: 1,
      fetch: mock,
    });
    await expect(adapter.decide(simpleInput)).rejects.toBe(nonRetryable);
    expect(mock).toHaveBeenCalledTimes(1);
  }
});

test("caller cancellation interrupts retry backoff", async () => {
  const control = new AbortController();
  const customFetch = vi.fn<typeof fetch>(
    async () => new Response(null, { status: 429, headers: { "retry-after-ms": "5000" } }),
  );
  const result = typesafeAdapter({ apiKey: "test", fetch: customFetch }).decide(simpleInput, {
    signal: control.signal,
  });
  setTimeout(() => control.abort(), 5);
  await expect(result).rejects.toMatchObject({ name: "AbortError" });
  expect(customFetch).toHaveBeenCalledTimes(1);
});

test("non-retryable responses and upstream refusals", async () => {
  const mock = vi
    .fn<typeof fetch>()
    .mockResolvedValueOnce(new Response(null, { status: 422 }))
    .mockResolvedValueOnce(Response.json({ answers: { q: { refusal: "policy" } } }));
  const adapter = typesafeAdapter({ apiKey: "key", fetch: mock });
  await expect(adapter.decide(simpleInput)).rejects.toThrow("422");
  expect((await adapter.decide(simpleInput)).answers.q).toEqual({
    type: "refusal",
    reason: "policy",
  });
  expect(mock).toHaveBeenCalledTimes(2);
});

test("direct adapters validate batches before dispatch", async () => {
  const decide = vi.fn();
  const mockFetch = vi.fn<typeof fetch>();
  for (const adapter of [typesafeAdapter({ fetch: mockFetch }), defineAdapter({ decide })]) {
    for (const batch of [
      {},
      Object.fromEntries(Array.from({ length: 101 }, (_, i) => [i, noul("ok")])),
      { q: score(["x"]) },
      { q: choice({ x: null }) },
      { q: { type: "noul", criteria: { true: "ok", extra: "bad" } } },
    ]) {
      await expect(adapter.decide({ state: "", questions: batch as never })).rejects.toThrow(
        /invalid_question/,
      );
    }
  }
  expect(decide).not.toHaveBeenCalled();
  expect(mockFetch).not.toHaveBeenCalled();
});

test("custom adapter receives sanitized wire input, tracks uncalibrated traces, and must answer", async () => {
  const decide = vi.fn().mockResolvedValue({ calibrated: false, model: "custom", answers: {} });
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

  const traces: DecisionTrace[] = [];
  const okAdapter = defineAdapter({
    async decide() {
      return {
        model: "custom-llm",
        calibrated: false,
        answers: { q: { type: "noul", noul: 0.9 } },
      };
    },
  });
  await createDecisions({
    adapter: okAdapter,
    onTrace: (t) => {
      traces.push(t);
    },
  }).decide(simpleInput);
  expect(replay(traces, { accept: 0.8, reject: 0.2 }).uncalibratedTraces).toBe(1);
});

test("custom adapter retries 429 within budget and cancels backoff", async () => {
  const err = { status: 429, retryAfterMs: 0 };
  const decide = vi.fn().mockRejectedValue(err);
  await expect(defineAdapter({ decide }).decide(simpleInput)).rejects.toBe(err);
  expect(decide).toHaveBeenCalledTimes(3);
  await expect(defineAdapter({ decide }, { maxRetries: 0 }).decide(simpleInput)).rejects.toBe(err);
  expect(decide).toHaveBeenCalledTimes(4);

  const control = new AbortController();
  decide.mockRejectedValue({ status: 429, retryAfterMs: 5000 });
  const result = defineAdapter({ decide }).decide(simpleInput, { signal: control.signal });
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
    const mockFetch = vi.fn<typeof fetch>(async () => Response.json(result));
    for (const adapter of [
      typesafeAdapter({ apiKey: "k", fetch: mockFetch }),
      defineAdapter({ decide: vi.fn().mockResolvedValue(result) }),
    ]) {
      const output = adapter.decide({ state: "", questions: { q: score(["1", "2"]) } });
      if ("extra" in probabilities) {
        await expect(output).rejects.toMatchObject({ name: "AdapterProtocolError" });
      } else {
        expect((await output).answers.q).toMatchObject({ probabilities: { 0: 0.9, 1: 0.1 } });
      }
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
    const mockFetch = vi.fn<typeof fetch>(async () => Response.json(result));
    for (const adapter of [
      typesafeAdapter({ apiKey: "k", fetch: mockFetch }),
      defineAdapter({ decide: vi.fn().mockResolvedValue(result) }),
    ]) {
      await expect(
        adapter.decide({ state: "", questions: { q: choice({ a: null, b: null }) } }),
      ).rejects.toMatchObject({ name: "AdapterProtocolError" });
    }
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
      simpleInput,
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
  const mockFetch = vi.fn<typeof fetch>(async () => Response.json(result));
  for (const adapter of [
    typesafeAdapter({ apiKey: "k", fetch: mockFetch }),
    defineAdapter({ decide: vi.fn().mockResolvedValue(result) }),
  ]) {
    const output = adapter.decide({ state: "", questions: { q } });
    if (valid) expect((await output).answers.q).toEqual(answer);
    else await expect(output).rejects.toMatchObject({ name: "AdapterProtocolError" });
  }
});

test("System One clamps finite noul values to [0, 1] and rejects non-finite/non-number values", async () => {
  for (const [input, expected] of [
    [1.0001, 1],
    [-0.0001, 0],
    [2, 1],
    [-1, 0],
  ] as const) {
    const mockFetch = vi.fn<typeof fetch>(async () =>
      Response.json({ answers: { q: { type: "noul", noul: input } } }),
    );
    const systemOne = typesafeAdapter({ apiKey: "k", fetch: mockFetch });
    expect((await systemOne.decide(simpleInput)).answers.q).toEqual({
      type: "noul",
      noul: expected,
    });

    const custom = defineAdapter({
      decide: vi.fn().mockResolvedValue({
        model: "m",
        calibrated: true,
        answers: { q: { type: "noul", noul: input } },
      }),
    });
    await expect(custom.decide(simpleInput)).rejects.toMatchObject({
      name: "AdapterProtocolError",
    });
  }

  for (const bad of ["0.5", null]) {
    const mockFetch = vi.fn<typeof fetch>(async () =>
      Response.json({ answers: { q: { type: "noul", noul: bad } } }),
    );
    const systemOne = typesafeAdapter({ apiKey: "k", fetch: mockFetch });
    await expect(systemOne.decide(simpleInput)).rejects.toMatchObject({
      name: "AdapterProtocolError",
    });
  }

  const { normalizeSystemOneAnswer } = await import("../src/adapters/normalize.js");
  for (const bad of [Number.NaN, Number.POSITIVE_INFINITY, Number.NEGATIVE_INFINITY, "0.5", null]) {
    expect(() => normalizeSystemOneAnswer(noul("ok?"), { type: "noul", noul: bad })).toThrow(
      "invalid probability value",
    );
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

test("stalled HTTP 400 error body does not retry and preserves AdapterError", async () => {
  let calls = 0;
  const customFetch: typeof fetch = async () => {
    calls++;
    const stream = new ReadableStream<Uint8Array>({
      start(controller) {
        controller.enqueue(new TextEncoder().encode("bad model"));
      },
    });
    return new Response(stream, { status: 400 });
  };
  const adapter = typesafeAdapter({
    apiKey: "test",
    timeoutMs: 40,
    backoffInitialMs: 1,
    fetch: customFetch,
  });
  await expect(adapter.decide(simpleInput)).rejects.toMatchObject({
    name: "AdapterError",
    status: 400,
    message: "HTTP 400: bad model",
  });
  expect(calls).toBe(1);
});
