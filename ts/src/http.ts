import { ValidationError, type DecisionRequest, type Questions } from "./types.js";
import { readBytes, record } from "./util.js";
const limit = 4 * 1024 * 1024;
function error(status: number, code: string, message = code) {
  return Response.json(
    { error: { code, message } },
    { status, headers: status === 405 ? { Allow: "POST" } : undefined },
  );
}
export function fetchHandler<I>(
  path: string,
  decide: (req: DecisionRequest<Questions, I>) => Promise<unknown>,
) {
  return async (req: Request): Promise<Response> => {
    if (new URL(req.url).pathname !== path) return error(404, "not_found");
    if (req.method !== "POST") return error(405, "method_not_allowed");
    if (Number(req.headers.get("content-length")) > limit) return error(413, "body_too_large");
    let body;
    try {
      const bytes = await readBytes(req.body, limit + 1);
      if (bytes.length > limit) return error(413, "body_too_large");
      body = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
    } catch {
      return error(400, "invalid_json");
    }
    if (!record(body)) return error(422, "invalid_request");
    try {
      return Response.json(
        await decide({ ...body, signal: req.signal } as DecisionRequest<Questions, I>),
      );
    } catch (e) {
      if (e instanceof ValidationError) return error(422, "validation_error", e.message);
      if (e instanceof Error && e.name === "TimeoutError") return error(504, "timeout");
      return error(502, "upstream_error");
    }
  };
}
