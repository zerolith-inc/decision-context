import { ValidationError } from "./errors.js";
import { QuestionsSchema, ThresholdsOverrideSchema, ThresholdsSchema } from "./schemas.js";
import type { Question, Questions, RawAnswer, RoutedAnswer, Thresholds } from "./types.js";

const DEFAULT_THRESHOLDS: Thresholds = { accept: 0.8, reject: 0.2 };

export function validateThresholds(thresholds: Thresholds): Thresholds {
  const parsed = ThresholdsSchema.safeParse(thresholds);
  if (!parsed.success) {
    throw new ValidationError("invalid_thresholds");
  }
  return parsed.data;
}

export function resolveThresholds(
  question: Question,
  request?: Partial<Thresholds> | null,
  defaults?: Partial<Thresholds> | null,
): Thresholds {
  for (const candidate of [question.thresholds, request, defaults]) {
    if (candidate != null && !ThresholdsOverrideSchema.safeParse(candidate).success) {
      throw new ValidationError("invalid_thresholds");
    }
  }
  return validateThresholds({
    accept:
      question.thresholds?.accept ??
      request?.accept ??
      defaults?.accept ??
      DEFAULT_THRESHOLDS.accept,
    reject:
      question.thresholds?.reject ??
      request?.reject ??
      defaults?.reject ??
      DEFAULT_THRESHOLDS.reject,
  });
}

export function validateQuestions(
  questions: Questions,
  request?: Partial<Thresholds> | null,
  defaults?: Partial<Thresholds> | null,
): Record<string, Thresholds> {
  const parsed = QuestionsSchema.safeParse(questions);
  if (!parsed.success) {
    const issue = parsed.error.issues[0];
    if (issue?.path.includes("thresholds")) {
      throw new ValidationError("invalid_thresholds");
    }
    throw new ValidationError("invalid_question");
  }
  return Object.fromEntries(
    Object.entries(questions).map(([name, question]) => [
      name,
      resolveThresholds(question, request, defaults),
    ]),
  );
}

export function route(answer: RawAnswer, thresholds: Thresholds): RoutedAnswer {
  validateThresholds(thresholds);
  if (answer.type === "refusal") {
    return { answer, status: "refusal", thresholds };
  }
  const value = answer.type === "noul" ? answer.noul : answer.confidence;
  const status =
    value >= thresholds.accept ? "accepted" : value <= thresholds.reject ? "rejected" : "uncertain";
  return { answer, thresholds, status };
}
