import { test, expect } from "vitest";
import { runInNewContext } from "node:vm";
import {
  ValidationError,
  inlineProvider,
  defineProvider,
  createDecisions,
  noul,
  packState,
  type Provider,
} from "../src/index.js";

const run = async (provider: Provider) =>
  provider.fetch({}, { signal: new AbortController().signal });

const refusingAdapter = {
  async decide() {
    return { model: "x", calibrated: true, answers: { q: { type: "refusal" as const } } };
  },
};

test("inline and custom providers", async () => {
  expect((await run(inlineProvider({ item: { z: 1, a: true } })))[0].content).toBe(
    '{\n  "a": true,\n  "z": 1\n}',
  );

  const engine = createDecisions({
    providers: [
      defineProvider({ name: "custom", fetch: () => [{ id: " ", content: "" }] }),
      inlineProvider({ test: "ok" }),
    ],
    adapter: refusingAdapter,
  });
  const { metadata } = await engine.decide({ questions: { q: noul("ok?") } });
  expect(metadata.warnings[0].provider).toBe("custom");
  expect(metadata.providerStats.map((s) => s.status)).toEqual(["error", "ok"]);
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
    onTrace(trace) {
      traces.push(trace);
    },
  });

  const { metadata } = await engine.decide({ questions: { q: noul("ok?") } });
  expect(metadata.providerStats.map((s) => s.name)).toEqual(["first", "second"]);
  expect(traces[0]).toMatchObject({
    state: "### [first] first\n\uE000: before\n🚀: last\na\n\n### [second] second\nb",
  });
});

test("optional provider rejects invalid metadata before packing", async () => {
  const providers = [null, [], new Date(), { a: 1 }].map((metadata, i) =>
    inlineProvider([{ id: String(i), content: "", metadata: metadata as never }]),
  );
  const { metadata } = await createDecisions({ providers, adapter: refusingAdapter }).decide({
    questions: { q: noul("ok") },
  });
  expect(metadata.warnings.map((w) => w.code)).toEqual(providers.map(() => "error"));
});

test("pending providers use a referenced timer and abort on timeout", async () => {
  let seen: AbortSignal | undefined;
  const provider: Provider = {
    name: "slow",
    timeoutMs: 30,
    fetch(_, { signal }) {
      seen = signal;
      return new Promise(() => {});
    },
  };
  const result = await createDecisions({ providers: [provider], adapter: refusingAdapter }).decide({
    questions: { q: noul("ok") },
  });
  expect(result.metadata.warnings[0].code).toBe("timeout");
  expect(seen?.aborted).toBe(true);
});

test("packer accepts cross-realm plain metadata", () => {
  const crossRealmMeta = runInNewContext('JSON.parse(\'{"source":"vm"}\')') as Record<
    string,
    string
  >;
  const packed = packState([
    { name: "inline", chunks: [{ id: "c1", content: "ok", metadata: crossRealmMeta }] },
  ]);
  expect(packed.state).toContain("source: vm\nok");
});

test("packState throws ValidationError(invalid_chunk) on invalid chunk", () => {
  expect(() => packState([{ name: "inline", chunks: [{ id: " ", content: "x" }] }])).toThrow(
    ValidationError,
  );
  expect(() => packState([{ name: "inline", chunks: [{ id: " ", content: "x" }] }])).toThrow(
    "invalid_chunk",
  );
});
