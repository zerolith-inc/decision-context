import type { Questions } from "./types.js";

function isObjectRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

export function compareCodePoints(a: string, b: string): number {
  const left = Array.from(a);
  const right = Array.from(b);
  const limit = Math.min(left.length, right.length);
  for (let i = 0; i < limit; i++) {
    const diff = left[i].codePointAt(0)! - right[i].codePointAt(0)!;
    if (diff !== 0) return diff;
  }
  return left.length - right.length;
}

export function sortedJSON(value: unknown, pretty = false): string {
  // Proxy ownKeys preserves code-point order even for integer-like keys.
  return JSON.stringify(
    value,
    (_, v) =>
      isObjectRecord(v)
        ? new Proxy(v, { ownKeys: (obj) => Object.keys(obj).sort(compareCodePoints) })
        : v,
    pretty ? 2 : undefined,
  );
}

export function wireQuestions(questions: Questions): Questions {
  const entries = Object.entries(questions).map(([name, q]) => {
    let criteria: unknown;
    if (q.type === "score") {
      criteria = q.criteria;
    } else if (q.type === "choice") {
      criteria = Object.fromEntries(Object.entries(q.criteria).map(([k, v]) => [k, v || null]));
    } else {
      criteria =
        q.criteria && Object.keys(q.criteria).length
          ? { true: q.criteria.true ?? null, false: q.criteria.false ?? null }
          : null;
    }
    return [name, { type: q.type, instructions: q.instructions ?? null, criteria }];
  });
  return Object.fromEntries(entries) as Questions;
}

function toWellFormedDeep(value: unknown): unknown {
  if (typeof value === "string") return value.toWellFormed();
  if (Array.isArray(value)) return value.map(toWellFormedDeep);
  if (isObjectRecord(value)) {
    return Object.fromEntries(
      Object.entries(value).map(([k, v]) => [k.toWellFormed(), toWellFormedDeep(v)]),
    );
  }
  return value;
}

export async function computeInputHash(state: string, questions: Questions): Promise<string> {
  const canonical = sortedJSON(toWellFormedDeep({ questions: wireQuestions(questions), state }));
  const bytes = new TextEncoder().encode(canonical);
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest), (b) => b.toString(16).padStart(2, "0")).join("");
}
