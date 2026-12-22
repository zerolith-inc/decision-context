import ky from "ky";
import {
  AdapterConfigError,
  AdapterError,
  AdapterProtocolError,
  ValidationError,
} from "../errors.js";
import { ERROR_BODY_MAX_BYTES, extractErrorDetail, readBodyPrefix } from "./error-body.js";
import {
  cancellable,
  isRetryableStatus,
  parseRetryAfterMs,
  runWithRetry,
  type RetryOptions,
} from "./retry.js";

const DEFAULT_TIMEOUT_MS = 10000;

const RETRYABLE_ERROR_CODES = new Set([
  "ECONNRESET",
  "ECONNREFUSED",
  "ECONNABORTED",
  "ETIMEDOUT",
  "EPIPE",
  "ENOTFOUND",
  "EAI_AGAIN",
  "EHOSTUNREACH",
  "ENETUNREACH",
]);

export interface TransportOptions extends RetryOptions {
  fetch?: typeof globalThis.fetch;
}

export interface JsonResponse {
  status: number;
  data: unknown;
  rawText: string;
}

function isRetryableErrorCode(error: Error): boolean {
  const direct = (error as { code?: unknown }).code;
  const cause = (error as { cause?: unknown }).cause;
  const code =
    typeof direct === "string"
      ? direct
      : typeof cause === "object" &&
          cause !== null &&
          typeof (cause as { code?: unknown }).code === "string"
        ? (cause as { code: string }).code
        : undefined;
  return !!code && (RETRYABLE_ERROR_CODES.has(code) || code.startsWith("UND_ERR_"));
}

function classifyTransportError(error: unknown) {
  if (error instanceof AdapterError) {
    return { retryable: isRetryableStatus(error.status), retryAfterMs: error.retryAfterMs };
  }
  if (
    error instanceof ValidationError ||
    error instanceof AdapterConfigError ||
    error instanceof AdapterProtocolError ||
    error instanceof SyntaxError
  ) {
    return { retryable: false };
  }
  if (error instanceof Error) {
    if (error.name === "AbortError") return { retryable: false };
    if (
      error.name === "TimeoutError" ||
      error.name === "NetworkError" ||
      isRetryableErrorCode(error)
    ) {
      return { retryable: true };
    }
  }
  return { retryable: error instanceof TypeError };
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
      const timeoutSignal = AbortSignal.timeout(options.timeoutMs ?? DEFAULT_TIMEOUT_MS);
      const attemptSignal = AbortSignal.any([outerSignal, timeoutSignal]);
      try {
        // Disable ky's throwHttpErrors and internal timeout so attemptSignal guards headers and body.
        const response = await cancellable(attemptSignal, () =>
          ky.post(url, {
            headers,
            json: payload,
            retry: 0,
            throwHttpErrors: false,
            timeout: false,
            signal: attemptSignal,
            fetch: options.fetch ?? globalThis.fetch,
          }),
        );
        if (!response.ok) {
          const body = await readBodyPrefix(
            response.body,
            ERROR_BODY_MAX_BYTES,
            attemptSignal,
          ).catch(() => "");
          if (outerSignal.aborted) throw outerSignal.reason;
          const detail = extractErrorDetail(body);
          const status = response.status;
          const retryAfterMs = parseRetryAfterMs(response.headers, options.maxRetryAfterMs);
          throw new AdapterError(detail ? `HTTP ${status}: ${detail}` : `HTTP ${status}`, {
            status,
            body,
            retryAfterMs,
          });
        }
        const rawText = await cancellable(attemptSignal, () => response.text()).catch((error) => {
          if (attemptSignal.aborted) void response.body?.cancel().catch(() => {});
          throw error;
        });
        return { status: response.status, data: JSON.parse(rawText) as unknown, rawText };
      } catch (error) {
        if (outerSignal.aborted) throw outerSignal.reason;
        if (error instanceof AdapterError) throw error;
        if (timeoutSignal.aborted) throw timeoutSignal.reason;
        throw error;
      }
    },
    options,
    signal,
    classifyTransportError,
  );
}
