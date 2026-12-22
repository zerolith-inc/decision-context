# decision-context for Go

Go 1.24+, standard library only.

```sh
go get github.com/zerolith-inc/decision-context/go@main
```

## Triage a GitHub issue

Set `TYPESAFE_API_KEY`. The GitHub provider uses `GITHUB_TOKEN` when available.
Save this as `main.go` in a Go module and run `go run .`.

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
            dc.GitHubProvider(dc.GitHubConfig{
                URL: "https://github.com/golang/go/issues/1",
                ProviderConfig: dc.ProviderConfig{Required: true},
            }),
            dc.InlineProvider(map[string]string{"policy": "Page only for ongoing outages."}),
        },
    }
    result, err := engine.Decide(context.Background(), dc.Request{
        Questions: dc.Questions{
            "page": dc.Noul("Should we page on-call now?"),
            "impact": dc.Score([]string{"minor", "degraded", "unavailable"}),
            "team": dc.Choice(map[string]string{"docs": "Documentation", "dev": "Code"}),
        },
    })
    if err != nil { log.Fatal(err) }
    fmt.Println(result.Answers["page"].Status, result.Metadata.Warnings)
}
```

The engine shares one state (24,000 Unicode characters by default) across up to
100 questions. Score levels start at the lowest. Routing uses the true probability
for noul and confidence for choice and score. Defaults accept at 0.8 and reject
at 0.2. Refusals stay distinct. Set `Engine.Escalation.EscalateProviders` to
fetch more evidence once for uncertain answers and refusals.

Other adapters include `CloudflareAdapter`, `VercelAdapter`, `OpenRouterAdapter`,
`OrcaRouterAdapter` and `OpenAICompatAdapter` (always uncalibrated).
Use `DefineAdapter` with a function accepting `context.Context` and `AdapterInput`
and returning `(AdapterOutput, error)`. Supply an answer for every question.

## Custom provider

Append this before calling Decide. Providers run concurrently. Honor cancellation
and treat `Request.Input` as read-only. Optional failures appear in warnings.

```go
engine.Providers = append(engine.Providers, dc.NewProvider(
    dc.ProviderConfig{Name: "account", Priority: 10},
    func(ctx context.Context, input any) ([]dc.ContextChunk, error) {
        return []dc.ContextChunk{{ID: "plan", Content: "Enterprise"}}, nil
    },
))
```

For remote text use `dc.HTTPProvider(dc.HTTPConfig{URL: "https://example.org"})`.
For local files use `dc.FilesProvider(dc.FilesConfig{BaseDir: "docs", Paths: []string{"**/*.md"}})`.
Paths are relative to BaseDir, which defaults to the working directory.

## HTTP

With `net/http` imported, serve `POST /v1/decisions` on localhost.

```go
log.Fatal(http.ListenAndServe("127.0.0.1:8080", engine.Handler()))
```

## Offline replay

Capture traces before calling Decide. State is omitted unless
`IncludeRawStateInTrace` is set. This example uses a single caller. Synchronize
the sink if sharing the engine across goroutines.

```go
var traces []dc.DecisionTrace
engine.TraceSink = func(t dc.DecisionTrace) { traces = append(traces, t) }
_, err := engine.Decide(context.Background(), dc.Request{
    Questions: dc.Questions{"page": dc.Noul("Page on-call?")},
})
if err != nil { log.Fatal(err) }
report, err := dc.Replay(traces, dc.Thresholds{Accept: 0.9, Reject: 0.1})
if err != nil { log.Fatal(err) }
fmt.Println(report.Counts, report.UncalibratedTraces)
```
