import { ValidationError, type ContextChunk, type StateStats } from "./types.js";
import { compare, record } from "./util.js";
export type Source = { name: string; priority?: number; chunks: ContextChunk[] };
const header = (s: string) => s.replace(/\r\n?|\n/g, " ");
const suffix = "\n...[truncated]";
export const int32 = (n: number) => Number.isInteger(n) && n >= -2147483648 && n <= 2147483647;
function plainObject(v: unknown): v is Record<string, unknown> {
  if (!record(v)) return false;
  const proto = Object.getPrototypeOf(v);
  return proto === null || Object.getPrototypeOf(proto) === null;
}
export function validChunk(c: ContextChunk) {
  return (
    typeof c?.id === "string" &&
    !!c.id.trim() &&
    typeof c.content === "string" &&
    (c.priority == null || int32(c.priority)) &&
    (c.metadata === undefined ||
      (plainObject(c.metadata) && Object.values(c.metadata).every((v) => typeof v === "string")))
  );
}
export function packState(sources: Source[], maxChars = 24000) {
  if (!Number.isSafeInteger(maxChars) || maxChars < 1) throw new ValidationError("invalid_budget");
  const stats: StateStats = {
    maxChars,
    charCount: 0,
    includedChunks: [],
    truncatedChunks: [],
    droppedChunks: [],
  };
  let state = "";
  const seen = new Set<string>();
  // Stable sort retains registration and chunk order at equal priority.
  const ordered = sources
    .flatMap(({ name, priority, chunks }) =>
      chunks.map((chunk) => ({ chunk, name, priority: chunk.priority ?? priority ?? 0 })),
    )
    .sort((a, b) => b.priority - a.priority);
  for (const { chunk, name } of ordered) {
    if (!validChunk(chunk)) throw Error("invalid_chunk");
    const { id, metadata = {} } = chunk;
    if (seen.has(id)) continue;
    seen.add(id);
    let prefix = (state ? "\n\n" : "") + "### [" + header(name) + "] " + header(id) + "\n";
    for (const k of Object.keys(metadata).sort(compare))
      prefix += header(k) + ": " + header(metadata[k]) + "\n";
    const body = Array.from(chunk.content.replace(/\r\n?/g, "\n"));
    const available = maxChars - stats.charCount - Array.from(prefix).length;
    if (body.length <= available) {
      state += prefix + body.join("");
      stats.charCount = maxChars - available + body.length;
      stats.includedChunks.push(id);
    } else if (available > 15) {
      state += prefix + body.slice(0, available - 15).join("") + suffix;
      stats.charCount = maxChars;
      stats.truncatedChunks.push(id);
    } else stats.droppedChunks.push(id);
  }
  return { state, stateStats: stats };
}
