import { AdapterProtocolError } from "../errors.js";
import { wireQuestions } from "../hash.js";
import { isPlainObject, RawAnswerSchema } from "../schemas.js";
import type { AdapterUsage, Question, Questions, RawAnswer } from "../types.js";

function failProtocol(message = "adapter protocol error"): never {
  throw new AdapterProtocolError(message);
}

function assertProbability(value: unknown): number {
  if (typeof value !== "number" || !Number.isFinite(value) || value < 0 || value > 1) {
    failProtocol("invalid probability value");
  }
  return value;
}

function clampUnitInterval(value: unknown): number {
  if (typeof value !== "number" || !Number.isFinite(value)) {
    failProtocol("invalid probability value");
  }
  return Math.min(1, Math.max(0, value));
}

export function sanitizeText(value: string): string {
  return value
    .replace(/[\uD800-\uDFFF]/gu, "\uFFFD")
    .replace(/[\p{Cc}\uFDD0-\uFDEF\uFFFE\uFFFF]/gu, (ch) => ("\n\r\t".includes(ch) ? ch : " "));
}

export function sanitizeQuestions(questions: Questions): Questions {
  return JSON.parse(
    JSON.stringify(wireQuestions(questions), (_, value) =>
      typeof value === "string" ? sanitizeText(value) : value,
    ),
  ) as Questions;
}

export function indexScoreProbabilities<T>(
  criteria: readonly string[],
  values: Record<string, T>,
): Record<string, T> {
  const validIndices = new Set(criteria.map((_, index) => String(index)));
  if (Object.keys(values).every((key) => validIndices.has(key))) {
    return values;
  }
  return Object.fromEntries(
    Object.entries(values).map(([label, value]) => {
      const index = criteria.indexOf(label);
      if (index < 0) failProtocol(`unknown score label: ${label}`);
      return [String(index), value];
    }),
  );
}

export function checkAnswers(questions: Questions, answers: Record<string, RawAnswer>): void {
  for (const [name, question] of Object.entries(questions)) {
    if (!answers || !Object.hasOwn(answers, name)) {
      failProtocol(`missing answer for question: ${name}`);
    }
    const answer = answers[name];
    if (!RawAnswerSchema.safeParse(answer).success) {
      failProtocol(`invalid answer schema for question: ${name}`);
    }
    if (answer.type === "refusal") continue;
    if (answer.type !== question.type) {
      failProtocol(`answer type mismatch for question: ${name}`);
    }
    if (answer.type === "noul") continue;

    const probEntries = Object.entries(answer.probabilities);
    if (probEntries.length === 0) {
      failProtocol(`empty probabilities for question: ${name}`);
    }

    if (question.type === "choice" && answer.type === "choice") {
      if (!Object.hasOwn(question.criteria, answer.choice)) {
        failProtocol(`unknown choice winner for question: ${name}`);
      }
      const allowedKeys = new Set(Object.keys(question.criteria));
      for (const [key] of probEntries) {
        if (!allowedKeys.has(key)) {
          failProtocol(`unexpected probability key "${key}" for question: ${name}`);
        }
      }
      continue;
    }

    if (question.type === "score" && answer.type === "score") {
      if (answer.score < 0 || answer.score > question.criteria.length - 1) {
        failProtocol(`score out of range for question: ${name}`);
      }
      const allowedKeys = new Set(question.criteria.map((_, index) => String(index)));
      for (const [key] of probEntries) {
        if (!allowedKeys.has(key)) {
          failProtocol(`unexpected score key "${key}" for question: ${name}`);
        }
      }
    }
  }
}

export function normalizeSystemOneAnswer(question: Question, raw: unknown): RawAnswer {
  if (!isPlainObject(raw)) {
    failProtocol("answer must be an object");
  }
  if (
    raw.type === "refusal" ||
    raw.refusal === true ||
    (typeof raw.refusal === "string" && raw.refusal.length > 0)
  ) {
    const reason = raw.reason ?? raw.refusal;
    return typeof reason === "string" ? { type: "refusal", reason } : { type: "refusal" };
  }
  if (question.type === "noul") {
    return { type: "noul", noul: clampUnitInterval(raw.noul) };
  }
  const source = raw.probabilities ?? raw.scores;
  if (!isPlainObject(source)) {
    failProtocol("missing probabilities object");
  }
  const probabilities = Object.fromEntries(
    Object.entries(source).map(([key, value]) => [key, assertProbability(value)]),
  );
  const maxProb = Object.values(probabilities).reduce((max, value) => Math.max(max, value), 0);
  const confidence = assertProbability(raw.confidence ?? maxProb);

  if (question.type === "choice" && typeof raw.choice === "string") {
    return { type: "choice", choice: raw.choice, probabilities, confidence };
  }
  if (question.type === "score" && typeof raw.score === "number") {
    return { type: "score", score: raw.score, probabilities, confidence };
  }
  return failProtocol("invalid answer payload");
}

function pickTokenCount(...candidates: unknown[]): number | undefined {
  for (const candidate of candidates) {
    if (typeof candidate === "number" && Number.isFinite(candidate)) return candidate;
  }
  return undefined;
}

export function normalizeUsage(usage: unknown): AdapterUsage | undefined {
  if (!isPlainObject(usage)) return undefined;
  const inputTokens = pickTokenCount(usage.inputTokens, usage.input_tokens, usage.prompt_tokens);
  const outputTokens = pickTokenCount(
    usage.outputTokens,
    usage.output_tokens,
    usage.completion_tokens,
  );
  if (inputTokens === undefined && outputTokens === undefined) return undefined;
  return {
    ...(inputTokens !== undefined ? { inputTokens } : {}),
    ...(outputTokens !== undefined ? { outputTokens } : {}),
  };
}
