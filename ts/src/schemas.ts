import { z } from "zod";
import type { Questions, Thresholds } from "./types.js";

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

export const ThresholdsOverrideSchema = z.custom<Partial<Thresholds>>((val) => {
  if (!isPlainObject(val)) return false;
  for (const key of ["accept", "reject"] as const) {
    if (Object.hasOwn(val, key) && val[key] !== undefined) {
      if (!ProbabilitySchema.safeParse(val[key]).success) return false;
    }
  }
  return true;
}, "thresholds must be a plain object with finite accept/reject in [0, 1]");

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

export const QuestionsSchema = z.custom<Questions>().superRefine((val, ctx) => {
  if (!isPlainObject(val)) {
    ctx.addIssue({ code: "custom", message: "questions must be a plain object" });
    return;
  }
  const entries = Object.entries(val);
  if (entries.length < 1 || entries.length > 100) {
    ctx.addIssue({ code: "custom", message: "questions batch size must be between 1 and 100" });
    return;
  }
  for (const [key, question] of entries) {
    if (key.length < 1) {
      ctx.addIssue({ code: "custom", path: [key], message: "question key must be non-empty" });
      continue;
    }
    const parsed = QuestionSchema.safeParse(question);
    if (!parsed.success) {
      for (const issue of parsed.error.issues) {
        ctx.addIssue({ ...issue, path: [key, ...issue.path] });
      }
    }
  }
});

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
