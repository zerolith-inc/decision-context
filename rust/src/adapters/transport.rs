use crate::{
    AdapterConfig, Error,
    adapters::retry::{adjust_delay, backoff_builder, parse_retry_after},
};
use backon::Retryable;
use reqwest::{
    Url,
    header::{AUTHORIZATION, HeaderValue},
};
use serde_json::Value;
use std::time::Duration;

const MAX_ERROR_BYTES: usize = 4096;

pub(crate) async fn post_json(
    client: &reqwest::Client,
    config: &AdapterConfig,
    url: &str,
    body: &Value,
    default_timeout_ms: u64,
) -> Result<(u16, Value), Error> {
    let parsed_url = Url::parse(url)
        .ok()
        .filter(|u| matches!(u.scheme(), "http" | "https") && u.has_host())
        .ok_or(Error::Config("invalid_base_url"))?;
    let timeout = Duration::from_millis(config.timeout_ms.unwrap_or(default_timeout_ms));
    let backoff = backoff_builder(config);
    (|| async { post_json_once(client, config, parsed_url.clone(), body, timeout).await })
        .retry(backoff)
        .when(Error::is_retryable)
        .adjust(|err, dur| adjust_delay(config, err, dur))
        .await
}

async fn post_json_once(
    client: &reqwest::Client,
    config: &AdapterConfig,
    url: Url,
    body: &Value,
    timeout: Duration,
) -> Result<(u16, Value), Error> {
    let mut req = client.post(url).timeout(timeout).json(body);
    if let Some(key) = &config.api_key
        && !key.trim().is_empty()
    {
        let mut auth = HeaderValue::from_str(&format!("Bearer {key}"))
            .map_err(|_| Error::Config("invalid_header"))?;
        auth.set_sensitive(true);
        req = req.header(AUTHORIZATION, auth);
    }
    let resp = req.send().await.map_err(|err| {
        if err.is_builder() {
            Error::Config("invalid_header")
        } else {
            err.into()
        }
    })?;
    let status = resp.status();
    if !status.is_success() {
        let retry_after = parse_retry_after(resp.headers(), config.max_retry_after_ms);
        let message = extract_error_message(read_error_bytes(resp).await);
        return Err(Error::Upstream {
            status: status.as_u16(),
            message,
            retry_after,
        });
    }
    let bytes = resp.bytes().await?;
    let value = serde_json::from_slice(&bytes).map_err(|_| Error::Protocol)?;
    Ok((status.as_u16(), value))
}

async fn read_error_bytes(mut resp: reqwest::Response) -> Vec<u8> {
    let mut buf = Vec::new();
    while buf.len() < MAX_ERROR_BYTES {
        match resp.chunk().await {
            Ok(Some(chunk)) => {
                let take = (MAX_ERROR_BYTES - buf.len()).min(chunk.len());
                buf.extend_from_slice(&chunk[..take]);
            }
            _ => break,
        }
    }
    buf
}

fn decode_utf8_safe(mut bytes: Vec<u8>) -> String {
    if let Err(err) = std::str::from_utf8(&bytes)
        && err.error_len().is_none()
    {
        bytes.truncate(err.valid_up_to());
    }
    String::from_utf8_lossy(&bytes).into_owned()
}

fn extract_error_message(bytes: Vec<u8>) -> String {
    let text = decode_utf8_safe(bytes);
    if let Ok(value) = serde_json::from_str::<Value>(&text) {
        let message = value["error"]["message"]
            .as_str()
            .or_else(|| value["errors"][0]["message"].as_str())
            .or_else(|| value["message"].as_str())
            .or_else(|| value["detail"].as_str());
        if let Some(msg) = message.map(str::trim).filter(|s| !s.is_empty()) {
            return msg.to_owned();
        }
    }
    text.trim().to_owned()
}
