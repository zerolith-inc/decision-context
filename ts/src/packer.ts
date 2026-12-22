import { ValidationError } from "./errors.js";
import { compareCodePoints } from "./hash.js";
import { ContextChunkSchema } from "./schemas.js";
import type { ContextChunk, StateStats } from "./types.js";

export type Source = {
  name: string;
  priority?: number;
  chunks: ContextChunk[];
};

const TRUNCATION_SUFFIX = "\n...[truncated]";
const TRUNCATION_SUFFIX_LEN = 15;

function sanitizeHeader(value: string): string {
  return value.replace(/\r\n?|\n/g, " ");
}

function normalizeBody(value: string): string {
  return value.replace(/\r\n?/g, "\n");
}

function formatHeader(providerName: string, chunk: ContextChunk): string {
  let header = `### [${sanitizeHeader(providerName)}] ${sanitizeHeader(chunk.id)}\n`;
  if (chunk.metadata) {
    const sortedKeys = Object.keys(chunk.metadata).sort(compareCodePoints);
    for (const key of sortedKeys) {
      header += `${sanitizeHeader(key)}: ${sanitizeHeader(chunk.metadata[key])}\n`;
    }
  }
  return header;
}

export function packState(sources: Source[], maxChars = 24000) {
  if (!Number.isSafeInteger(maxChars) || maxChars < 1) {
    throw new ValidationError("invalid_budget");
  }

  const stateStats: StateStats = {
    maxChars,
    charCount: 0,
    includedChunks: [],
    truncatedChunks: [],
    droppedChunks: [],
  };

  // Array.prototype.sort is stable, preserving provider and chunk order on priority ties.
  const ordered = sources
    .flatMap(({ name, priority, chunks }) =>
      chunks.map((chunk) => ({
        chunk,
        name,
        priority: chunk.priority ?? priority ?? 0,
      })),
    )
    .sort((a, b) => b.priority - a.priority);

  let state = "";
  const seen = new Set<string>();

  for (const { chunk, name } of ordered) {
    if (!ContextChunkSchema.safeParse(chunk).success) {
      throw new ValidationError("invalid_chunk");
    }
    if (seen.has(chunk.id)) continue;
    seen.add(chunk.id);

    const separator = state ? "\n\n" : "";
    const prefix = separator + formatHeader(name, chunk);
    const body = Array.from(normalizeBody(chunk.content));
    const available = maxChars - stateStats.charCount - Array.from(prefix).length;

    if (body.length <= available) {
      state += prefix + body.join("");
      stateStats.charCount = maxChars - available + body.length;
      stateStats.includedChunks.push(chunk.id);
    } else if (available > TRUNCATION_SUFFIX_LEN) {
      state +=
        prefix + body.slice(0, available - TRUNCATION_SUFFIX_LEN).join("") + TRUNCATION_SUFFIX;
      stateStats.charCount = maxChars;
      stateStats.truncatedChunks.push(chunk.id);
    } else {
      stateStats.droppedChunks.push(chunk.id);
    }
  }

  return { state, stateStats };
}
