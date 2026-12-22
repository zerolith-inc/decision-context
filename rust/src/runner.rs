use crate::{Error, Metadata, Provider, ProviderStat, ProviderWarning, Source};
use serde_json::Value;
use std::{
    sync::Arc,
    time::{Duration, Instant},
};
use tokio::{task::JoinSet, time::timeout};

#[derive(Default)]
pub(crate) struct RunState {
    pub meta: Metadata,
    pub sources: Vec<Source>,
}

pub(crate) fn elapsed_ms(start: Instant) -> u64 {
    start.elapsed().as_millis() as u64
}

pub(crate) async fn collect(
    providers: &[Arc<dyn Provider>],
    input: &Value,
    stage: u8,
    meta: &mut Metadata,
    sources: &mut Vec<Source>,
) -> Result<(), Error> {
    let mut jobs = JoinSet::new();
    for (index, provider) in providers.iter().enumerate() {
        let provider = provider.clone();
        let input = input.clone();
        jobs.spawn(async move {
            let config = provider.config().clone();
            let start = Instant::now();
            let result = timeout(
                Duration::from_millis(config.timeout_ms),
                provider.fetch(input),
            )
            .await
            .unwrap_or(Err(Error::Timeout))
            .and_then(|chunks| {
                if chunks.iter().any(|c| c.id.trim().is_empty()) {
                    Err(Error::Provider("empty chunk id".into()))
                } else {
                    Ok(chunks)
                }
            });
            (index, config, result, elapsed_ms(start))
        });
    }

    let mut ordered = Vec::with_capacity(providers.len());
    while let Some(job) = jobs.join_next().await {
        let row = job.map_err(|_| Error::Provider("provider task failed".into()))?;
        if row.1.required
            && let Err(err) = &row.2
        {
            return Err(if matches!(err, Error::Timeout) {
                Error::Timeout
            } else {
                Error::Required(row.1.name)
            });
        }
        ordered.push(row);
    }

    ordered.sort_by_key(|row| row.0);
    for (_, config, result, latency_ms) in ordered {
        let mut stat = ProviderStat {
            name: config.name.clone(),
            stage,
            status: "ok".into(),
            chunk_count: 0,
            latency_ms,
            error: None,
        };
        match result {
            Ok(chunks) => {
                stat.chunk_count = chunks.len();
                sources.push(Source {
                    name: config.name,
                    priority: config.priority,
                    chunks,
                });
            }
            Err(err) => {
                let code = if matches!(err, Error::Timeout) {
                    "timeout"
                } else {
                    "error"
                };
                stat.status = code.into();
                stat.error = Some(err.to_string());
                meta.warnings.push(ProviderWarning {
                    provider: config.name,
                    stage,
                    code: code.into(),
                    message: err.to_string(),
                });
            }
        }
        meta.provider_stats.push(stat);
    }

    Ok(())
}
