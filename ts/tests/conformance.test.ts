import { readFileSync } from "node:fs";
import { test, expect } from "vitest";
import {
  packState,
  createDecisions,
  computeInputHash,
  noul,
  replay,
  type ProviderConfig,
  type ContextChunk,
} from "../src/index.js";
function fixture(name: string) {
  return JSON.parse(
    readFileSync(new URL("../../spec/conformance/" + name + ".json", import.meta.url), "utf8"),
  );
}
for (const c of fixture("state_packing").cases)
  test(c.name, () => {
    const run = () => packState(c.providers, c.maxChars);
    if (c.expectedError) expect(run).toThrow(c.expectedError);
    else {
      const { state, stateStats } = run();
      expect({ state, ...stateStats }).toEqual({ ...c.expected, maxChars: c.maxChars });
    }
  });
const data = fixture("replay");
for (const c of data.hashCases)
  test(c.name, async () =>
    expect(await computeInputHash(c.state, c.questions)).toBe(c.expectedInputHash),
  );
for (const c of data.replayCases)
  test(c.name, () => {
    const run = () => replay(c.traces, c.thresholds);
    if (c.expectedError) expect(run).toThrow(c.expectedError);
    else expect(run()).toEqual(c.expected);
  });
function provider(p: ProviderConfig & { behavior: string; chunks: ContextChunk[] }) {
  return {
    ...p,
    timeoutMs: 20,
    async fetch() {
      if (p.behavior === "timeout") return new Promise<never>(() => {});
      if (p.behavior === "error") throw Error("failed");
      return p.chunks;
    },
  };
}
for (const c of [...fixture("routing").cases, ...fixture("escalation").cases])
  test(c.name, async () => {
    const states: string[] = [],
      batches: string[][] = [];
    const run = () =>
      createDecisions({
        providers: c.stage1Providers?.map(provider),
        thresholds: c.defaultThresholds,
        escalateProviders: c.escalateProviders?.map(provider),
        escalateOn: c.escalateOn,
        reEvaluate: c.reEvaluate,
        adapter: {
          async decide({ state, questions }) {
            states.push(state);
            batches.push(Object.keys(questions).sort());
            return {
              model: "test",
              calibrated: true,
              answers:
                c.rawAnswers ?? (states.length === 1 ? c.stage1ModelAnswers : c.stage2ModelAnswers),
            };
          },
        },
      }).decide({
        questions: c.questions,
        thresholds: c.requestThresholds,
        stateBudget: { maxChars: c.maxChars },
      });
    if (c.expectedError) {
      await expect(async () => run()).rejects.toThrow(c.expectedError);
      expect(states).toEqual([]);
      return;
    }
    const { answers, metadata: m } = await run();
    const e = c.expected;
    if (c.rawAnswers) {
      expect(answers).toEqual(e);
      return;
    }
    expect(answers).toEqual(e.answers);
    expect(states).toEqual([e.stage1State, e.stage2State].filter((s) => s !== null));
    expect(batches[1] ?? []).toEqual(e.stage2EvaluatedQuestions);
    expect(m.escalated).toBe(e.escalated);
    expect(m.stateStats).toEqual(e.stateStats);
    expect(m.warnings.map((w) => w.provider)).toEqual(e.warningProviders);
    expect(m.stage2LatencyMs !== null).toBe(e.escalated);
  });
test("canonical hash replaces lone surrogates in values and keys", async () => {
  expect(await computeInputHash("\uD800", { q: noul("\uDFFF") })).toBe(
    "33b6da3fb614dff0393a6689dad60878c77dbd5d708612275523917eed895723",
  );
  expect(await computeInputHash("", { "\uD800": noul("🚀") })).toBe(
    await computeInputHash("", { "�": noul("🚀") }),
  );
});
