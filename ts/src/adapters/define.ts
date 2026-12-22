import { validateQuestions } from "../router.js";
import { isPlainObject } from "../schemas.js";
import type { Adapter } from "../types.js";
import {
  checkAnswers,
  indexScoreProbabilities,
  sanitizeQuestions,
  sanitizeText,
} from "./normalize.js";
import { retryAdapter, type RetryOptions } from "./retry.js";

export function wrapCheckedAdapter(adapter: Adapter): Adapter {
  return {
    async decide(input, context) {
      validateQuestions(input.questions);
      const state = sanitizeText(input.state);
      const questions = sanitizeQuestions(input.questions);

      const result = await adapter.decide(
        { ...input, state, questions: structuredClone(questions) },
        context,
      );

      const answers = { ...result?.answers };
      for (const [key, question] of Object.entries(questions)) {
        const answer = answers[key];
        if (
          question.type === "score" &&
          answer?.type === "score" &&
          isPlainObject(answer.probabilities)
        ) {
          answers[key] = {
            ...answer,
            probabilities: indexScoreProbabilities(question.criteria, answer.probabilities),
          };
        }
      }

      checkAnswers(questions, answers);
      return { ...result, answers };
    },
  };
}

export function defineAdapter(
  adapter: Adapter,
  options: Omit<RetryOptions, "timeoutMs"> = {},
): Adapter {
  return wrapCheckedAdapter({
    decide(input, context) {
      return retryAdapter(
        () => adapter.decide({ ...input, questions: structuredClone(input.questions) }, context),
        options,
        context?.signal,
      );
    },
  });
}
