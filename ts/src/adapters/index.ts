import type { Adapter, Question, Questions, RawAnswer } from "../types.js";
import { wireQuestions } from "../replay.js";
import { env, record } from "../util.js";
import { validateQuestions } from "../router.js";
import { retryAdapter, post, type RetryOptions } from "./transport.js";
import { completion, parseCompletion } from "./compat.js";
export interface AdapterOptions extends RetryOptions {
  apiKey?: string;
  baseUrl?: string;
  accountId?: string;
  model?: string;
  responseFormat?: "json_schema" | "json_object";
}
export class AdapterProtocolError extends Error {
  override name = "AdapterProtocolError";
}
export function defineAdapter(
  adapter: Adapter,
  options: Omit<RetryOptions, "timeoutMs"> = {},
): Adapter {
  return checkedAdapter({
    decide(input, context) {
      return retryAdapter(
        () => adapter.decide({ ...input, questions: structuredClone(input.questions) }, context),
        options,
        context?.signal,
      );
    },
  });
}
function checkedAdapter(adapter: Adapter): Adapter {
  return {
    async decide(input, context) {
      validateQuestions(input.questions);
      const state = clean(input.state);
      const questions: Questions = JSON.parse(
        JSON.stringify(wireQuestions(input.questions), (_, v) =>
          typeof v === "string" ? clean(v) : v,
        ),
      );

      const result = await adapter.decide(
        { ...input, state, questions: structuredClone(questions) },
        context,
      );
      const answers = { ...result?.answers };
      for (const [key, q] of Object.entries(questions)) {
        const a = answers[key];
        if (q.type === "score" && a?.type === "score" && record(a.probabilities))
          answers[key] = { ...a, probabilities: indexScores(q.criteria, a.probabilities) };
      }
      checkAnswers(questions, answers);
      return { ...result, answers };
    },
  };
}
function protocol(): never {
  throw new AdapterProtocolError("adapter protocol error");
}
function probability(n: unknown) {
  if (typeof n !== "number" || !Number.isFinite(n) || n < 0 || n > 1) protocol();
  return n;
}
export function checkAnswers(questions: Questions, answers: Record<string, RawAnswer>) {
  for (const [name, q] of Object.entries(questions)) {
    if (!answers || !Object.hasOwn(answers, name)) protocol();
    const a = answers[name];
    if (a?.type === "refusal") continue;
    if (a?.type !== q.type) protocol();
    if (a.type === "noul") {
      probability(a.noul);
      continue;
    }
    probability(a.confidence);
    if (!record(a.probabilities)) protocol();
    if (
      a.type === "choice" &&
      (typeof a.choice !== "string" || !Object.hasOwn(q.criteria!, a.choice))
    )
      protocol();
    const entries = Object.entries(a.probabilities);
    if (!entries.length) protocol();
    if (
      a.type === "score" &&
      q.type === "score" &&
      (!Number.isFinite(a.score) || a.score < 0 || a.score > q.criteria.length - 1)
    )
      protocol();
    const keys = new Set(Object.keys(q.criteria!));
    for (const [key, value] of entries) {
      if (!keys.has(key)) protocol();
      probability(value);
    }
  }
}
function indexScores<T>(criteria: readonly string[], values: Record<string, T>) {
  const indices = criteria.map((_, i) => String(i));
  if (Object.keys(values).every((k) => indices.includes(k))) return values;
  return Object.fromEntries(
    Object.entries(values).map(([label, value]) => {
      const index = criteria.indexOf(label);
      if (index < 0) protocol();
      return [String(index), value];
    }),
  );
}
function normalize(q: Question, a: any): RawAnswer {
  if (!record(a)) protocol();
  if (a.type === "refusal" || a.refusal === true || (typeof a.refusal === "string" && a.refusal)) {
    const reason = a.reason ?? a.refusal;
    return typeof reason === "string" ? { type: "refusal", reason } : { type: "refusal" };
  }
  if (q.type === "noul") return { type: "noul", noul: probability(a.noul) };
  const values = a.probabilities ?? a.scores;
  if (!record(values)) protocol();
  const probabilities = Object.fromEntries(
    Object.entries(values).map(([k, v]) => [k, probability(v)]),
  );
  const confidence = probability(
    a.confidence ?? Object.values(probabilities).reduce((max, v) => Math.max(max, v), 0),
  );
  if (q.type === "choice" && typeof a.choice === "string")
    return { type: "choice", choice: a.choice, probabilities, confidence };
  if (q.type === "score" && typeof a.score === "number")
    return { type: "score", score: a.score, probabilities, confidence };
  return protocol();
}
function clean(s: string) {
  return s
    .replace(/[\uD800-\uDFFF]/gu, "\uFFFD")
    .replace(/[\p{Cc}\uFDD0-\uFDEF\uFFFE\uFFFF]/gu, (ch) => ("\n\r\t".includes(ch) ? ch : " "));
}
function builtin(
  base: string,
  defaultModel: string,
  key: string | undefined,
  opts: AdapterOptions,
  kind: "cloudflare" | "compat" | "system" = "system",
): Adapter {
  const compat = kind === "compat",
    cf = kind === "cloudflare";
  return checkedAdapter({
    async decide(input, { signal } = {}) {
      const model = input.model ?? opts.model ?? defaultModel;
      const account = opts.accountId ?? env("CLOUDFLARE_ACCOUNT_ID");
      if (cf && !account) throw Error("missing accountId");
      const suffix = cf
        ? "/accounts/" + encodeURIComponent(account!) + "/ai/run/" + model
        : compat
          ? "/chat/completions"
          : "/v1/systemone";
      const root = (opts.baseUrl ?? base).replace(/\/+$/, "");
      const url = root.endsWith(suffix) ? root : root + suffix;
      const { state, questions } = input;
      const payload = compat
        ? completion(model, state, questions, opts.responseFormat === "json_object")
        : cf
          ? { state, questions }
          : { model, state, questions };
      let data = await post(
        url,
        opts.apiKey ?? key,
        payload,
        { ...opts, timeoutMs: opts.timeoutMs ?? (compat ? 30000 : 10000) },
        signal,
      );
      if (cf && data.success === false) protocol();
      if (cf && data.result) data = data.result;
      const raw = compat ? parseCompletion(data, questions) : data.answers;
      const answers = Object.fromEntries(
        Object.entries(questions).map(([k, q]) => [k, normalize(q, raw?.[k])]),
      );

      const usage = data.usage;
      return {
        model: data.model ?? model,
        calibrated: !compat,
        answers,
        ...(usage
          ? {
              usage: {
                inputTokens: usage.input_tokens ?? usage.prompt_tokens ?? usage.inputTokens,
                outputTokens: usage.output_tokens ?? usage.completion_tokens ?? usage.outputTokens,
              },
            }
          : {}),
      };
    },
  });
}
export function typesafeAdapter(o: AdapterOptions = {}) {
  return builtin(
    env("TYPESAFE_BASE_URL") ?? "https://api.typesafe.ai",
    env("TYPESAFE_DEFAULT_MODEL") ?? "jev-latest",
    env("TYPESAFE_API_KEY"),
    o,
  );
}
export function cloudflareAdapter(o: AdapterOptions = {}) {
  return builtin(
    "https://api.cloudflare.com/client/v4",
    "@cf/typesafe/jev",
    env("CLOUDFLARE_API_TOKEN"),
    o,
    "cloudflare",
  );
}
export function vercelAdapter(o: AdapterOptions = {}) {
  return builtin(
    "https://ai-gateway.vercel.sh/typesafe",
    "jev-latest",
    env("AI_GATEWAY_API_KEY") ?? env("VERCEL_AI_GATEWAY_API_KEY"),
    o,
  );
}
export function openrouterAdapter(o: AdapterOptions = {}) {
  return builtin("https://openrouter.ai/api", "typesafe/jev-latest", env("OPENROUTER_API_KEY"), o);
}
export function orcarouterAdapter(o: AdapterOptions = {}) {
  return builtin("https://api.orcarouter.ai", "typesafe/jev-latest", env("ORCAROUTER_API_KEY"), o);
}
export function openaiCompatAdapter(o: AdapterOptions = {}) {
  return builtin(
    env("OPENAI_BASE_URL") ?? "https://api.openai.com/v1",
    "gpt-4o-mini",
    env("OPENAI_API_KEY"),
    o,
    "compat",
  );
}
