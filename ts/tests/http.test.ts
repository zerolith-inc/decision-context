import { test, expect } from "vitest";
import { createDecisions, noul, type Provider } from "../src/index.js";
const request = (
  body: unknown,
  providers: Provider[] = [],
  path = "/v1/decisions",
  method = "POST",
) =>
  createDecisions({
    providers,
    adapter: {
      async decide({ state }) {
        return {
          model: "x",
          calibrated: true,
          answers: { q: { type: "noul", noul: state.includes("[request]") ? 1 : 0 } },
        };
      },
    },
  }).toFetchHandler()(
    new Request("https://test" + path, {
      method,
      body: method === "GET" ? undefined : typeof body === "string" ? body : JSON.stringify(body),
    }),
  );
const valid = { questions: { q: noul("yes?") }, chunks: [{ id: "q", content: "yes" }] };
test("endpoint", async () => {
  expect((await (await request(valid)).json()).answers.q.status).toBe("accepted");
  expect((await request(valid, [], "/")).status).toBe(404);
  const get = await request(valid, [], undefined, "GET");
  expect(get.status).toBe(405);
  expect(get.headers.get("allow")).toBe("POST");
  expect((await request("{")).status).toBe(400);
  expect((await request("x".repeat(4194305))).status).toBe(413);
  for (const questions of [
    {},
    null,
    { q: { type: "score", criteria: ["", "a"] } },
    { q: { type: "choice", criteria: { a: "b" } } },
    { q: { type: "noul" } },
  ])
    expect((await request({ questions })).status).toBe(422);
  expect(
    (
      await request(valid, [
        {
          name: "bad",
          required: true,
          fetch() {
            throw Error();
          },
        },
      ])
    ).status,
  ).toBe(502);
  expect(
    (
      await request(valid, [
        { name: "late", required: true, timeoutMs: 5, fetch: () => new Promise(() => {}) },
      ])
    ).status,
  ).toBe(504);
});
test("invalid chunk metadata is a validation error", async () => {
  for (const metadata of [null, [], { a: 1 }]) {
    const res = await request({ ...valid, chunks: [{ ...valid.chunks[0], metadata }] });
    expect(res.status).toBe(422);
    expect(await res.json()).toMatchObject({ error: { code: "validation_error" } });
  }
});
