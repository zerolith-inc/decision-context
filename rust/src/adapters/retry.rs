use crate::{AdapterConfig, Error};
use backon::ExponentialBuilder;
use reqwest::header::HeaderMap;
use std::{
    collections::hash_map::RandomState,
    hash::BuildHasher,
    time::{Duration, SystemTime},
};

pub(crate) fn backoff_builder(config: &AdapterConfig) -> ExponentialBuilder {
    let max = config.backoff_max_ms;
    let initial = config.backoff_initial_ms.min(max);
    ExponentialBuilder::default()
        .with_min_delay(Duration::from_millis(initial))
        .with_max_delay(Duration::from_millis(max))
        .with_max_times(config.max_retries as usize)
}

pub(crate) fn adjust_delay(
    config: &AdapterConfig,
    err: &Error,
    dur: Option<Duration>,
) -> Option<Duration> {
    adjust_delay_with(config, err, dur, rand_unit)
}

fn adjust_delay_with(
    config: &AdapterConfig,
    err: &Error,
    dur: Option<Duration>,
    rand_fn: impl FnOnce() -> f64,
) -> Option<Duration> {
    let base = dur?;
    if let Some(ra) = err.retry_after()
        && ra <= Duration::from_millis(config.max_retry_after_ms)
    {
        return Some(ra);
    }
    let max_delay = Duration::from_millis(config.backoff_max_ms);
    let clamped_base = base.min(max_delay);
    let jitter = if config.backoff_jitter.is_finite() {
        config.backoff_jitter.clamp(0.0, 1.0)
    } else {
        0.0
    };
    if jitter == 0.0 {
        return Some(clamped_base);
    }
    let unit = rand_fn().clamp(0.0, 1.0);
    let scaled = (clamped_base.as_secs_f64() * (1.0 - unit * jitter)).max(0.0);
    Some(
        Duration::try_from_secs_f64(scaled)
            .unwrap_or(clamped_base)
            .min(max_delay),
    )
}

fn rand_unit() -> f64 {
    let bits = RandomState::new().hash_one(0u64) >> 11;
    (bits as f64) / ((1u64 << 53) as f64)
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
    use backon::BackoffBuilder;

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

    #[test]
    fn backoff_zero_jitter_exact_and_capped() {
        let config = AdapterConfig {
            max_retries: 4,
            backoff_initial_ms: 125,
            backoff_max_ms: 300,
            backoff_jitter: 0.0,
            ..Default::default()
        };
        let mut backoff = backoff_builder(&config).build();
        let err = Error::Transport;
        let delays: Vec<_> = (0..5)
            .map(|_| adjust_delay(&config, &err, backoff.next()))
            .collect();
        assert_eq!(
            delays,
            vec![
                Some(Duration::from_millis(125)),
                Some(Duration::from_millis(250)),
                Some(Duration::from_millis(300)),
                Some(Duration::from_millis(300)),
                None,
            ]
        );
        // Zero jitter returns the exact base duration clamped to backoff_max_ms.
        assert_eq!(
            adjust_delay(&config, &err, Some(Duration::from_millis(100))),
            Some(Duration::from_millis(100))
        );
        assert_eq!(
            adjust_delay(&config, &err, Some(Duration::from_millis(500))),
            Some(Duration::from_millis(300))
        );
    }

    #[test]
    fn backoff_jitter_is_bounded_downward() {
        let config = AdapterConfig {
            max_retries: 3,
            backoff_initial_ms: 500,
            backoff_max_ms: 500,
            backoff_jitter: 0.25,
            max_retry_after_ms: 1000,
            ..Default::default()
        };
        let base = Some(Duration::from_millis(500));
        let err = Error::Transport;
        assert_eq!(
            adjust_delay_with(&config, &err, base, || 0.0),
            Some(Duration::from_millis(500))
        );
        assert_eq!(
            adjust_delay_with(&config, &err, base, || 1.0),
            Some(Duration::from_millis(375))
        );
        for _ in 0..100 {
            let d = adjust_delay(&config, &err, base).unwrap();
            assert!(d >= Duration::from_millis(375));
            assert!(d <= Duration::from_millis(500));
        }

        // retry_after respects max_retry_after_ms and max_retries cap.
        let ra_ok = Error::Upstream {
            status: 429,
            message: String::new(),
            retry_after: Some(Duration::from_millis(800)),
        };
        assert_eq!(
            adjust_delay(&config, &ra_ok, base),
            Some(Duration::from_millis(800))
        );
        assert_eq!(adjust_delay(&config, &ra_ok, None), None);

        let ra_too_big = Error::Upstream {
            status: 429,
            message: String::new(),
            retry_after: Some(Duration::from_millis(2000)),
        };
        let d = adjust_delay(&config, &ra_too_big, base).unwrap();
        assert!(d <= Duration::from_millis(500));
    }
}
