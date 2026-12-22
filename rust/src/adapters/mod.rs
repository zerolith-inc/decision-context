mod cloudflare;
mod define;
mod normalize;
mod retry;
mod system_one;
mod transport;

pub use cloudflare::{CloudflareAdapter, CloudflareConfig};
pub use define::{define_adapter, define_adapter_with_config};
pub use system_one::{
    OpenRouterAdapter, OrcaRouterAdapter, SystemOneAdapter, TypeSafeAdapter, VercelAdapter,
};

use crate::{Error, Map, Questions, RawAnswer, Task, Usage};

#[derive(Clone, Debug)]
pub struct ModelInput {
    pub state: String,
    pub questions: Questions,
    pub model: Option<String>,
}

#[derive(Debug)]
pub struct ModelOutput {
    pub model: String,
    pub calibrated: bool,
    pub answers: Map<RawAnswer>,
    pub usage: Option<Usage>,
}

impl ModelOutput {
    pub fn new(model: impl Into<String>, calibrated: bool, answers: Map<RawAnswer>) -> Self {
        Self {
            model: model.into(),
            calibrated,
            answers,
            usage: None,
        }
    }
}

pub trait ModelAdapter: Send + Sync {
    fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput>;
}

#[derive(Clone)]
pub struct AdapterConfig {
    pub base_url: Option<String>,
    pub api_key: Option<String>,
    pub model: Option<String>,
    pub timeout_ms: Option<u64>,
    pub max_retries: u32,
    pub backoff_initial_ms: u64,
    pub backoff_max_ms: u64,
    pub backoff_jitter: f64,
    pub max_retry_after_ms: u64,
    pub client: Option<reqwest::Client>,
}

impl Default for AdapterConfig {
    fn default() -> Self {
        Self {
            base_url: None,
            api_key: None,
            model: None,
            timeout_ms: None,
            max_retries: 2,
            backoff_initial_ms: 500,
            backoff_max_ms: 5000,
            backoff_jitter: 0.25,
            max_retry_after_ms: 60_000,
            client: None,
        }
    }
}

pub(crate) fn env_non_empty(key: &str) -> Option<String> {
    std::env::var(key).ok().filter(|s| !s.is_empty())
}

pub(crate) fn require_api_key_if_default(
    config: &AdapterConfig,
    base: &str,
    default_base: Option<&str>,
) -> Result<(), Error> {
    let uses_default = default_base.is_some_and(|d| base == d.trim_end_matches('/'));
    if uses_default
        && config
            .api_key
            .as_deref()
            .is_none_or(|k| k.trim().is_empty())
    {
        return Err(Error::Config("missing_api_key"));
    }
    Ok(())
}
