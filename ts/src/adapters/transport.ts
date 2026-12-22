import ky from "ky";
import { AdapterError } from "../errors.js";
import { isRetryableStatus, parseRetryAfterMs, runWithRetry, type RetryOptions } from "./retry.js";

const DEFAULT_TIMEOUT_MS = 10000;
const ERROR_BODY_MAX_BYTES = 4096;

export interface TransportOptions extends RetryOptions {
  fetch?: typeof globalThis.fetch;
}

export interface JsonResponse {
  status: number;
  data: unknown;
  rawText: string;
}

export async function readBodyPrefix(
  body: ReadableStream<Uint8Array> | null,
  maxBytes = ERROR_BODY_MAX_BYTES,
): Promise<string> {
  const reader = body?.getReader();
  if (!reader) return "";

  const chunks: Uint8Array[] = [];
  let total = 0;

  while (total < maxBytes) {
    const { done, value } = await reader.read();
    if (done) break;
    const slice = value.subarray(0, maxBytes - total);
    chunks.push(slice);
    total += slice.length;
  }

  if (total === maxBytes) {
    void reader.cancel().catch(() => {});
  }

  const merged = new Uint8Array(total);
  let offset = 0;
  for (const chunk of chunks) {
    merged.set(chunk, offset);
    offset += chunk.length;
  }

  // stream: true drops any incomplete trailing UTF-8 byte sequence safely.
  return new TextDecoder("utf-8", { fatal: false }).decode(merged, { stream: true });
}

function nonEmptyString(value: unknown): string | undefined {
  if (typeof value !== "string") return undefined;
  const trimmed = value.trim();
  return trimmed.length > 0 ? trimmed : undefined;
}

export function extractErrorDetail(rawText: string): string {
  const trimmed = rawText.trim();
  if (!trimmed) return "";

  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (typeof parsed === "object" && parsed !== null && !Array.isArray(parsed)) {
      const obj = parsed as Record<string, unknown>;
      const nestedError = obj.error as Record<string, unknown> | undefined;
      const errors = Array.isArray(obj.errors) ? obj.errors : undefined;
      const firstError = errors?.[0] as Record<string, unknown> | undefined;
      return (
        nonEmptyString(nestedError?.message) ??
        nonEmptyString(firstError?.message) ??
        nonEmptyString(obj.message) ??
        nonEmptyString(obj.detail) ??
        trimmed
      );
    }
  } catch {
    // Plain text upstream error body.
  }

  return trimmed;
}

function classifyTransportError(error: unknown) {
  if (error instanceof AdapterError) {
    return {
      retryable: isRetryableStatus(error.status),
      retryAfterMs: error.retryAfterMs,
    };
  }
  if (error instanceof SyntaxError) {
    return { retryable: false };
  }
  if (error instanceof Error && (error.name === "TimeoutError" || error.name === "NetworkError")) {
    return { retryable: true };
  }
  if (error instanceof TypeError) {
    return { retryable: true };
  }
  return { retryable: false };
}

export function postJson(
  url: string,
  apiKey: string | undefined,
  payload: unknown,
  options: TransportOptions,
  signal: AbortSignal = new AbortController().signal,
): Promise<JsonResponse> {
  const headers: Record<string, string> = {
    "Content-Type": "application/json",
    ...(apiKey ? { Authorization: `Bearer ${apiKey}` } : {}),
  };

  return runWithRetry(
    async (_attempt, outerSignal) => {
      // Disable ky's built-in throwHttpErrors so error bodies are streamed up to 4 KiB safely.
      const response = await ky.post(url, {
        headers,
        json: payload,
        retry: 0,
        throwHttpErrors: false,
        timeout: options.timeoutMs ?? DEFAULT_TIMEOUT_MS,
        signal: outerSignal,
        fetch: options.fetch ?? globalThis.fetch,
      });

      if (!response.ok) {
        const body = await readBodyPrefix(response.body, ERROR_BODY_MAX_BYTES).catch(() => "");
        const detail = extractErrorDetail(body);
        const status = response.status;
        const retryAfterMs = parseRetryAfterMs(response.headers, options.maxRetryAfterMs);
        throw new AdapterError(detail ? `HTTP ${status}: ${detail}` : `HTTP ${status}`, {
          status,
          body,
          retryAfterMs,
        });
      }

      const rawText = await response.text();
      return {
        status: response.status,
        data: JSON.parse(rawText) as unknown,
        rawText,
      };
    },
    options,
    signal,
    classifyTransportError,
  );
}
