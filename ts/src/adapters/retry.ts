import { AdapterError } from "../errors.js";

export interface RetryOptions {
  timeoutMs?: number;
  maxRetries?: number;
  backoffInitialMs?: number;
  backoffMaxMs?: number;
  backoffJitter?: number;
  maxRetryAfterMs?: number;
}

const DEFAULT_MAX_RETRIES = 2;
const DEFAULT_BACKOFF_INITIAL_MS = 500;
const DEFAULT_BACKOFF_MAX_MS = 5000;
const DEFAULT_BACKOFF_JITTER = 0.25;
const DEFAULT_MAX_RETRY_AFTER_MS = 60000;

function isRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function isRetryableStatus(status: number): boolean {
  return status === 408 || status === 429 || (status >= 500 && status < 600);
}

function isWithinLimit(value: number, limit: number): boolean {
  return Number.isFinite(value) && value >= 0 && value <= limit;
}

export function parseRetryAfterMs(
  headers: Headers | undefined,
  maxRetryAfterMs = DEFAULT_MAX_RETRY_AFTER_MS,
): number | undefined {
  if (!headers) return undefined;

  const msHeader = headers.get("retry-after-ms")?.trim();
  if (msHeader) {
    const ms = Number(msHeader);
    if (isWithinLimit(ms, maxRetryAfterMs)) return ms;
  }

  const retryAfter = headers.get("retry-after")?.trim();
  if (retryAfter) {
    const numeric = Number(retryAfter);
    const delayMs = Number.isNaN(numeric) ? Date.parse(retryAfter) - Date.now() : numeric * 1000;
    if (isWithinLimit(delayMs, maxRetryAfterMs)) return delayMs;
  }

  return undefined;
}

export function retryDelayMs(
  headers: Headers | undefined,
  attempt: number,
  options: RetryOptions,
  explicitRetryAfterMs?: number,
): number {
  const {
    backoffInitialMs = DEFAULT_BACKOFF_INITIAL_MS,
    backoffMaxMs = DEFAULT_BACKOFF_MAX_MS,
    backoffJitter = DEFAULT_BACKOFF_JITTER,
    maxRetryAfterMs = DEFAULT_MAX_RETRY_AFTER_MS,
  } = options;

  if (explicitRetryAfterMs !== undefined && isWithinLimit(explicitRetryAfterMs, maxRetryAfterMs)) {
    return explicitRetryAfterMs;
  }

  const headerDelay = parseRetryAfterMs(headers, maxRetryAfterMs);
  if (headerDelay !== undefined) return headerDelay;

  const exponential = Math.min(backoffInitialMs * 2 ** attempt, backoffMaxMs);
  return Math.round(exponential * (1 - Math.random() * backoffJitter));
}

export async function cancellable<T>(signal: AbortSignal, run: () => Promise<T> | T): Promise<T> {
  signal.throwIfAborted();
  let onAbort: () => void;
  const aborted = new Promise<never>((_, reject) => {
    onAbort = () => reject(signal.reason);
    signal.addEventListener("abort", onAbort, { once: true });
  });
  try {
    return await Promise.race([aborted, run()]);
  } finally {
    signal.removeEventListener("abort", onAbort!);
  }
}

export async function sleepWithSignal(signal: AbortSignal, waitMs: number): Promise<void> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    await cancellable(
      signal,
      () =>
        new Promise<void>((resolve) => {
          timer = setTimeout(resolve, waitMs);
        }),
    );
  } finally {
    clearTimeout(timer);
  }
}

function toHeaders(value: unknown): Headers | undefined {
  if (!value || typeof value !== "object") return undefined;
  if (typeof (value as Headers).get === "function") return value as Headers;
  if (isRecord(value)) {
    const entries = Object.entries(value).filter(
      (entry): entry is [string, string] => typeof entry[1] === "string",
    );
    if (entries.length) return new Headers(entries);
  }
  return undefined;
}

export interface RetryDecision {
  retryable: boolean;
  headers?: Headers;
  retryAfterMs?: number;
}

export async function runWithRetry<T>(
  run: (attempt: number, signal: AbortSignal) => Promise<T>,
  options: RetryOptions,
  signal: AbortSignal,
  classify: (error: unknown) => RetryDecision,
): Promise<T> {
  const maxRetries = options.maxRetries ?? DEFAULT_MAX_RETRIES;
  for (let attempt = 0; ; attempt++) {
    signal.throwIfAborted();
    try {
      return await cancellable(signal, () => run(attempt, signal));
    } catch (error) {
      signal.throwIfAborted();
      if (attempt >= maxRetries) throw error;
      const decision = classify(error);
      if (!decision.retryable) throw error;
      const waitMs = retryDelayMs(decision.headers, attempt, options, decision.retryAfterMs);
      await sleepWithSignal(signal, waitMs);
    }
  }
}

function classifyAdapterError(error: unknown): RetryDecision {
  if (error instanceof AdapterError) {
    return {
      retryable: isRetryableStatus(error.status),
      retryAfterMs: error.retryAfterMs,
    };
  }
  if (!error || typeof error !== "object") {
    return { retryable: false };
  }
  const obj = error as Record<string, unknown>;
  const retryable =
    typeof obj.status === "number" ? isRetryableStatus(obj.status) : obj.retryable === true;
  return {
    retryable,
    headers: toHeaders(obj.headers),
    retryAfterMs: typeof obj.retryAfterMs === "number" ? obj.retryAfterMs : undefined,
  };
}

export function retryAdapter<T>(
  run: () => Promise<T>,
  options: RetryOptions,
  signal: AbortSignal = new AbortController().signal,
): Promise<T> {
  return runWithRetry(() => run(), options, signal, classifyAdapterError);
}
