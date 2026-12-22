import { cancellable } from "./adapters/retry.js";
import type { Source } from "./packer.js";
import { ContextChunkSchema } from "./schemas.js";
import type { Provider, ProviderStat, ProviderWarning } from "./types.js";

export interface ProviderCollectionResult {
  sources: Source[];
  providerStats: ProviderStat[];
  warnings: ProviderWarning[];
}

const DEFAULT_PROVIDER_TIMEOUT_MS = 5000;

export function elapsedMs(startMs: number): number {
  return Math.max(0, Date.now() - startMs);
}

async function collectProvider<I>(
  provider: Provider<I>,
  input: I,
  stage: 1 | 2,
  parentSignal: AbortSignal,
): Promise<{ stat: ProviderStat; source?: Source; warning?: ProviderWarning }> {
  const start = Date.now();
  const { name, priority } = provider;
  const timeoutController = new AbortController();
  const signal = AbortSignal.any([parentSignal, timeoutController.signal]);

  // Use a referenced timer so a pending provider keeps the event loop alive until timeout.
  const timer = setTimeout(
    () => timeoutController.abort(new DOMException("provider timeout", "TimeoutError")),
    provider.timeoutMs ?? DEFAULT_PROVIDER_TIMEOUT_MS,
  );

  const stat: ProviderStat = { name, stage, status: "ok", chunkCount: 0, latencyMs: 0 };

  try {
    const chunks = await cancellable(signal, () => provider.fetch(input, { signal }));
    if (!Array.isArray(chunks) || !chunks.every((c) => ContextChunkSchema.safeParse(c).success)) {
      throw new Error("invalid_chunk");
    }
    stat.chunkCount = chunks.length;
    return { stat, source: { name, priority, chunks } };
  } catch (error) {
    parentSignal.throwIfAborted();
    const isTimeout = error instanceof Error && error.name === "TimeoutError";
    if (provider.required) {
      throw isTimeout
        ? new DOMException("required_provider_timeout", "TimeoutError")
        : new Error(`required_provider_failed: ${name}`);
    }
    const message = error instanceof Error ? error.message : String(error);
    const code = isTimeout ? "timeout" : "error";
    stat.status = code;
    stat.error = message;
    return {
      stat,
      warning: { provider: name, stage, code, message },
    };
  } finally {
    clearTimeout(timer);
    stat.latencyMs = elapsedMs(start);
  }
}

export async function runProviders<I>(
  providers: Provider<I>[],
  input: I,
  stage: 1 | 2,
  parentSignal: AbortSignal,
): Promise<ProviderCollectionResult> {
  // Promise.all runs providers concurrently while preserving registration order.
  const results = await Promise.all(
    providers.map((provider) => collectProvider(provider, input, stage, parentSignal)),
  );
  const sources: Source[] = [];
  const providerStats: ProviderStat[] = [];
  const warnings: ProviderWarning[] = [];

  for (const item of results) {
    providerStats.push(item.stat);
    if (item.source) sources.push(item.source);
    if (item.warning) warnings.push(item.warning);
  }

  return { sources, providerStats, warnings };
}
