# decision-context for Rust

Batch decisions against one shared state, route by confidence, and replay thresholds offline.

## Install

In your app's `Cargo.toml` (edition 2024), use the SDK from this repository.

```toml
[dependencies]
decision-context = { git = "https://github.com/zerolith-inc/decision-context.git", features = ["axum"] }
tokio = { version = "1", features = ["macros", "rt-multi-thread", "net"] }
axum = "0.8"
serde_json = "1"
```

Omit the `axum` feature and dependency for a client-only app.

## Quickstart with a custom provider

Set `TYPESAFE_API_KEY`. Pass any async closure to `fn_provider` to load context from your own database, HTTP client, or queue.

```rust,no_run
use decision_context::*;
use std::sync::Arc;

#[tokio::main(flavor = "current_thread")]
async fn main() -> Result<(), Error> {
    let mut engine = DecisionEngine::new(Arc::new(TypeSafeAdapter::new(AdapterConfig::default())));

    let customer = fn_provider(
        ProviderConfig {
            required: true,
            ..ProviderConfig::new("customer")
        },
        |input| async move {
            let tier = input["tier"].as_str().unwrap_or("unknown");
            Ok(vec![ContextChunk::new("tier", tier)])
        },
    );
    engine.providers.push(customer);
    engine.providers.push(Arc::new(InlineProvider::new(vec![
        ContextChunk::new("policy", "Escalate production outages immediately."),
    ])));

    let result = engine
        .decide(Request {
            input: serde_json::json!({ "tier": "enterprise" }),
            questions: [
                ("urgent".into(), Question::noul("Does this need immediate action?")),
                ("impact".into(), Question::score(vec!["Low".into(), "High".into()])),
            ]
            .into(),
            ..Default::default()
        })
        .await?;
    println!("{:?}", result.answers);
    Ok(())
}
```

For a reusable client, implement `Provider` on a `Send + Sync` struct:

```rust
use decision_context::*;

struct Policy(ProviderConfig);

impl Provider for Policy {
    fn config(&self) -> &ProviderConfig {
        &self.0
    }
    fn fetch(&self, _: serde_json::Value) -> Task<'_, Vec<ContextChunk>> {
        Box::pin(async { Ok(vec![ContextChunk::new("policy", "Review refunds")]) })
    }
}
```

## Escalation

Push providers to `engine.escalation.escalate_providers` to fetch extra context once on uncertainty or refusal. By default, stage 2 re-evaluates only unresolved questions. The default state budget is 24,000 Unicode scalar values. Optional provider failures appear in `result.metadata.warnings`.

## Model adapters

Built-in adapters:

- `TypeSafeAdapter` (`TYPESAFE_API_KEY`, `TYPESAFE_BASE_URL`, `TYPESAFE_DEFAULT_MODEL`)
- `VercelAdapter` (`AI_GATEWAY_API_KEY` or `VERCEL_AI_GATEWAY_API_KEY`)
- `OpenRouterAdapter` (`OPENROUTER_API_KEY`)
- `OrcaRouterAdapter` (`ORCAROUTER_API_KEY`)
- `SystemOneAdapter` (any System One-compatible endpoint via `AdapterConfig`)
- `CloudflareAdapter` (via `CloudflareConfig` with `account_id`, `CLOUDFLARE_ACCOUNT_ID`, `CLOUDFLARE_API_TOKEN`)
- `define_adapter` for custom async models (set `calibrated: false` for uncalibrated LLMs)

Pass `AdapterConfig { client: Some(reqwest_client), ..Default::default() }` to share a preconfigured `reqwest::Client`. Dropping the decision future cancels pending HTTP requests and `backon` retry sleeps.

## Axum

Serve `POST /v1/decisions` with the configured engine (requires `features = ["axum"]`).

```rust,no_run
use decision_context::*;

async fn serve(engine: DecisionEngine) -> std::io::Result<()> {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:3000").await?;
    axum::serve(listener, engine.router()).await
}
```

## Offline replay

Set `engine.trace_sink` to an `Arc`-wrapped callback accepting `DecisionTrace`. Raw `state` is omitted unless `include_raw_state_in_trace` is enabled.

```rust
use decision_context::*;

fn evaluate(json: &str) -> Result<ReplayReport, Box<dyn std::error::Error>> {
    let traces: Vec<DecisionTrace> = serde_json::from_str(json)?;
    Ok(replay(&traces, Thresholds { accept: 0.9, reject: 0.1 })?)
}
```
