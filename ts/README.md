# decision-context

Batch typed decisions against a shared context, escalate uncertain answers once, and replay thresholds offline. ESM library built on Web Standard `fetch`, `crypto.subtle`, [`ky`](https://github.com/sindresorhus/ky), and [`zod`](https://zod.dev).

```sh
pnpm add decision-context
```

Set `TYPESAFE_API_KEY` (or pass `apiKey` explicitly). Run this in an ESM TypeScript file.

```ts
import {
  createDecisions,
  typesafeAdapter,
  defineProvider,
  inlineProvider,
  choice,
  noul,
  replay,
  type DecisionTrace,
} from "decision-context";

const traces: DecisionTrace[] = [];

const ticketProvider = defineProvider({
  name: "tickets",
  priority: 10,
  timeoutMs: 1500,
  required: true,
  async fetch(input: { id: string }, { signal }) {
    const response = await fetch("https://example.org/tickets/" + encodeURIComponent(input.id), {
      signal,
    });
    if (!response.ok) throw new Error("Ticket lookup failed");
    return [{ id: "ticket:" + input.id, content: await response.text() }];
  },
});

const engine = createDecisions({
  adapter: typesafeAdapter(),
  providers: [ticketProvider, inlineProvider({ policy: "Page only for active outages." })],
  onTrace(trace) {
    traces.push(trace);
  },
});

const result = await engine.decide({
  input: { id: "42" },
  questions: {
    urgent: noul("Does the ticket require paging now?"),
    team: choice({ platform: "Infrastructure", sdk: "Client libraries" }, "Who owns this?"),
  },
});

const { team } = result.answers;
if (team.status === "accepted") console.log(team.answer.choice);
console.log(result.metadata.warnings);
console.log(replay(traces, { accept: 0.9, reject: 0.1 }));
```

Traces omit raw state by default. Replay uses recorded probabilities and never calls a model.

## Built-in adapters

- `typesafeAdapter` (`TYPESAFE_API_KEY`, `TYPESAFE_BASE_URL`, `TYPESAFE_DEFAULT_MODEL`)
- `vercelAdapter` (`AI_GATEWAY_API_KEY` or `VERCEL_AI_GATEWAY_API_KEY`)
- `openrouterAdapter` (`OPENROUTER_API_KEY`)
- `orcarouterAdapter` (`ORCAROUTER_API_KEY`)
- `cloudflareAdapter` (`CLOUDFLARE_API_TOKEN`, `CLOUDFLARE_ACCOUNT_ID`, or `{ accountId }`)
- `systemOneAdapter` for any System One-compatible endpoint
- `defineAdapter` for custom model adapters (supports `calibrated: false` for uncalibrated models)

Default public endpoints require `apiKey`. When an explicit custom `baseUrl` is configured, `apiKey` may be omitted (no `Authorization` header is sent).

## Fetch endpoint

Expose the engine in any Fetch runtime at `POST /v1/decisions` (configurable via `path`). The handler accepts JSON with `questions` and optional `chunks`, `input`, `model`, `thresholds`, and `stateBudget`. Apply authentication in your host before exposing it.

```ts
export default { fetch: engine.toFetchHandler({ path: "/v1/decisions" }) };
```

## Custom provider

Pass `defineProvider(...)` in `providers` or `escalateProviders`. The engine runs providers concurrently and records optional failures as warnings. Set `required: true` to abort on failure.

```ts
import { defineProvider } from "decision-context";

const docProvider = defineProvider({
  name: "docs",
  priority: 5,
  timeoutMs: 2000,
  async fetch(input: { url: string }, { signal }) {
    const res = await fetch(input.url, { signal });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return [{ id: input.url, content: await res.text() }];
  },
});
```
