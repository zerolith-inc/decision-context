import { cancellable } from "./retry.js";

export const ERROR_BODY_MAX_BYTES = 4096;

export function truncateUtf8Bytes(text: string, maxBytes = ERROR_BODY_MAX_BYTES): string {
  const bytes = new TextEncoder().encode(text);
  if (bytes.byteLength <= maxBytes) return text.toWellFormed();
  // stream: true drops any incomplete trailing UTF-8 byte sequence safely.
  return new TextDecoder("utf-8", { fatal: false }).decode(bytes.subarray(0, maxBytes), {
    stream: true,
  });
}

export async function readBodyPrefix(
  body: ReadableStream<Uint8Array> | null,
  maxBytes = ERROR_BODY_MAX_BYTES,
  signal?: AbortSignal,
): Promise<string> {
  const reader = body?.getReader();
  if (!reader) return "";
  const onAbort = () => void reader.cancel().catch(() => {});
  signal?.addEventListener("abort", onAbort, { once: true });
  try {
    const chunks: Uint8Array[] = [];
    let total = 0;
    while (total < maxBytes) {
      if (signal?.aborted) break;
      let next: ReadableStreamReadResult<Uint8Array>;
      try {
        next = await (signal ? cancellable(signal, () => reader.read()) : reader.read());
      } catch {
        break;
      }
      if (next.done) break;
      const slice = next.value.subarray(0, maxBytes - total);
      chunks.push(slice);
      total += slice.length;
    }
    if (total === maxBytes || signal?.aborted) void reader.cancel().catch(() => {});
    const merged = new Uint8Array(total);
    let offset = 0;
    for (const chunk of chunks) {
      merged.set(chunk, offset);
      offset += chunk.length;
    }
    return new TextDecoder("utf-8", { fatal: false }).decode(merged, { stream: true });
  } finally {
    signal?.removeEventListener("abort", onAbort);
  }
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
