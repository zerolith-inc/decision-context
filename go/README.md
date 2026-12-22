# decision-context for Go

Go 1.24+ SDK for assembling deterministic shared context, invoking System One
decision models, routing on calibrated probabilities, running optional Stage 2
escalation, and replaying decision traces offline.

```sh
go get github.com/zerolith-inc/decision-context/go@main
```

## Quickstart with a custom provider

Set `TYPESAFE_API_KEY`, save this as `main.go`, and run `go run .`.

```go
package main

import (
	"context"
	"fmt"
	"log"

	dc "github.com/zerolith-inc/decision-context/go"
)

func main() {
	engine := dc.Engine{
		Adapter: dc.TypeSafeAdapter(dc.AdapterConfig{}),
		Providers: []dc.Provider{
			dc.NewProvider(
				dc.ProviderConfig{Name: "account", Priority: 10, Required: true},
				func(ctx context.Context, input any) ([]dc.ContextChunk, error) {
					return []dc.ContextChunk{{ID: "plan", Content: "Enterprise"}}, nil
				},
			),
			dc.InlineProvider(map[string]string{
				"policy": "Page only for ongoing outages.",
			}),
		},
	}

	result, err := engine.Decide(context.Background(), dc.Request{
		Questions: dc.Questions{
			"page":   dc.Noul("Should we page on-call now?"),
			"impact": dc.Score([]string{"minor", "degraded", "unavailable"}),
			"team":   dc.Choice(map[string]string{"docs": "Documentation", "dev": "Code"}),
		},
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Answers["page"].Status, result.Metadata.Warnings)
}
```

## Core features

- **Shared-state packing**: up to 100 questions share one deterministic state string (24,000 Unicode code points by default).
- **Routing & escalation**: `Noul` routes on `noul`; `Choice` and `Score` route on `confidence`. Defaults accept at `0.8` and reject at `0.2`, while refusals stay distinct. Configure `Engine.Escalation` to collect extra evidence once for unresolved answers.
- **Providers**: bring your own with `NewProvider(ProviderConfig, ProviderFunc)` or use `InlineProvider`. Providers run concurrently in registration order via `errgroup.WithContext`; optional failures are recorded in `Metadata.Warnings`.
- **Adapters**: `SystemOneAdapter`, `TypeSafeAdapter`, `VercelAdapter`, `OpenRouterAdapter`, `OrcaRouterAdapter`, `CloudflareAdapter` (with `CloudflareConfig.AccountID`), and `DefineAdapter(fn, retryCfg...)`.
- **Retry & backoff**: configure `RetryConfig` (`MaxRetries`, `BackoffInitial`, `BackoffMax`, `BackoffJitter`, `MaxRetryAfter`) on `AdapterConfig` or `DefineAdapter`. Retries use `cenkalti/backoff/v5` and respect `Retry-After-Ms`, `Retry-After`, and caller cancellation.
- **Custom endpoints**: setting a non-default `BaseURL` allows empty `APIKey` and omits the `Authorization` header.

## HTTP endpoint

Serve `POST /v1/decisions` on localhost (override the route with `WithPath`).

```go
log.Fatal(http.ListenAndServe("127.0.0.1:8080", engine.Handler()))
```

Errors follow `{ "error": { "code": "...", "message": "..." } }` with status codes
`404` (`not_found`), `405` (`method_not_allowed`), `413` (`body_too_large`),
`400` (`invalid_json`), `422` (`validation_error`), `504` (`timeout`), and
`502` (`upstream_error`).

## Offline replay

Capture traces via `Engine.TraceSink`. Raw state is omitted unless
`IncludeRawStateInTrace` is true.

```go
var traces []dc.DecisionTrace
engine.TraceSink = func(t dc.DecisionTrace) { traces = append(traces, t) }

_, err := engine.Decide(context.Background(), dc.Request{
	Questions: dc.Questions{"page": dc.Noul("Page on-call?")},
})
if err != nil {
	log.Fatal(err)
}

report, err := dc.Replay(traces, dc.Thresholds{Accept: 0.9, Reject: 0.1})
if err != nil {
	log.Fatal(err)
}
fmt.Println(report.Counts, report.UncalibratedTraces)
```
