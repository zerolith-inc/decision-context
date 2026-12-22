import type { Provider, ProviderConfig, ContextChunk } from "../types.js";
import { compare, env, readBytes, sortedJSON } from "../util.js";
type Options = Partial<ProviderConfig>;
export function defineProvider<I = unknown>(provider: Provider<I>): Provider<I> {
  return provider;
}
export function inlineProvider(data: ContextChunk[] | Record<string, unknown>, opts: Options = {}) {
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
const entities: Record<string, string> = {
  amp: "&",
  lt: "<",
  gt: ">",
  quot: '"',
  apos: "'",
  nbsp: " ",
  copy: "©",
  reg: "®",
  euro: "€",
  pound: "£",
  yen: "¥",
  cent: "¢",
  trade: "™",
  bull: "•",
  middot: "·",
  laquo: "«",
  raquo: "»",
  times: "×",
  divide: "÷",
  plusmn: "±",
  deg: "°",
  sect: "§",
  para: "¶",
  ensp: " ",
  emsp: " ",
  thinsp: " ",
  eacute: "é",
  AMP: "&",
  LT: "<",
  GT: ">",
  QUOT: '"',
  COPY: "©",
  REG: "®",
  ndash: "–",
  mdash: "—",
  hellip: "…",
  lsquo: "‘",
  rsquo: "’",
  ldquo: "“",
  rdquo: "”",
};
const blocks = new Set(
  "br p div article aside nav main li ul ol section header footer pre blockquote table tr td th h1 h2 h3 h4 h5 h6 hr".split(
    " ",
  ),
);
function extract(html: string) {
  const parts: string[] = [];
  let i = 0;
  while (i < html.length) {
    const start = html.indexOf("<", i);
    if (start < 0) {
      parts.push(html.slice(i));
      break;
    }
    parts.push(html.slice(i, start));
    i = start + 1;
    if (i === html.length || !/[a-zA-Z/!?]/.test(html[i])) {
      parts.push("<");
      continue;
    }
    if (html.startsWith("!--", i)) {
      const end = html.indexOf("-->", i + 3);
      if (end < 0) break;
      i = end + 3;
      continue;
    }
    const closing = html[i] === "/";
    if (closing) i++;
    const nameStart = i;
    while (i < html.length && !/[\s/>]/.test(html[i])) i++;
    const name = html.slice(nameStart, i).toLowerCase();
    let quote = "";
    while (i < html.length) {
      const ch = html[i++];
      if (quote) {
        if (ch === quote) quote = "";
      } else if (ch === '"' || ch === "'") quote = ch;
      else if (ch === ">") break;
    }
    if (!closing && (name === "script" || name === "style" || name === "noscript")) {
      // Raw text may contain arbitrary '<' or quotes. Only its end tag changes state.
      const end = /<\/(script|style|noscript)\s*>/gi;
      end.lastIndex = i;
      let match;
      do {
        match = end.exec(html);
      } while (match && match[1].toLowerCase() !== name);
      if (!match) break;
      i = end.lastIndex;
    } else if (blocks.has(name)) parts.push("\n");
  }
  return parts
    .join("")
    .replace(/&(#x[\da-f]+|#\d+|\w+);/gi, (s, k: string) => {
      if (!k.startsWith("#")) return Object.hasOwn(entities, k) ? entities[k] : s;
      const n = Number(k.slice(1).replace(/^x/i, "0x"));
      return n <= 0x10ffff ? String.fromCodePoint(n) : s;
    })
    .split("\n")
    .map((line) => line.trim().replace(/\s+/g, " "))
    .filter(Boolean)
    .join("\n");
}
type HttpOptions = Options & {
  headers?: HeadersInit;
  method?: string;
  body?: BodyInit;
  id?: string;
  extractText?: boolean;
  maxBytes?: number;
};
export function httpProvider(url: string, opts: HttpOptions = {}) {
  const {
    headers,
    method,
    body,
    id = url,
    extractText = true,
    maxBytes = 2097152,
    ...config
  } = opts;
  return defineProvider({
    name: "http",
    timeoutMs: 5000,
    ...config,
    async fetch(_input, { signal }) {
      const res = await fetch(url, { headers, method, body, signal });
      if (!res.ok) throw Error("HTTP " + res.status);
      const content_type = res.headers.get("content-type") ?? "";
      const text = new TextDecoder().decode(await readBytes(res.body, maxBytes), { stream: true });
      return [
        {
          id,
          content:
            extractText && /^(text\/html|application\/xhtml\+xml)/i.test(content_type)
              ? extract(text)
              : text,
          metadata: { url, status: String(res.status), content_type },
        },
      ];
    },
  });
}
type Target = {
  owner: string;
  repo: string;
  type: "issue" | "pull" | "repo" | "readme";
  number?: number;
};
function parse(value: string): Target {
  const url = new URL(value);
  const [, owner, repo, kind, n] = url.pathname.split("/");
  if (url.hostname !== "github.com" || !owner || !repo) throw Error("invalid GitHub URL");
  if (kind === "issues" || kind === "pull")
    return { owner, repo, type: kind === "pull" ? "pull" : "issue", number: Number(n) };
  if (!kind || kind === "readme" || (kind === "blob" && /\/readme(?:\.\w+)?$/i.test(url.pathname)))
    return { owner, repo, type: kind || url.hash === "#readme" ? "readme" : "repo" };
  throw Error("invalid GitHub target");
}
export function githubProvider(
  target: string | Target,
  opts: Options & { apiBaseUrl?: string; token?: string } = {},
) {
  const { apiBaseUrl = "https://api.github.com", token = env("GITHUB_TOKEN"), ...config } = opts;
  return defineProvider({
    name: "github",
    timeoutMs: 8000,
    ...config,
    async fetch(_input, { signal }) {
      const { owner, repo, type, number: n } = typeof target === "string" ? parse(target) : target;
      const numbered = type === "issue" || type === "pull";
      if (numbered && (!Number.isSafeInteger(n) || n! < 1)) throw Error("invalid GitHub number");
      const path = numbered
        ? (type === "issue" ? "/issues/" : "/pulls/") + n
        : type === "readme"
          ? "/readme"
          : "";
      const id =
        "github:" +
        owner +
        "/" +
        repo +
        "#" +
        (numbered ? (type === "issue" ? "issue-" : "pr-") + n : type);
      const res = await fetch(
        apiBaseUrl.replace(/\/+$/, "") +
          "/repos/" +
          encodeURIComponent(owner) +
          "/" +
          encodeURIComponent(repo) +
          path,
        {
          signal,
          headers: {
            Accept: "application/vnd.github+json",
            "X-GitHub-Api-Version": "2022-11-28",
            "User-Agent": "decision-context/0.1",
            ...(token ? { Authorization: "Bearer " + token } : {}),
          },
        },
      );
      if (!res.ok) throw Error("GitHub HTTP " + res.status);
      const data = await res.json();
      const content =
        type === "readme"
          ? new TextDecoder().decode(Uint8Array.from(atob(data.content), (s) => s.charCodeAt(0)))
          : numbered
            ? [data.title, data.body].filter(Boolean).join("\n\n")
            : sortedJSON(data, true);
      return [{ id, content }];
    },
  });
}
export function filesProvider({
  paths,
  baseDir,
  maxBytesPerFile = 524288,
  ...opts
}: Options & { paths: string[]; baseDir?: string; maxBytesPerFile?: number }) {
  return defineProvider({
    name: "files",
    timeoutMs: 5000,
    ...opts,
    async fetch(_input, { signal }) {
      const fs = await import("node:fs/promises");
      const path = await import("node:path");
      const cwd = await fs.realpath(baseDir ?? ".");
      function guard(file: string) {
        const rel = path.relative(cwd, file);
        if (
          baseDir !== undefined &&
          (rel === ".." || rel.startsWith(".." + path.sep) || path.isAbsolute(rel))
        )
          throw Error("path outside baseDir");
        return rel.split(path.sep).join("/");
      }
      const files = new Set<string>();
      for (const pattern of paths) {
        guard(path.resolve(cwd, pattern));
        if (baseDir !== undefined && pattern.split(/[\\/]/).includes(".."))
          throw Error("path traversal");
        if (/[*?{[]/.test(pattern)) {
          for await (const file of fs.glob(pattern, { cwd })) {
            signal.throwIfAborted();
            files.add(guard(path.resolve(cwd, file)));
          }
        } else files.add(guard(path.resolve(cwd, pattern)));
      }
      const chunks: ContextChunk[] = [];
      for (const name of [...files].sort(compare)) {
        signal.throwIfAborted();
        const real = await fs.realpath(path.resolve(cwd, name));
        guard(real);
        if (!(await fs.stat(real)).isFile()) continue;
        const file = await fs.open(real, "r");
        try {
          const data = new Uint8Array(maxBytesPerFile);
          const { bytesRead } = await file.read(data);
          const bytes = data.subarray(0, bytesRead);
          if (!bytes.includes(0))
            chunks.push({
              id: "file:" + name,
              metadata: { path: name },
              content: new TextDecoder().decode(bytes, { stream: true }),
            });
        } finally {
          await file.close();
        }
      }
      return chunks;
    },
  });
}
