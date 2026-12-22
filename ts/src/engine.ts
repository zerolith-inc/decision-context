import { checkAnswers } from "./adapters/normalize.js";
import { cancellable } from "./adapters/retry.js";
import { ValidationError } from "./errors.js";
import { computeInputHash, wireQuestions } from "./hash.js";
import { toFetchHandler } from "./http.js";
import { packState, type Source } from "./packer.js";
import { inlineProvider } from "./providers/inline.js";
import { route, validateQuestions } from "./router.js";
import { elapsedMs, runProviders } from "./runner.js";
import { DecisionRequestSchema, Int32Schema } from "./schemas.js";
import type {
  Adapter,
  DecisionRequest,
  DecisionResult,
  DecisionStatus,
  DecisionTrace,
  Provider,
  ProviderStat,
  ProviderWarning,
  Questions,
  RawAnswer,
  RoutedAnswer,
  Thresholds,
} from "./types.js";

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

const DEFAULT_ESCALATE_ON: DecisionStatus[] = ["uncertain", "refusal"];
const DEFAULT_MAX_CHARS = 24000;

function validateProviderConfigs<I>(providers: Provider<I>[]): void {
  for (const provider of providers) {
    const validPriority = Int32Schema.safeParse(provider.priority ?? 0).success;
    const timeoutMs = provider.timeoutMs ?? 0;
    const validTimeout = Number.isSafeInteger(timeoutMs) && timeoutMs >= 0;
    if (!provider.name?.trim() || !validPriority || !validTimeout) {
      throw new ValidationError("invalid_provider");
    }
  }
}

export function createDecisions<I = unknown>(options: DecisionOptions<I>) {
  const { providers = [], escalateProviders = [], escalateOn = DEFAULT_ESCALATE_ON } = options;

  validateProviderConfigs([...providers, ...escalateProviders]);

  async function decide<const Q extends Questions>(
    req: DecisionRequest<Q, I>,
  ): Promise<DecisionResult<Q>> {
    const start = Date.now();
    if (!DecisionRequestSchema.safeParse(req).success) {
      throw new ValidationError("invalid_request");
    }

    const thresholds = validateQuestions(req.questions, req.thresholds, options.thresholds);
    const maxChars =
      req.stateBudget?.maxChars ?? options.stateBudget?.maxChars ?? DEFAULT_MAX_CHARS;
    if (!Number.isSafeInteger(maxChars) || maxChars < 1) {
      throw new ValidationError("invalid_budget");
    }

    const controller = new AbortController();
    const signal = req.signal
      ? AbortSignal.any([req.signal, controller.signal])
      : controller.signal;

    const sources: Source[] = [];
    const providerStats: ProviderStat[] = [];
    const warnings: ProviderWarning[] = [];
    const raw: Record<string, RawAnswer> = Object.create(null);
    const answers: Record<string, RoutedAnswer> = Object.create(null);

    async function runStage(index: 1 | 2, list: Provider<I>[], questionNames: string[]) {
      const collected = await runProviders(list, req.input as I, index, signal);
      sources.push(...collected.sources);
      providerStats.push(...collected.providerStats);
      warnings.push(...collected.warnings);

      const packed = packState(sources, maxChars);
      const stageQuestions = wireQuestions(
        Object.fromEntries(questionNames.map((name) => [name, req.questions[name]])),
      );
      const adapterResult = await cancellable(signal, () =>
        options.adapter.decide(
          { state: packed.state, questions: stageQuestions, model: req.model },
          { signal },
        ),
      );
      checkAnswers(stageQuestions, adapterResult.answers);

      for (const name of questionNames) {
        raw[name] = adapterResult.answers[name];
        answers[name] = route(raw[name], thresholds[name]);
      }

      return { ...packed, model: adapterResult.model, calibrated: adapterResult.calibrated };
    }

    try {
      const stage1Providers = [...providers];
      if (req.chunks?.length) {
        stage1Providers.push(inlineProvider(req.chunks, { name: "request" }));
      }

      const names = Object.keys(req.questions);
      let current = await runStage(1, stage1Providers, names);
      const stage1LatencyMs = elapsedMs(start);

      const unresolved = names.filter((name) => escalateOn.includes(answers[name].status));
      const escalated = escalateProviders.length > 0 && unresolved.length > 0;
      let stage2LatencyMs: number | null = null;

      if (escalated) {
        const stage2Start = Date.now();
        const stage2Names = options.reEvaluate === "all" ? names : unresolved;
        const next = await runStage(2, escalateProviders, stage2Names);
        const calibrated =
          options.reEvaluate === "all" || unresolved.length === names.length
            ? next.calibrated
            : current.calibrated && next.calibrated;
        current = { ...next, calibrated };
        stage2LatencyMs = elapsedMs(stage2Start);
      }

      const inputHash = await computeInputHash(current.state, req.questions);
      const stats = {
        inputHash,
        escalated,
        stateStats: current.stateStats,
        providerStats,
        stage1LatencyMs,
        stage2LatencyMs,
        latencyMs: elapsedMs(start),
      };

      await options.onTrace?.({
        ...stats,
        traceVersion: "0.1",
        timestamp: new Date().toISOString(),
        model: current.model,
        calibrated: current.calibrated,
        answers: raw,
        ...(options.includeRawStateInTrace ? { state: current.state } : {}),
      });

      return {
        model: current.model,
        calibrated: current.calibrated,
        answers: answers as DecisionResult<Q>["answers"],
        metadata: { ...stats, warnings },
      };
    } finally {
      controller.abort();
    }
  }

  return {
    decide,
    toFetchHandler: (opts?: { path?: string }) => toFetchHandler(opts?.path, decide<Questions>),
  };
}
