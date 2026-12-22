import { cancellable, record } from "../util.js";
export interface RetryOptions {
  timeoutMs?: number;
  maxRetries?: number;
  backoffInitialMs?: number;
  backoffMaxMs?: number;
  backoffJitter?: number;
  maxRetryAfterMs?: number;
}
function delay(
  headers: Headers | undefined,
  attempt: number,
  options: RetryOptions,
  retryAfterMs?: number,
) {
  const {
    backoffInitialMs = 500,
    backoffMaxMs = 5000,
    backoffJitter = 0.25,
    maxRetryAfterMs = 60000,
  } = options;
  const valid = (n: number) => Number.isFinite(n) && n >= 0 && n <= maxRetryAfterMs;
  if (retryAfterMs !== undefined && valid(retryAfterMs)) return retryAfterMs;
  const ms = headers?.get("retry-after-ms")?.trim();
  if (ms && valid(Number(ms))) return Number(ms);
  const retry = headers?.get("retry-after")?.trim();
  if (retry) {
    const n = Number.isNaN(Number(retry)) ? Date.parse(retry) - Date.now() : Number(retry) * 1000;
    if (valid(n)) return n;
  }
  return Math.round(
    Math.min(backoffInitialMs * 2 ** attempt, backoffMaxMs) * (1 - Math.random() * backoffJitter),
  );
}
async function sleep(signal: AbortSignal, wait: number) {
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    await cancellable(
      signal,
      () =>
        new Promise<void>((resolve) => {
          timer = setTimeout(resolve, wait);
        }),
    );
  } finally {
    clearTimeout(timer);
  }
}
function retryable(status: number) {
  return status === 408 || status === 429 || (status >= 500 && status < 600);
}
function headerGetter(value: unknown): Headers | undefined {
  if (!value || typeof value !== "object") return undefined;
  if (typeof (value as Headers).get === "function") return value as Headers;
  if (record(value)) {
    const entries = Object.entries(value).filter(
      (entry): entry is [string, string] => typeof entry[1] === "string",
    );
    if (entries.length) return new Headers(entries);
  }
  return undefined;
}
export async function retryAdapter<T>(
  run: () => Promise<T>,
  options: RetryOptions,
  signal: AbortSignal = new AbortController().signal,
) {
  for (let i = 0; ; i++) {
    try {
      return await cancellable(signal, run);
    } catch (error) {
      signal.throwIfAborted();
      if (
        i >= (options.maxRetries ?? 2) ||
        !record(error) ||
        !(typeof error.status === "number" ? retryable(error.status) : error.retryable === true)
      )
        throw error;
      await sleep(
        signal,
        delay(
          headerGetter(error.headers),
          i,
          options,
          typeof error.retryAfterMs === "number" ? error.retryAfterMs : undefined,
        ),
      );
    }
  }
}
export async function post(
  url: string,
  key: string | undefined,
  payload: unknown,
  options: RetryOptions,
  signal: AbortSignal = new AbortController().signal,
) {
  const init = {
    method: "POST",
    headers: {
      "Content-Type": "application/json",
      ...(key ? { Authorization: "Bearer " + key } : {}),
    },
    body: JSON.stringify(payload),
  };
  for (let i = 0; ; i++) {
    signal.throwIfAborted();
    const attempt = AbortSignal.any([signal, AbortSignal.timeout(options.timeoutMs ?? 10000)]);
    let response: Response | undefined;
    try {
      const text = await cancellable(attempt, async () => {
        response = await fetch(url, { ...init, signal: attempt });
        if (!response.ok) {
          void response.body?.cancel().catch(() => {});
          throw Error("HTTP " + response.status);
        }
        return response.text();
      });
      return JSON.parse(text);
    } catch (error) {
      signal.throwIfAborted();
      const status = response?.status;
      if (
        i >= (options.maxRetries ?? 2) ||
        error instanceof SyntaxError ||
        (status && !response?.ok && !retryable(status))
      )
        throw error;
      const wait = delay(response?.headers, i, options);
      await sleep(signal, wait);
    }
  }
}
