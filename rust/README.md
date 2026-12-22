# decision-context for Rust

Batch decisions against one shared state, route by confidence, and replay thresholds offline.

## Install

In your app's Cargo.toml (edition 2024), use the SDK from this repository.

```toml
[dependencies]
decision-context = { git = "https://github.com/zerolith-inc/decision-context.git", features = ["axum"] }
tokio = { version = "1", features = ["macros", "rt-multi-thread", "net"] }
axum = "0.8"
serde_json = "1"
```

Omit the axum feature and dependency for a client-only app.

## Triage an issue

Set TYPESAFE_API_KEY. GitHub uses GITHUB_TOKEN if available. The issue and policy are sent to the configured model.

```rust,no_run
use decision_context::*;
use std::sync::Arc;

#[tokio::main(flavor = "current_thread")]
async fn main() -> Result<(), Error> {
    let mut engine = DecisionEngine::new(Arc::new(TypeSafeAdapter::new(Default::default())));
    let mut issue = GitHubProvider::from_url("https://github.com/rust-lang/rust/issues/1")?;
    issue.config.required = true;
    engine.providers.push(Arc::new(issue));
    engine.providers.push(Arc::new(InlineProvider::new(vec![
        ContextChunk::new("policy", "Escalate production outages immediately."),
    ])));
    let result = engine.decide(Request {
        questions: [
            ("urgent".into(), Question::noul("Does this need immediate action?")),
            ("impact".into(), Question::score(vec!["Low".into(), "High".into()])),
        ].into(),
        ..Default::default()
    }).await?;
    println!("{:?}", result.answers);
    Ok(())
}
```

Add an Arc-wrapped HttpProvider::new(url) to engine.escalation.escalate_providers to fetch extra context once on uncertainty or refusal. The second call evaluates only unresolved questions by default. The default state budget is 24,000 Unicode scalar values. Each provider has a configurable timeout. Optional failures appear in result.metadata.warnings.

Use CloudflareAdapter, VercelAdapter, OpenRouterAdapter or OrcaRouterAdapter with the same AdapterConfig. OpenAICompatAdapter always reports calibrated = false. Use define_adapter for custom async model calls. Dropping the decision future cancels pending model requests and retry sleeps.

## Custom provider

Pass a closure to fn_provider. Request.input supplies the JSON value.

```rust
use decision_context::*;
let customer = fn_provider(ProviderConfig::new("customer"), |input| async move {
    let tier = input["tier"].as_str().unwrap_or("unknown");
    Ok(vec![ContextChunk::new("tier", tier)])
});
let mut engine = DecisionEngine::new(std::sync::Arc::new(TypeSafeAdapter::new(Default::default())));
engine.providers.push(customer);
```

For a reusable client, implement Provider on a Send + Sync struct. Return a reference to its ProviderConfig from config and a boxed future from fetch.

```rust
use decision_context::*;
struct Policy(ProviderConfig);
impl Provider for Policy {
    fn config(&self) -> &ProviderConfig { &self.0 }
    fn fetch(&self, _: serde_json::Value) -> Task<'_, Vec<ContextChunk>> {
        Box::pin(async { Ok(vec![ContextChunk::new("policy", "Review refunds")]) })
    }
}
```

## Axum

Serve POST /v1/decisions with the configured engine.

```rust,no_run
use decision_context::*;
async fn serve(engine: DecisionEngine) -> std::io::Result<()> {
    let listener = tokio::net::TcpListener::bind("127.0.0.1:3000").await?;
    axum::serve(listener, engine.router()).await
}
```

## Offline replay

Set engine.trace_sink to an Arc-wrapped callback accepting DecisionTrace. Raw state is omitted unless include_raw_state_in_trace is enabled. Given a saved JSON array of traces, replay requires no network calls.

```rust
use decision_context::*;
fn evaluate(json: &str) -> Result<ReplayReport, Box<dyn std::error::Error>> {
    let traces: Vec<DecisionTrace> = serde_json::from_str(json)?;
    Ok(replay(&traces, Thresholds { accept: 0.9, reject: 0.1 })?)
}
```
