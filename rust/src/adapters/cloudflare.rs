use crate::{
    AdapterConfig, Error, ModelAdapter, ModelInput, ModelOutput, Task,
    adapters::{
        env_non_empty,
        normalize::{normalize_response, prepare_input},
        require_api_key_if_default,
        transport::post_json,
    },
};
use serde_json::{Value, json};

const DEFAULT_BASE_URL: &str = "https://api.cloudflare.com/client/v4";
const DEFAULT_MODEL: &str = "@cf/typesafe/jev";
const DEFAULT_TIMEOUT_MS: u64 = 10_000;

#[derive(Clone, Default)]
pub struct CloudflareConfig {
    pub adapter: AdapterConfig,
    pub account_id: Option<String>,
}

pub struct CloudflareAdapter {
    config: CloudflareConfig,
    client: reqwest::Client,
}

impl CloudflareAdapter {
    pub fn new(mut config: CloudflareConfig) -> Self {
        config.account_id = config
            .account_id
            .or_else(|| env_non_empty("CLOUDFLARE_ACCOUNT_ID"));
        config.adapter.api_key = config
            .adapter
            .api_key
            .or_else(|| env_non_empty("CLOUDFLARE_API_TOKEN"));
        config
            .adapter
            .base_url
            .get_or_insert_with(|| DEFAULT_BASE_URL.into());
        config
            .adapter
            .model
            .get_or_insert_with(|| DEFAULT_MODEL.into());
        let client = config.adapter.client.clone().unwrap_or_default();
        Self { config, client }
    }
}

impl ModelAdapter for CloudflareAdapter {
    fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput> {
        Box::pin(async move {
            let input = prepare_input(input)?;
            let account_id = self
                .config
                .account_id
                .as_deref()
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .ok_or(Error::Invalid("missing_account_id"))?;
            let base = self
                .config
                .adapter
                .base_url
                .as_deref()
                .unwrap_or(DEFAULT_BASE_URL)
                .trim_end_matches('/');
            require_api_key_if_default(&self.config.adapter, base, Some(DEFAULT_BASE_URL))?;
            let model = input
                .model
                .clone()
                .or_else(|| self.config.adapter.model.clone())
                .unwrap_or_else(|| DEFAULT_MODEL.into());
            let url = build_url(base, account_id, &model)?;
            let body = json!({
                "state": input.state,
                "questions": input.questions,
            });
            let (status, mut value) = post_json(
                &self.client,
                &self.config.adapter,
                &url,
                &body,
                DEFAULT_TIMEOUT_MS,
            )
            .await?;
            if value.get("success").is_some() {
                if value["success"] != true {
                    return Err(Error::Upstream {
                        status,
                        message: join_cloudflare_errors(&value["errors"]),
                        retry_after: None,
                    });
                }
                value = value["result"].take();
            }
            normalize_response(&value, &input, &model, true)
        })
    }
}

fn build_url(base: &str, account_id: &str, model: &str) -> Result<String, Error> {
    let mut url = reqwest::Url::parse(base).map_err(|_| Error::Invalid("invalid_base_url"))?;
    {
        let mut segments = url
            .path_segments_mut()
            .map_err(|_| Error::Invalid("invalid_base_url"))?;
        segments.pop_if_empty();
        segments.push("accounts");
        segments.push(account_id);
        segments.push("ai");
        segments.push("run");
        let mut pushed = false;
        for part in model.trim_start_matches('/').split('/') {
            if part.is_empty() || part == "." || part == ".." {
                return Err(Error::Invalid("invalid_model"));
            }
            segments.push(part);
            pushed = true;
        }
        if !pushed {
            return Err(Error::Invalid("invalid_model"));
        }
    }
    Ok(url.into())
}

fn join_cloudflare_errors(errors: &Value) -> String {
    errors
        .as_array()
        .map(|items| {
            items
                .iter()
                .filter_map(|e| e["message"].as_str().or_else(|| e.as_str()))
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .collect::<Vec<_>>()
                .join("; ")
        })
        .filter(|s| !s.is_empty())
        .unwrap_or_else(|| "Cloudflare API returned success=false".into())
}
