# decision-context

Batch typed decisions against a shared context, escalate uncertain answers once, and replay thresholds offline. ESM with no runtime dependencies. Use Node.js 24+ for the filesystem provider.

```sh
pnpm add decision-context
```

Set `TYPESAFE_API_KEY` and optionally `GITHUB_TOKEN`. Run this in an ESM TypeScript file.

```ts
import {
  createDecisions,
  typesafeAdapter,
  githubProvider,
  inlineProvider,
  choice,
  noul,
  replay,
  type DecisionTrace,
} from "decision-context";

const traces: DecisionTrace[] = [];
const engine = createDecisions({
  adapter: typesafeAdapter(),
  providers: [
    githubProvider("https://github.com/zerolith-inc/decision-context/issues/1", {
      required: true,
    }),
    inlineProvider({ policy: "Page only for active outages." }),
  ],
  escalateProviders: [githubProvider("https://github.com/zerolith-inc/decision-context#readme")],
  onTrace(trace) {
    traces.push(trace);
  },
});

const result = await engine.decide({
  questions: {
    urgent: noul("Does the issue require paging now?"),
    team: choice({ platform: "Infrastructure", sdk: "Client libraries" }, "Who owns this?"),
  },
});
const { team } = result.answers;
if (team.status === "accepted") console.log(team.answer.choice);
console.log(result.metadata.warnings);
console.log(replay(traces, { accept: 0.9, reject: 0.1 }));
```

Traces omit raw state by default. Replay uses recorded probabilities and never calls a model. The OpenAI-compatible adapter always returns `calibrated: false`.

## Fetch endpoint

Use the engine above in a Fetch runtime. The handler accepts JSON with `questions` and optional `chunks`, `input`, `model`, `thresholds`, and `stateBudget`. Apply authentication in your host before exposing it.

```ts
export default { fetch: engine.toFetchHandler({ path: "/v1/decisions" }) };
```

## Custom provider

Add the provider to `providers` and pass `input: { id: "42" }` to `decide`. The engine runs providers concurrently and records optional failures as warnings. Set `required: true` to stop on failure.

```ts
import { defineProvider } from "decision-context";

const ticket = defineProvider({
  name: "tickets",
  priority: 10,
  timeoutMs: 1500,
  async fetch(input: { id: string }, { signal }) {
    const response = await fetch("https://example.org/tickets/" + encodeURIComponent(input.id), {
      signal,
    });
    if (!response.ok) throw new Error("Ticket lookup failed");
    return [{ id: "ticket:" + input.id, content: await response.text() }];
  },
});
```
