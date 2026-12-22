import type { DecisionTrace, Questions, Thresholds } from "./types.js";
import { route, validateThresholds } from "./router.js";
import { record, sortedJSON } from "./util.js";
export function wireQuestions(questions: Questions): Questions {
  return Object.fromEntries(
    Object.entries(questions).map(([name, q]) => {
      const criteria =
        q.type === "score"
          ? q.criteria
          : q.type === "choice"
            ? Object.fromEntries(Object.entries(q.criteria).map(([k, v]) => [k, v || null]))
            : q.criteria && Object.keys(q.criteria).length
              ? { true: q.criteria.true ?? null, false: q.criteria.false ?? null }
              : null;
      return [name, { type: q.type, instructions: q.instructions ?? null, criteria }];
    }),
  ) as Questions;
}
function wellFormed(value: unknown): unknown {
  if (typeof value === "string") return value.toWellFormed();
  if (Array.isArray(value)) return value.map(wellFormed);
  if (record(value))
    return Object.fromEntries(
      Object.entries(value).map(([key, v]) => [key.toWellFormed(), wellFormed(v)]),
    );
  return value;
}
export async function computeInputHash(state: string, questions: Questions) {
  const bytes = new TextEncoder().encode(
    sortedJSON(wellFormed({ questions: wireQuestions(questions), state })),
  );
  const digest = await crypto.subtle.digest("SHA-256", bytes);
  return Array.from(new Uint8Array(digest), (n) => n.toString(16).padStart(2, "0")).join("");
}
const empty = () => ({ accepted: 0, rejected: 0, uncertain: 0, refusal: 0 });
type Counts = ReturnType<typeof empty>;
function rates(c: Counts, total: number) {
  const d = total || 1;
  return {
    accepted: c.accepted / d,
    rejected: c.rejected / d,
    uncertain: c.uncertain / d,
    refusal: c.refusal / d,
  };
}
export function replay(
  traces: readonly Pick<DecisionTrace, "answers" | "calibrated">[],
  thresholds: Thresholds,
) {
  validateThresholds(thresholds);
  const counts = empty();
  const byQuestion: Record<string, { total: number; counts: Counts; rates: Counts }> =
    Object.create(null);
  let totalAnswers = 0,
    uncalibratedTraces = 0;
  for (const trace of traces) {
    if (!trace.calibrated) uncalibratedTraces++;
    for (const [name, a] of Object.entries(trace.answers)) {
      const status = route(a, thresholds).status;
      counts[status]++;
      totalAnswers++;
      const group = (byQuestion[name] ??= { total: 0, counts: empty(), rates: empty() });
      group.total++;
      group.counts[status]++;
    }
  }
  for (const g of Object.values(byQuestion)) g.rates = rates(g.counts, g.total);
  return {
    thresholds,
    totalAnswers,
    totalTraces: traces.length,
    uncalibratedTraces,
    counts,
    rates: rates(counts, totalAnswers),
    byQuestion,
  };
}
export type ReplayReport = ReturnType<typeof replay>;
