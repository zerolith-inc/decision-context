import {
  AdapterConfigError,
  AdapterError,
  AdapterProtocolError,
  ValidationError,
} from "./errors.js";
import { isPlainObject } from "./schemas.js";
import type { DecisionRequest, Questions } from "./types.js";

const BODY_LIMIT_BYTES = 4 * 1024 * 1024;

function errorResponse(status: number, code: string, message: string): Response {
  return Response.json(
    { error: { code, message } },
    { status, headers: status === 405 ? { Allow: "POST" } : undefined },
  );
}

async function readBytesUpTo(
  body: ReadableStream<Uint8Array> | null,
  limit: number,
): Promise<Uint8Array> {
  const reader = body?.getReader();
  if (!reader) return new Uint8Array();

  const parts: Uint8Array[] = [];
  let size = 0;

  while (size < limit) {
    const { done, value } = await reader.read();
    if (done) break;
    const slice = value.subarray(0, limit - size);
    parts.push(slice);
    size += slice.length;
  }

  if (size === limit) {
    void reader.cancel().catch(() => {});
  }

  const merged = new Uint8Array(size);
  let offset = 0;
  for (const part of parts) {
    merged.set(part, offset);
    offset += part.length;
  }
  return merged;
}

function describeUpstreamError(error: unknown): string {
  if (error instanceof AdapterConfigError) {
    return "Upstream adapter is misconfigured";
  }
  if (error instanceof AdapterError) {
    return `Upstream adapter failed (HTTP ${error.status})`;
  }
  if (error instanceof AdapterProtocolError) {
    return "Upstream adapter returned an invalid response";
  }
  if (error instanceof Error && error.message.startsWith("required_provider_failed:")) {
    return error.message;
  }
  return "Upstream decision request failed";
}

export function toFetchHandler<I>(
  path = "/v1/decisions",
  decide: (req: DecisionRequest<Questions, I>) => Promise<unknown>,
) {
  return async (req: Request): Promise<Response> => {
    if (new URL(req.url).pathname !== path) {
      return errorResponse(404, "not_found", "Route not found");
    }
    if (req.method !== "POST") {
      return errorResponse(405, "method_not_allowed", "Method not allowed; use POST");
    }
    if (Number(req.headers.get("content-length")) > BODY_LIMIT_BYTES) {
      return errorResponse(413, "body_too_large", "Request body exceeds 4 MiB limit");
    }

    let body: unknown;
    try {
      const bytes = await readBytesUpTo(req.body, BODY_LIMIT_BYTES + 1);
      if (bytes.length > BODY_LIMIT_BYTES) {
        return errorResponse(413, "body_too_large", "Request body exceeds 4 MiB limit");
      }
      body = JSON.parse(new TextDecoder("utf-8", { fatal: true }).decode(bytes));
    } catch {
      return errorResponse(400, "invalid_json", "Request body must be valid UTF-8 JSON");
    }

    if (!isPlainObject(body)) {
      return errorResponse(422, "validation_error", "Request body must be a JSON object");
    }

    try {
      const result = await decide({ ...body, signal: req.signal } as DecisionRequest<Questions, I>);
      return Response.json(result);
    } catch (error) {
      if (error instanceof ValidationError) {
        return errorResponse(422, "validation_error", error.message || "Request validation failed");
      }
      if (error instanceof Error && error.name === "TimeoutError") {
        return errorResponse(504, "timeout", "Request timed out");
      }
      return errorResponse(502, "upstream_error", describeUpstreamError(error));
    }
  };
}
