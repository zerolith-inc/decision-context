import { AdapterConfigError, AdapterProtocolError } from "../errors.js";
import { isPlainObject } from "../schemas.js";
import type { Adapter, AdapterResult } from "../types.js";
import { wrapCheckedAdapter } from "./define.js";
import { normalizeSystemOneAnswer, normalizeUsage } from "./normalize.js";
import { postJson, type TransportOptions } from "./transport.js";

export interface AdapterOptions extends TransportOptions {
  apiKey?: string;
  baseUrl?: string;
  model?: string;
}

export interface SystemOneAdapterConfig {
  baseUrl: string;
  defaultModel: string;
  envApiKey?: string;
  envBaseUrl?: string;
  envDefaultModel?: string;
}

export function readEnv(key: string): string | undefined {
  return (globalThis as { process?: { env?: Record<string, string | undefined> } }).process?.env?.[
    key
  ];
}

function normalizeBaseUrl(baseUrl: string, suffix?: string): string {
  let trimmed = baseUrl.replace(/\/+$/, "");
  if (suffix && trimmed.endsWith(suffix)) {
    trimmed = trimmed.slice(0, -suffix.length).replace(/\/+$/, "");
  }
  return trimmed;
}

export function normalizeEndpointUrl(baseUrl: string, suffix: string): string {
  const trimmed = baseUrl.replace(/\/+$/, "");
  return trimmed.endsWith(suffix) ? trimmed : trimmed + suffix;
}

export function resolveAuth(
  opts: AdapterOptions,
  envKey: string | undefined,
  configuredBaseUrl: string,
  defaultBaseUrl: string,
  suffix = "/v1/systemone",
): string | undefined {
  const apiKey = opts.apiKey ?? envKey;
  if (apiKey) return apiKey;

  const isCustomBase =
    normalizeBaseUrl(configuredBaseUrl, suffix) !== normalizeBaseUrl(defaultBaseUrl, suffix);
  if (isCustomBase) return undefined;

  throw new AdapterConfigError("missing_api_key");
}

export function parseSystemOneResult(
  data: unknown,
  questions: Parameters<Adapter["decide"]>[0]["questions"],
  fallbackModel: string,
): AdapterResult {
  if (!isPlainObject(data)) {
    throw new AdapterProtocolError("response payload must be an object");
  }
  const rawAnswers = data.answers;
  if (!isPlainObject(rawAnswers)) {
    throw new AdapterProtocolError("missing answers object");
  }
  const answers = Object.fromEntries(
    Object.entries(questions).map(([name, question]) => [
      name,
      normalizeSystemOneAnswer(question, rawAnswers[name]),
    ]),
  );
  const usage = normalizeUsage(data.usage);
  return {
    model: typeof data.model === "string" ? data.model : fallbackModel,
    calibrated: true,
    answers,
    ...(usage ? { usage } : {}),
  };
}

function buildSystemOneAdapter(
  config: SystemOneAdapterConfig,
  opts: AdapterOptions,
  requireApiKeyOnDefault: boolean,
): Adapter {
  return wrapCheckedAdapter({
    async decide(input, { signal } = {}) {
      const envBaseUrl = config.envBaseUrl ? readEnv(config.envBaseUrl) : undefined;
      const envModel = config.envDefaultModel ? readEnv(config.envDefaultModel) : undefined;
      const envApiKey = config.envApiKey ? readEnv(config.envApiKey) : undefined;

      const model = input.model ?? opts.model ?? envModel ?? config.defaultModel;
      const baseUrl = opts.baseUrl ?? envBaseUrl ?? config.baseUrl;
      const apiKey = requireApiKeyOnDefault
        ? resolveAuth(opts, envApiKey, baseUrl, config.baseUrl, "/v1/systemone")
        : (opts.apiKey ?? envApiKey) || undefined;
      const url = normalizeEndpointUrl(baseUrl, "/v1/systemone");

      const { data } = await postJson(
        url,
        apiKey,
        { model, state: input.state, questions: input.questions },
        opts,
        signal,
      );
      return parseSystemOneResult(data, input.questions, model);
    },
  });
}

export function systemOneAdapter(
  config: SystemOneAdapterConfig,
  opts: AdapterOptions = {},
): Adapter {
  return buildSystemOneAdapter(config, opts, false);
}

export function typesafeAdapter(opts: AdapterOptions = {}): Adapter {
  return buildSystemOneAdapter(
    {
      baseUrl: "https://api.typesafe.ai",
      defaultModel: "jev-latest",
      envApiKey: "TYPESAFE_API_KEY",
      envBaseUrl: "TYPESAFE_BASE_URL",
      envDefaultModel: "TYPESAFE_DEFAULT_MODEL",
    },
    opts,
    true,
  );
}

export function vercelAdapter(opts: AdapterOptions = {}): Adapter {
  const apiKey =
    opts.apiKey ?? readEnv("AI_GATEWAY_API_KEY") ?? readEnv("VERCEL_AI_GATEWAY_API_KEY");
  return buildSystemOneAdapter(
    {
      baseUrl: "https://ai-gateway.vercel.sh/typesafe",
      defaultModel: "jev-latest",
    },
    { ...opts, apiKey },
    true,
  );
}

export function openrouterAdapter(opts: AdapterOptions = {}): Adapter {
  return buildSystemOneAdapter(
    {
      baseUrl: "https://openrouter.ai/api",
      defaultModel: "typesafe/jev-latest",
      envApiKey: "OPENROUTER_API_KEY",
    },
    opts,
    true,
  );
}

export function orcarouterAdapter(opts: AdapterOptions = {}): Adapter {
  return buildSystemOneAdapter(
    {
      baseUrl: "https://api.orcarouter.ai",
      defaultModel: "typesafe/jev-latest",
      envApiKey: "ORCAROUTER_API_KEY",
    },
    opts,
    true,
  );
}
