use crate::AdapterConfig;
use backon::ExponentialBuilder;
use reqwest::header::HeaderMap;
use std::time::{Duration, SystemTime};

pub(crate) fn backoff_builder(config: &AdapterConfig) -> ExponentialBuilder {
    ExponentialBuilder::default()
        .with_min_delay(Duration::from_millis(config.backoff_initial_ms))
        .with_max_delay(Duration::from_millis(config.backoff_max_ms))
        .with_max_times(config.max_retries as usize)
        .with_jitter()
}

pub(crate) fn parse_retry_after(headers: &HeaderMap, max_ms: u64) -> Option<Duration> {
    let bounded = |ms: f64| {
        if ms.is_finite() && (0.0..=max_ms as f64).contains(&ms) {
            Some(Duration::from_millis(ms.round() as u64))
        } else {
            None
        }
    };
    if let Some(duration) = headers
        .get("retry-after-ms")
        .and_then(|v| v.to_str().ok()?.parse::<f64>().ok())
        .and_then(bounded)
    {
        return Some(duration);
    }
    let raw = headers.get("retry-after")?.to_str().ok()?.trim();
    if let Ok(seconds) = raw.parse::<f64>() {
        return bounded(seconds * 1000.0);
    }
    let delay = httpdate::parse_http_date(raw)
        .ok()?
        .duration_since(SystemTime::now())
        .ok()?;
    (delay <= Duration::from_millis(max_ms)).then_some(delay)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn retry_after_precedence() {
        let mut headers = HeaderMap::new();
        headers.insert("retry-after", "3".parse().unwrap());
        headers.insert("retry-after-ms", "250".parse().unwrap());
        assert_eq!(
            parse_retry_after(&headers, 60_000),
            Some(Duration::from_millis(250))
        );

        headers.insert("retry-after-ms", "60001".parse().unwrap());
        assert_eq!(
            parse_retry_after(&headers, 60_000),
            Some(Duration::from_secs(3))
        );

        headers.insert(
            "retry-after",
            httpdate::fmt_http_date(SystemTime::now() + Duration::from_secs(20))
                .parse()
                .unwrap(),
        );
        assert!(parse_retry_after(&headers, 60_000).is_some());
    }
}
