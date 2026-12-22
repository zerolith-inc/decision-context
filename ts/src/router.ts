import {
  ValidationError,
  type Thresholds,
  type RawAnswer,
  type RoutedAnswer,
  type Questions,
} from "./types.js";
import { record } from "./util.js";
export function validateThresholds(t: Thresholds) {
  if (
    !Number.isFinite(t.accept) ||
    !Number.isFinite(t.reject) ||
    t.reject < 0 ||
    t.accept > 1 ||
    t.reject > t.accept
  )
    throw new ValidationError("invalid_thresholds");
  return t;
}
const text = (v: unknown) => typeof v === "string" && !!v.trim();
export function validateQuestions(
  questions: Questions,
  request?: Partial<Thresholds>,
  defaults?: Partial<Thresholds>,
) {
  if (!record(questions) || !Object.keys(questions).length || Object.keys(questions).length > 100)
    throw new ValidationError("invalid_questions");
  return Object.fromEntries(
    Object.entries(questions).map(([name, q]) => {
      if (!name || !q || (q.instructions != null && typeof q.instructions !== "string"))
        throw new ValidationError("invalid_question");
      const c = q.criteria;
      const pairs = c != null && record(c) ? Object.entries(c) : [];
      const validValues = pairs.every(([, v]) => v === null || typeof v === "string");
      const valid =
        q.type === "noul"
          ? (c == null || record(c)) &&
            validValues &&
            pairs.every(([k]) => k === "true" || k === "false") &&
            (text(q.instructions) || pairs.some(([, v]) => text(v)))
          : q.type === "choice"
            ? validValues && pairs.length >= 2 && pairs.length <= 255 && pairs.every(([k]) => k)
            : q.type === "score" &&
              Array.isArray(c) &&
              c.length >= 2 &&
              c.length <= 10 &&
              c.every(text);
      if (!valid) throw new ValidationError("invalid_question");
      if ([q.thresholds, request, defaults].some((t) => t != null && !record(t)))
        throw new ValidationError("invalid_thresholds");
      return [
        name,
        validateThresholds({
          accept: q.thresholds?.accept ?? request?.accept ?? defaults?.accept ?? 0.8,
          reject: q.thresholds?.reject ?? request?.reject ?? defaults?.reject ?? 0.2,
        }),
      ];
    }),
  );
}
export function route(answer: RawAnswer, thresholds: Thresholds): RoutedAnswer {
  validateThresholds(thresholds);
  if (answer.type === "refusal") return { answer, status: "refusal", thresholds };
  const v = answer.type === "noul" ? answer.noul : answer.confidence;
  return {
    answer,
    thresholds,
    status: v >= thresholds.accept ? "accepted" : v <= thresholds.reject ? "rejected" : "uncertain",
  };
}
