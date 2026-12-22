import { route, validateThresholds } from "./router.js";
import type { DecisionTrace, Thresholds } from "./types.js";

interface StatusCounts {
  accepted: number;
  rejected: number;
  uncertain: number;
  refusal: number;
}

function emptyCounts(): StatusCounts {
  return { accepted: 0, rejected: 0, uncertain: 0, refusal: 0 };
}

function computeRates(counts: StatusCounts, total: number): StatusCounts {
  const divisor = total || 1;
  return {
    accepted: counts.accepted / divisor,
    rejected: counts.rejected / divisor,
    uncertain: counts.uncertain / divisor,
    refusal: counts.refusal / divisor,
  };
}

export function replay(
  traces: readonly Pick<DecisionTrace, "answers" | "calibrated">[],
  thresholds: Thresholds,
) {
  validateThresholds(thresholds);

  const counts = emptyCounts();
  const byQuestion: Record<string, { total: number; counts: StatusCounts; rates: StatusCounts }> =
    Object.create(null);

  let totalAnswers = 0;
  let uncalibratedTraces = 0;

  for (const trace of traces) {
    if (!trace.calibrated) {
      uncalibratedTraces++;
    }
    for (const [name, answer] of Object.entries(trace.answers)) {
      const status = route(answer, thresholds).status;
      counts[status]++;
      totalAnswers++;
      const group = (byQuestion[name] ??= {
        total: 0,
        counts: emptyCounts(),
        rates: emptyCounts(),
      });
      group.total++;
      group.counts[status]++;
    }
  }

  for (const group of Object.values(byQuestion)) {
    group.rates = computeRates(group.counts, group.total);
  }

  return {
    thresholds,
    totalTraces: traces.length,
    uncalibratedTraces,
    totalAnswers,
    counts,
    rates: computeRates(counts, totalAnswers),
    byQuestion,
  };
}

export type ReplayReport = ReturnType<typeof replay>;
