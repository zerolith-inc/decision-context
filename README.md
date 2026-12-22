# decision-context

Focused, standalone context assembly, confidence-gated routing, 2-stage escalation, and offline threshold replay for **System One decision models** (TypeSafe AI Jev, Cloudflare Clef, and gateway-hosted Jev) across **Go**, **TypeScript**, **Python**, and **Rust**.

All four SDKs implement the same [Canonical Specification](spec/SPEC.md) and pass 100% of the shared [conformance fixtures](spec/conformance/).

## Features

- **Shared-state batching**: Evaluate up to 100 typed questions (`noul`, `choice`, `score`) against a single packed `state` with explicit `refusal` handling.
- **Deterministic `state` packer**: Priority-ordered deduplication, code-point budgeting (default `24,000` Unicode scalar values), explicit truncation markers, and full `includedChunks` / `truncatedChunks` / `droppedChunks` accounting.
- **1-function custom providers + `inline`**: Plug in any database, API, search engine, or official SDK with `defineProvider` / `NewProvider` / `@provider` / `fn_provider`, concurrent execution with per-provider timeouts, and graceful partial degradation.
- **System One model adapters**: Generic `systemOneAdapter` + thin gateway presets (`typesafe`, `vercel`, `openrouter`, `orcarouter`) + `cloudflare`, plus `defineAdapter` for custom models, with bounded 429 exponential backoff + jitter (`Retry-After`) and cancellation.
- **Confidence routing & 2-stage escalation**: Configurable `{ accept, reject }` thresholds, `"accepted" | "rejected" | "uncertain" | "refusal"` statuses, and one-shot `escalateProviders` re-evaluation.
- **Offline `replay()` & ZDR traces**: JSON traces omit raw `state` by default; `replay(traces, thresholds)` recomputes routing distributions locally with zero model calls.
- **Minimal `/v1/decisions` HTTP helpers**: `toFetchHandler()` (TS), `Handler()` (Go), `to_asgi()` (Python), and optional `axum` `router()` (Rust).

## Packages

| Language | Directory | Package / Module | Core Dependencies | Guide |
| --- | --- | --- | --- | --- |
| **Go** | [`go/`](go/) | `github.com/zerolith-inc/decision-context/go` | `backoff/v5`, `x/sync` | [go/README.md](go/README.md) |
| **TypeScript** | [`ts/`](ts/) | `decision-context` (ESM / Web Standard) | `ky`, `zod` | [ts/README.md](ts/README.md) |
| **Python** | [`py/`](py/) | `decision-context` (`decision_context`) | `httpx`, `pydantic`, `tenacity` | [py/README.md](py/README.md) |
| **Rust** | [`rust/`](rust/) | `decision-context` (edition 2024) | `reqwest`, `serde`, `tokio`, `backon` (+ optional `axum`) | [rust/README.md](rust/README.md) |

## Quickstart (TypeScript)

Set `TYPESAFE_API_KEY`:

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

const ticketProvider = defineProvider<{ ticketId: string }>({
  name: "ticket",
  required: true,
  async fetch({ ticketId }, { signal }) {
    const res = await fetch(`https://api.example.com/tickets/${ticketId}`, { signal });
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    return [{ id: `ticket:${ticketId}`, content: await res.text() }];
  },
});

const traces: DecisionTrace[] = [];
const engine = createDecisions({
  adapter: typesafeAdapter(),
  providers: [
    ticketProvider,
    inlineProvider({ policy: "Page only for active outages." }),
  ],
  onTrace: (trace) => {
    traces.push(trace);
  },
});

const result = await engine.decide({
  input: { ticketId: "INC-42" },
  questions: {
    urgent: noul("Does the incident require paging now?"),
    team: choice({ platform: "Infrastructure", sdk: "Client libraries" }, "Who owns this?"),
  },
});

if (result.answers.team.status === "accepted") {
  console.log(result.answers.team.answer.choice);
}
console.log(replay(traces, { accept: 0.9, reject: 0.1 }));
```

## Quickstart (Go)

```go
ticketProvider := dc.NewProvider(
	dc.ProviderConfig{Name: "ticket", Required: true},
	func(ctx context.Context, input any) ([]dc.ContextChunk, error) {
		id := input.(string)
		return []dc.ContextChunk{{ID: "ticket:" + id, Content: "Checkout 503 rate at 18%"}}, nil
	},
)

engine := dc.Engine{
	Adapter: dc.TypeSafeAdapter(dc.AdapterConfig{}),
	Providers: []dc.Provider{
		ticketProvider,
		dc.InlineProvider(map[string]string{"policy": "Page only for ongoing outages."}),
	},
}

result, err := engine.Decide(ctx, dc.Request{
	Input: "INC-42",
	Questions: dc.Questions{
		"page":   dc.Noul("Should we page on-call now?"),
		"impact": dc.Score([]string{"minor", "degraded", "unavailable"}),
		"team":   dc.Choice(map[string]string{"docs": "Documentation", "dev": "Code"}),
	},
})
```

See [py/README.md](py/README.md) and [rust/README.md](rust/README.md) for Python and Rust quickstarts, HTTP servers, and custom provider examples.

## Custom Providers (1-Function Ergonomics)

- **TypeScript**: `defineProvider({ name, priority, timeoutMs, async fetch(input, { signal }) { ... } })`
- **Go**: `dc.NewProvider(dc.ProviderConfig{Name: "crm", Priority: 10}, func(ctx context.Context, input any) ([]dc.ContextChunk, error) { ... })`
- **Python**: `@dc.provider(name="crm", priority=10, timeout_ms=3000)`
- **Rust**: `fn_provider(ProviderConfig::new("crm").priority(10), |input| async move { ... })`

## Conformance & Local Verification

Every language reads the shared JSON fixtures directly from [`spec/conformance/`](spec/conformance/):

```sh
# Go
(cd go && test -z "$(gofmt -l .)" && go vet ./... && go test -race ./...)

# TypeScript
(cd ts && pnpm install --frozen-lockfile && pnpm run fmt:check && pnpm run lint && pnpm run check && pnpm run build && pnpm run test)

# Python
(cd py && uv sync --frozen && uv run ruff check && uv run ruff format --check && uv run mypy --strict src tests && uv run pytest)

# Rust
(cd rust && cargo fmt --all -- --check && cargo clippy --all-targets -- -D warnings && cargo clippy --all-targets --all-features -- -D warnings && cargo test && cargo test --all-features)
```

## License

MIT — see [LICENSE](LICENSE).
