import { ValidationError } from "./errors.js";

export interface Thresholds {
  accept: number;
  reject: number;
}

export interface QuestionOptions {
  thresholds?: Partial<Thresholds>;
}

interface QuestionBase extends QuestionOptions {
  instructions?: string | null;
}

export type Criteria = Record<string, string | null>;

export type NoulOptions = QuestionOptions & {
  criteria?: Partial<Record<"true" | "false", string | null>> | null;
};

export type Question = QuestionBase &
  (
    | ({ type: "noul" } & NoulOptions)
    | { type: "choice"; criteria: Criteria }
    | { type: "score"; criteria: readonly string[] }
  );

export type Questions = Record<string, Question>;

export function noul(instructions: string, opts: NoulOptions = {}) {
  if (!instructions.trim()) {
    throw new ValidationError("invalid_question");
  }
  return { ...opts, type: "noul" as const, instructions };
}

export function choice<const C extends Criteria>(
  criteria: C,
  instructions?: string,
  opts: QuestionOptions = {},
) {
  return { ...opts, type: "choice" as const, criteria, instructions };
}

export function score<const C extends readonly string[]>(
  criteria: C,
  instructions?: string,
  opts: QuestionOptions = {},
) {
  return { ...opts, type: "score" as const, criteria, instructions };
}

type Index<C extends readonly string[]> = number extends C["length"]
  ? string
  : Extract<keyof C, `${number}`>;

type Distribution<K extends string> = {
  confidence: number;
  probabilities: Record<K, number>;
};

export type RefusalAnswer = {
  type: "refusal";
  reason?: string;
};

type Answer<Q extends Question> = Q extends { type: "choice" }
  ? Distribution<keyof Q["criteria"] & string> & {
      type: "choice";
      choice: keyof Q["criteria"] & string;
    }
  : Q extends { type: "score" }
    ? Distribution<Index<Q["criteria"]>> & {
        type: "score";
        score: number;
      }
    : { type: "noul"; noul: number };

export type RawAnswer = Answer<Question> | RefusalAnswer;

export type DecisionStatus = "accepted" | "rejected" | "uncertain" | "refusal";

export type RoutedAnswer<Q extends Question = Question> = { thresholds: Thresholds } & (
  | { status: "refusal"; answer: RefusalAnswer }
  | { status: Exclude<DecisionStatus, "refusal">; answer: Answer<Q> }
);

export interface ContextChunk {
  id: string;
  content: string;
  metadata?: Record<string, string>;
  priority?: number | null;
}

export interface ProviderConfig {
  name: string;
  priority?: number;
  timeoutMs?: number;
  required?: boolean;
}

export interface Provider<I = unknown> extends ProviderConfig {
  fetch(input: I, context: { signal: AbortSignal }): Promise<ContextChunk[]> | ContextChunk[];
}

export interface ProviderStat {
  name: string;
  stage: 1 | 2;
  status: "ok" | "timeout" | "error";
  chunkCount: number;
  latencyMs: number;
  error?: string;
}

export interface ProviderWarning {
  provider: string;
  stage: 1 | 2;
  code: "error" | "timeout";
  message: string;
}

export interface StateStats {
  charCount: number;
  maxChars: number;
  includedChunks: string[];
  truncatedChunks: string[];
  droppedChunks: string[];
}

export interface AdapterInput {
  questions: Questions;
  state: string;
  model?: string;
}

export interface AdapterUsage {
  inputTokens?: number;
  outputTokens?: number;
}

export interface AdapterResult {
  model: string;
  calibrated: boolean;
  answers: Record<string, RawAnswer>;
  usage?: AdapterUsage;
}

export interface Adapter {
  decide(input: AdapterInput, context?: { signal?: AbortSignal }): Promise<AdapterResult>;
}

interface RunStats {
  inputHash: string;
  escalated: boolean;
  latencyMs: number;
  stage1LatencyMs: number;
  stage2LatencyMs: number | null;
  stateStats: StateStats;
  providerStats: ProviderStat[];
}

export interface DecisionTrace extends RunStats {
  traceVersion: "0.1";
  timestamp: string;
  model: string;
  calibrated: boolean;
  answers: Record<string, RawAnswer>;
  state?: string;
}

export interface DecisionRequest<
  Q extends Questions = Questions,
  I = unknown,
> extends QuestionOptions {
  questions: Q;
  chunks?: ContextChunk[];
  input?: I;
  model?: string;
  stateBudget?: { maxChars?: number };
  signal?: AbortSignal;
}

export interface DecisionResult<Q extends Questions> {
  answers: { [K in keyof Q]: RoutedAnswer<Q[K]> };
  model: string;
  calibrated: boolean;
  metadata: RunStats & { warnings: ProviderWarning[] };
}
