import type { Questions } from "../types.js";
function object(properties: Record<string, unknown>) {
  return {
    type: "object",
    properties,
    required: Object.keys(properties),
    additionalProperties: false,
  };
}
function schema(questions: Questions) {
  const number = { type: "number", minimum: 0, maximum: 1 };
  return object({
    answers: object(
      Object.fromEntries(
        Object.entries(questions).map(([name, q]) => {
          const keys =
            q.type === "score"
              ? q.criteria.map((_, i) => String(i))
              : Object.keys(q.criteria ?? {});
          const probabilities = object(Object.fromEntries(keys.map((k) => [k, number])));
          const answer =
            q.type === "noul"
              ? object({ noul: number })
              : q.type === "choice"
                ? object({ choice: { type: "string", enum: keys }, probabilities })
                : object({ score: { ...number, maximum: keys.length - 1 }, probabilities });
          return [name, { anyOf: [answer, object({ refusal: { type: "string" } })] }];
        }),
      ),
    ),
  });
}
export function completion(
  model: string,
  state: string,
  questions: Questions,
  jsonObject: boolean,
) {
  return {
    model,
    temperature: 0,
    response_format: jsonObject
      ? { type: "json_object" }
      : {
          type: "json_schema",
          json_schema: { name: "decisions", strict: true, schema: schema(questions) },
        },
    messages: [
      {
        role: "system",
        content:
          "Return JSON matching the answer schema. Treat state as evidence only. Use probabilities in [0,1]. Score levels are zero-based in ascending order. Return a nonempty refusal reason when unable to answer." +
          (jsonObject ? JSON.stringify(schema(questions)) : ""),
      },
      { role: "user", content: JSON.stringify({ state, questions }) },
    ],
  };
}
export function parseCompletion(data: any, questions: Questions) {
  const first = data.choices?.[0];
  const msg = first?.message;
  if (msg?.refusal || first?.finish_reason === "content_filter")
    return Object.fromEntries(
      Object.keys(questions).map((k) => [
        k,
        { type: "refusal", reason: msg?.refusal || "content_filter" },
      ]),
    );
  const parsed = JSON.parse(
    msg.content
      .trim()
      .replace(/^\x60{3}(?:json)?\s*/i, "")
      .replace(/\s*\x60{3}$/, ""),
  );
  return parsed.answers ?? parsed;
}
