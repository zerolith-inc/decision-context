import { test, expect } from "vitest";
import { AdapterError, createDecisions, noul, type Provider } from "../src/index.js";

const send = (body: unknown, providers: Provider[] = [], path = "/v1/decisions", method = "POST") =>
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

async function expectErrorResponse(res: Response, status: number, code: string) {
  expect(res.status).toBe(status);
  const payload = await res.json();
  expect(payload.error.code).toBe(code);
  expect(typeof payload.error.message).toBe("string");
  expect(payload.error.message.trim().length).toBeGreaterThan(0);
  return payload.error.message as string;
}

test("POST /v1/decisions contract and error codes", async () => {
  const ok = await send(valid);
  expect(ok.status).toBe(200);
  expect((await ok.json()).answers.q.status).toBe("accepted");

  await expectErrorResponse(await send(valid, [], "/"), 404, "not_found");

  const get = await send(valid, [], undefined, "GET");
  await expectErrorResponse(get, 405, "method_not_allowed");
  expect(get.headers.get("allow")).toBe("POST");

  await expectErrorResponse(await send("{"), 400, "invalid_json");
  await expectErrorResponse(await send("x".repeat(4194305)), 413, "body_too_large");
  await expectErrorResponse(await send("[]"), 422, "validation_error");

  for (const questions of [
    {},
    null,
    { q: { type: "score", criteria: ["", "a"] } },
    { q: { type: "choice", criteria: { a: "b" } } },
    { q: { type: "noul" } },
  ]) {
    await expectErrorResponse(await send({ questions }), 422, "validation_error");
  }

  await expectErrorResponse(
    await send(valid, [
      {
        name: "bad",
        required: true,
        fetch() {
          throw new Error("internal");
        },
      },
    ]),
    502,
    "upstream_error",
  );

  await expectErrorResponse(
    await send(valid, [
      { name: "late", required: true, timeoutMs: 5, fetch: () => new Promise(() => {}) },
    ]),
    504,
    "timeout",
  );
});

test("upstream adapter errors do not leak secret bodies in HTTP error responses", async () => {
  const handler = createDecisions({
    adapter: {
      async decide() {
        throw new AdapterError("HTTP 500: bearer sk-secret-token-value", {
          status: 500,
          body: '{"error":{"message":"bearer sk-secret-token-value"}}',
        });
      },
    },
  }).toFetchHandler();

  const res = await handler(
    new Request("https://test/v1/decisions", {
      method: "POST",
      body: JSON.stringify(valid),
    }),
  );
  const message = await expectErrorResponse(res, 502, "upstream_error");
  expect(message).toContain("500");
  expect(message).not.toContain("sk-secret-token-value");
});

test("invalid chunk metadata is a validation error", async () => {
  for (const metadata of [null, [], { a: 1 }]) {
    const res = await send({ ...valid, chunks: [{ ...valid.chunks[0], metadata }] });
    await expectErrorResponse(res, 422, "validation_error");
  }
});
