export function compare(a: string, b: string) {
  const left = Array.from(a),
    right = Array.from(b);
  for (let i = 0; i < Math.min(left.length, right.length); i++) {
    const diff = left[i].codePointAt(0)! - right[i].codePointAt(0)!;
    if (diff) return diff;
  }
  return left.length - right.length;
}
export const record = (x: unknown): x is Record<string, unknown> =>
  !!x && typeof x === "object" && !Array.isArray(x);
export function sortedJSON(value: unknown, pretty = false): string {
  // Proxy ownKeys preserves lexical order even for integer-like keys.
  return JSON.stringify(
    value,
    (_, v) => (record(v) ? new Proxy(v, { ownKeys: (obj) => Object.keys(obj).sort(compare) }) : v),
    pretty ? 2 : undefined,
  );
}
export const env = (key: string) =>
  typeof process === "undefined" ? undefined : process.env?.[key];
export async function cancellable<T>(signal: AbortSignal, run: () => Promise<T> | T): Promise<T> {
  signal.throwIfAborted();
  let abort: () => void;
  const stop = new Promise<never>((_, reject) => {
    abort = () => reject(signal.reason);
    signal.addEventListener("abort", abort, { once: true });
  });
  try {
    return await Promise.race([stop, run()]);
  } finally {
    signal.removeEventListener("abort", abort!);
  }
}
export async function readBytes(body: ReadableStream<Uint8Array> | null, limit: number) {
  const reader = body?.getReader();
  if (!reader) return new Uint8Array();
  const parts: Uint8Array[] = [];
  let size = 0;
  while (size < limit) {
    const { done, value } = await reader.read();
    if (done) break;
    const part = value.subarray(0, limit - size);
    parts.push(part);
    size += part.length;
  }
  if (size === limit) void reader.cancel().catch(() => {});
  const data = new Uint8Array(size);
  let offset = 0;
  for (const p of parts) {
    data.set(p, offset);
    offset += p.length;
  }
  return data;
}
