import { AdapterConfigError, AdapterError, AdapterProtocolError } from "../errors.js";
import { isPlainObject } from "../schemas.js";
import type { Adapter } from "../types.js";
import { wrapCheckedAdapter } from "./define.js";
import {
  normalizeEndpointUrl,
  parseSystemOneResult,
  readEnv,
  resolveAuth,
  type AdapterOptions,
} from "./system-one.js";
import { ERROR_BODY_MAX_BYTES, truncateUtf8Bytes } from "./error-body.js";
import { postJson } from "./transport.js";

const DEFAULT_BASE_URL = "https://api.cloudflare.com/client/v4";
const DEFAULT_MODEL = "@cf/typesafe/jev";

export interface CloudflareAdapterOptions extends AdapterOptions {
  accountId?: string;
}

function formatCloudflareErrors(errors: unknown): string {
  if (!Array.isArray(errors) || errors.length === 0) {
    return "Cloudflare API request failed";
  }
  const messages = errors
    .map((entry) => {
      if (typeof entry === "string") return entry.trim();
      if (isPlainObject(entry) && typeof entry.message === "string") return entry.message.trim();
      return "";
    })
    .filter(Boolean);
  return messages.length > 0 ? messages.join("; ") : "Cloudflare API request failed";
}

export function cloudflareAdapter(opts: CloudflareAdapterOptions = {}): Adapter {
  return wrapCheckedAdapter({
    async decide(input, { signal } = {}) {
      const accountId = (opts.accountId ?? readEnv("CLOUDFLARE_ACCOUNT_ID"))?.trim();
      if (!accountId) {
        throw new AdapterConfigError("missing_account_id");
      }

      const model = input.model ?? opts.model ?? DEFAULT_MODEL;
      const baseUrl = opts.baseUrl ?? DEFAULT_BASE_URL;
      const apiKey = resolveAuth(
        opts,
        readEnv("CLOUDFLARE_API_TOKEN"),
        baseUrl,
        DEFAULT_BASE_URL,
        "",
      );
      // Encode accountId while preserving "/" separators in the Cloudflare model identifier.
      const suffix = `/accounts/${encodeURIComponent(accountId)}/ai/run/${model}`;
      const url = normalizeEndpointUrl(baseUrl, suffix);

      const { status, data, rawText } = await postJson(
        url,
        apiKey,
        { state: input.state, questions: input.questions },
        opts,
        signal,
      );

      if (!isPlainObject(data)) {
        throw new AdapterProtocolError("Cloudflare response must be an object");
      }

      if (data.success === false) {
        throw new AdapterError(formatCloudflareErrors(data.errors), {
          status,
          body: truncateUtf8Bytes(rawText, ERROR_BODY_MAX_BYTES),
        });
      }

      const payload = isPlainObject(data.result) ? data.result : data;
      return parseSystemOneResult(payload, input.questions, model);
    },
  });
}
