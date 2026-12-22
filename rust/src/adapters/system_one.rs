use crate::{
    AdapterConfig, Error, ModelAdapter, ModelInput, ModelOutput, Task,
    adapters::{
        env_non_empty,
        normalize::{normalize_response, prepare_input},
        require_api_key_if_default,
        transport::post_json,
    },
};
use serde_json::json;

const DEFAULT_TIMEOUT_MS: u64 = 10_000;

pub struct SystemOneAdapter {
    config: AdapterConfig,
    client: reqwest::Client,
    default_base: Option<&'static str>,
}

impl SystemOneAdapter {
    pub fn new(config: AdapterConfig) -> Self {
        let client = config.client.clone().unwrap_or_default();
        Self {
            config,
            client,
            default_base: None,
        }
    }

    fn preset(
        mut config: AdapterConfig,
        default_base: &'static str,
        default_model: &'static str,
        api_key_envs: &[&str],
        base_url_env: Option<&str>,
        model_env: Option<&str>,
    ) -> Self {
        if let Some(var) = base_url_env {
            config.base_url = config.base_url.or_else(|| env_non_empty(var));
        }
        if let Some(var) = model_env {
            config.model = config.model.or_else(|| env_non_empty(var));
        }
        for var in api_key_envs {
            config.api_key = config.api_key.or_else(|| env_non_empty(var));
        }
        config.base_url.get_or_insert_with(|| default_base.into());
        config.model.get_or_insert_with(|| default_model.into());
        let client = config.client.clone().unwrap_or_default();
        Self {
            config,
            client,
            default_base: Some(default_base),
        }
    }
}

impl ModelAdapter for SystemOneAdapter {
    fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput> {
        Box::pin(async move {
            let input = prepare_input(input)?;
            let raw_base = self
                .config
                .base_url
                .as_deref()
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .ok_or(Error::Config("missing_base_url"))?
                .trim_end_matches('/');
            let base = raw_base
                .strip_suffix("/v1/systemone")
                .unwrap_or(raw_base)
                .trim_end_matches('/');
            require_api_key_if_default(&self.config, base, self.default_base)?;
            let url = format!("{base}/v1/systemone");
            let model = input
                .model
                .as_deref()
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .or_else(|| {
                    self.config
                        .model
                        .as_deref()
                        .map(str::trim)
                        .filter(|s| !s.is_empty())
                })
                .ok_or(Error::Config("missing_model"))?
                .to_owned();
            let body = json!({
                "model": model,
                "state": input.state,
                "questions": input.questions,
            });
            let (_, value) =
                post_json(&self.client, &self.config, &url, &body, DEFAULT_TIMEOUT_MS).await?;
            normalize_response(&value, &input, &model, true)
        })
    }
}

macro_rules! system_one_preset {
    ($name:ident, $base:literal, $model:literal, $keys:expr, $base_env:expr, $model_env:expr) => {
        pub struct $name(SystemOneAdapter);

        impl $name {
            pub fn new(config: AdapterConfig) -> Self {
                Self(SystemOneAdapter::preset(
                    config, $base, $model, $keys, $base_env, $model_env,
                ))
            }
        }

        impl ModelAdapter for $name {
            fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput> {
                self.0.decide(input)
            }
        }
    };
}

system_one_preset!(
    TypeSafeAdapter,
    "https://api.typesafe.ai",
    "jev-latest",
    &["TYPESAFE_API_KEY"],
    Some("TYPESAFE_BASE_URL"),
    Some("TYPESAFE_DEFAULT_MODEL")
);
system_one_preset!(
    VercelAdapter,
    "https://ai-gateway.vercel.sh/typesafe",
    "jev-latest",
    &["AI_GATEWAY_API_KEY", "VERCEL_AI_GATEWAY_API_KEY"],
    None,
    None
);
system_one_preset!(
    OpenRouterAdapter,
    "https://openrouter.ai/api",
    "typesafe/jev-latest",
    &["OPENROUTER_API_KEY"],
    None,
    None
);
system_one_preset!(
    OrcaRouterAdapter,
    "https://api.orcarouter.ai",
    "typesafe/jev-latest",
    &["ORCAROUTER_API_KEY"],
    None,
    None
);
