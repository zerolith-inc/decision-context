import { sortedJSON } from "../hash.js";
import type { ContextChunk, Provider, ProviderConfig } from "../types.js";
import { defineProvider } from "./define.js";

export function inlineProvider(
  data: ContextChunk[] | Record<string, unknown>,
  opts: Partial<ProviderConfig> = {},
): Provider {
  return defineProvider({
    name: "inline",
    timeoutMs: 1000,
    ...opts,
    fetch: () =>
      Array.isArray(data)
        ? data
        : Object.entries(data).map(([id, value]) => ({
            id,
            content: typeof value === "string" ? value : sortedJSON(value, true),
          })),
  });
}
