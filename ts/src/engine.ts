import type {
  Adapter,
  DecisionRequest,
  DecisionResult,
  DecisionTrace,
  DecisionStatus,
  Provider,
  ProviderStat,
  ProviderWarning,
  Questions,
  RawAnswer,
  RoutedAnswer,
  Thresholds,
} from "./types.js";
import { ValidationError } from "./types.js";
import { int32, packState, validChunk, type Source } from "./packer.js";
import { computeInputHash, wireQuestions } from "./replay.js";
import { route, validateQuestions } from "./router.js";
import { cancellable, record } from "./util.js";
import { fetchHandler } from "./http.js";
import { inlineProvider } from "./providers/index.js";
import { checkAnswers } from "./adapters/index.js";
export interface DecisionOptions<I> {
  adapter: Adapter;
  providers?: Provider<I>[];
  escalateProviders?: Provider<I>[];
  escalateOn?: DecisionStatus[];
  reEvaluate?: "all" | "unresolved";
  thresholds?: Partial<Thresholds>;
  stateBudget?: { maxChars?: number };
  onTrace?: (trace: DecisionTrace) => void | Promise<void>;
  includeRawStateInTrace?: boolean;
}
const elapsed = (start: number) => Math.max(0, Date.now() - start);
async function collect<I>(p: Provider<I>, input: I, stage: 1 | 2, parent: AbortSignal) {
  const start = Date.now(),
    { name, priority } = p;
  const timeout = new AbortController();
  const signal = AbortSignal.any([parent, timeout.signal]);
  // A pending provider alone does not keep Node alive with AbortSignal.timeout.
  const timer = setTimeout(
    () => timeout.abort(new DOMException("provider timeout", "TimeoutError")),
    p.timeoutMs ?? 5000,
  );
  const stat: ProviderStat = { name, stage, status: "ok", latencyMs: 0, chunkCount: 0 };
  try {
    const chunks = await cancellable(signal, () => p.fetch(input, { signal }));
    if (!Array.isArray(chunks) || !chunks.every(validChunk)) throw Error("invalid_chunk");
    stat.chunkCount = chunks.length;
    return { stat, source: { name, priority, chunks } };
  } catch (err) {
    parent.throwIfAborted();
    const code = err instanceof Error && err.name === "TimeoutError" ? "timeout" : "error";
    if (p.required)
      throw code === "timeout"
        ? new DOMException("required_provider_timeout", "TimeoutError")
        : Error("required_provider_failed: " + name);
    const message = err instanceof Error ? err.message : String(err);
    stat.status = code;
    stat.error = message;
    const warning: ProviderWarning = { provider: name, stage, code, message };
    return { stat, warning };
  } finally {
    clearTimeout(timer);
    stat.latencyMs = elapsed(start);
  }
}
export function createDecisions<I = unknown>(options: DecisionOptions<I>) {
  const { providers = [], escalateProviders = [], escalateOn = ["uncertain", "refusal"] } = options;
  for (const p of [...providers, ...escalateProviders])
    if (
      !p.name?.trim() ||
      !int32(p.priority ?? 0) ||
      !Number.isSafeInteger(p.timeoutMs ?? 0) ||
      (p.timeoutMs ?? 0) < 0
    )
      throw new ValidationError("invalid_provider");
  async function decide<const Q extends Questions>(
    req: DecisionRequest<Q, I>,
  ): Promise<DecisionResult<Q>> {
    const start = Date.now();
    if (
      !record(req) ||
      (req.model != null && typeof req.model !== "string") ||
      (req.stateBudget != null && !record(req.stateBudget)) ||
      (req.chunks != null && (!Array.isArray(req.chunks) || !req.chunks.every(validChunk)))
    )
      throw new ValidationError("invalid_request");
    const thresholds = validateQuestions(req.questions, req.thresholds, options.thresholds);
    const maxChars = req.stateBudget?.maxChars ?? options.stateBudget?.maxChars ?? 24000;
    if (!Number.isSafeInteger(maxChars) || maxChars < 1)
      throw new ValidationError("invalid_budget");
    const controller = new AbortController();
    const signal = req.signal
      ? AbortSignal.any([req.signal, controller.signal])
      : controller.signal;
    const sources: Source[] = [],
      providerStats: ProviderStat[] = [],
      warnings: ProviderWarning[] = [];
    const raw: Record<string, RawAnswer> = Object.create(null),
      answers: Record<string, RoutedAnswer> = Object.create(null);
    async function stage(index: 1 | 2, list: Provider<I>[], names: string[]) {
      const results = await Promise.all(list.map((p) => collect(p, req.input as I, index, signal)));
      for (const { stat, source, warning } of results) {
        providerStats.push(stat);
        if (source) sources.push(source);
        if (warning) warnings.push(warning);
      }
      const packed = packState(sources, maxChars);
      const questions = wireQuestions(Object.fromEntries(names.map((k) => [k, req.questions[k]])));
      const result = await cancellable(signal, () =>
        options.adapter.decide({ state: packed.state, questions, model: req.model }, { signal }),
      );
      checkAnswers(questions, result.answers);
      for (const k of names) {
        raw[k] = result.answers[k];
        answers[k] = route(raw[k], thresholds[k]);
      }
      return { ...packed, model: result.model, calibrated: result.calibrated };
    }
    try {
      const first = [...providers];
      if (req.chunks?.length) first.push(inlineProvider(req.chunks, { name: "request" }));
      const names = Object.keys(req.questions);
      let result = await stage(1, first, names);
      const stage1LatencyMs = elapsed(start);
      const unresolved = names.filter((k) => escalateOn.includes(answers[k].status));
      const escalated = !!(escalateProviders.length && unresolved.length);
      let stage2LatencyMs = null;
      if (escalated) {
        const second = Date.now();
        const next = await stage(
          2,
          escalateProviders,
          options.reEvaluate === "all" ? names : unresolved,
        );
        result = {
          ...next,
          calibrated:
            next.calibrated &&
            (unresolved.length === names.length ||
              options.reEvaluate === "all" ||
              result.calibrated),
        };
        stage2LatencyMs = elapsed(second);
      }
      const { model, calibrated, state, stateStats } = result;
      const inputHash = await computeInputHash(state, req.questions);
      const stats = {
        inputHash,
        escalated,
        stateStats,
        providerStats,
        stage1LatencyMs,
        stage2LatencyMs,
        latencyMs: elapsed(start),
      };
      await options.onTrace?.({
        ...stats,
        model,
        calibrated,
        answers: raw,
        traceVersion: "0.1",
        timestamp: new Date().toISOString(),
        ...(options.includeRawStateInTrace ? { state } : {}),
      });
      return {
        model,
        calibrated,
        answers: answers as DecisionResult<Q>["answers"],
        metadata: { ...stats, warnings },
      };
    } finally {
      controller.abort();
    }
  }
  return {
    decide,
    toFetchHandler: ({ path = "/v1/decisions" } = {}) => fetchHandler(path, decide<Questions>),
  };
}
