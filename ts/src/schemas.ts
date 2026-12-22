import { z } from "zod";
import type { Thresholds } from "./types.js";

export function isPlainObject(value: unknown): value is Record<string, unknown> {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const proto = Object.getPrototypeOf(value);
  return proto === null || Object.getPrototypeOf(proto) === null;
}

export const Int32Schema = z.number().int().min(-2147483648).max(2147483647);

export const ProbabilitySchema = z.number().finite().min(0).max(1);

export const MetadataSchema = z.custom<Record<string, string>>(
  (val) => isPlainObject(val) && Object.values(val).every((v) => typeof v === "string"),
  "metadata must be a plain object with string values",
);

export const ContextChunkSchema = z.object({
  id: z.string().refine((s) => s.trim().length > 0, "chunk id must be non-empty"),
  content: z.string(),
  metadata: MetadataSchema.optional(),
  priority: Int32Schema.nullish(),
});

export const ThresholdsOverrideSchema = z.custom<Partial<Thresholds>>(
  (val) => isPlainObject(val),
  "thresholds must be a plain object",
);

export const ThresholdsSchema = z
  .object({
    accept: ProbabilitySchema,
    reject: ProbabilitySchema,
  })
  .refine((t) => t.reject <= t.accept, "reject must be less than or equal to accept");

const NoulCriteriaSchema = z.custom<Partial<Record<"true" | "false", string | null>> | null>(
  (val) =>
    val == null ||
    (isPlainObject(val) &&
      Object.entries(val).every(
        ([key, value]) =>
          (key === "true" || key === "false") && (value === null || typeof value === "string"),
      )),
  "invalid noul criteria",
);

const ChoiceCriteriaSchema = z.custom<Record<string, string | null>>((val) => {
  if (!isPlainObject(val)) return false;
  const entries = Object.entries(val);
  return (
    entries.length >= 2 &&
    entries.length <= 255 &&
    entries.every(([key, value]) => key.length > 0 && (value === null || typeof value === "string"))
  );
}, "invalid choice criteria");

const ScoreCriteriaSchema = z
  .array(z.string().refine((s) => s.trim().length > 0, "score level must be non-empty"))
  .min(2)
  .max(10);

const hasNonEmptyText = (value: unknown): boolean =>
  typeof value === "string" && value.trim().length > 0;

export const NoulQuestionSchema = z
  .object({
    type: z.literal("noul"),
    instructions: z.string().nullish(),
    criteria: NoulCriteriaSchema.optional(),
    thresholds: ThresholdsOverrideSchema.nullish(),
  })
  .refine(
    (q) =>
      hasNonEmptyText(q.instructions) ||
      (q.criteria != null && Object.values(q.criteria).some(hasNonEmptyText)),
    "noul question requires non-empty instructions or criteria",
  );

export const ChoiceQuestionSchema = z.object({
  type: z.literal("choice"),
  instructions: z.string().nullish(),
  criteria: ChoiceCriteriaSchema,
  thresholds: ThresholdsOverrideSchema.nullish(),
});

export const ScoreQuestionSchema = z.object({
  type: z.literal("score"),
  instructions: z.string().nullish(),
  criteria: ScoreCriteriaSchema,
  thresholds: ThresholdsOverrideSchema.nullish(),
});

export const QuestionSchema = z.discriminatedUnion("type", [
  NoulQuestionSchema,
  ChoiceQuestionSchema,
  ScoreQuestionSchema,
]);

export const QuestionsSchema = z.record(z.string().min(1), QuestionSchema).refine((qs) => {
  const count = Object.keys(qs).length;
  return count >= 1 && count <= 100;
}, "questions batch size must be between 1 and 100");

export const RefusalAnswerSchema = z.object({
  type: z.literal("refusal"),
  reason: z.string().optional(),
});

export const RawAnswerSchema = z.discriminatedUnion("type", [
  z.object({
    type: z.literal("noul"),
    noul: ProbabilitySchema,
  }),
  z.object({
    type: z.literal("choice"),
    choice: z.string().min(1),
    probabilities: z.record(z.string(), ProbabilitySchema),
    confidence: ProbabilitySchema,
  }),
  z.object({
    type: z.literal("score"),
    score: z.number().finite().min(0),
    probabilities: z.record(z.string(), ProbabilitySchema),
    confidence: ProbabilitySchema,
  }),
  RefusalAnswerSchema,
]);

export const DecisionRequestSchema = z.object({
  questions: z.unknown(),
  chunks: z.array(ContextChunkSchema).nullish(),
  input: z.unknown().optional(),
  model: z.string().nullish(),
  thresholds: ThresholdsOverrideSchema.nullish(),
  stateBudget: z
    .custom<{ maxChars?: number }>(
      (val) => isPlainObject(val),
      "stateBudget must be a plain object",
    )
    .nullish(),
  signal: z.instanceof(AbortSignal).optional(),
});
