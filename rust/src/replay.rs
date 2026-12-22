use crate::{
    DecisionStatus, DecisionTrace, Error, Map, Metadata, RoutedAnswer, Thresholds, TraceMetadata,
};
use serde::Serialize;
use std::collections::BTreeMap;

type Distribution<T> = BTreeMap<DecisionStatus, T>;

#[derive(Debug, Serialize)]
pub struct Summary {
    pub total: usize,
    pub counts: Distribution<usize>,
    pub rates: Distribution<f64>,
}

impl Default for Summary {
    fn default() -> Self {
        use DecisionStatus::*;
        let keys = [Accepted, Rejected, Uncertain, Refusal];
        Self {
            total: 0,
            counts: keys.map(|k| (k, 0)).into(),
            rates: keys.map(|k| (k, 0.0)).into(),
        }
    }
}

impl Summary {
    fn add(&mut self, status: DecisionStatus) {
        self.total += 1;
        *self.counts.entry(status).or_default() += 1;
        for (k, n) in &self.counts {
            self.rates.insert(*k, *n as f64 / self.total as f64);
        }
    }
}

#[derive(Debug, Serialize)]
#[serde(rename_all = "camelCase")]
pub struct ReplayReport {
    pub thresholds: Thresholds,
    pub total_traces: usize,
    pub uncalibrated_traces: usize,
    pub total_answers: usize,
    pub counts: Distribution<usize>,
    pub rates: Distribution<f64>,
    pub by_question: Map<Summary>,
}

pub fn replay(traces: &[DecisionTrace], thresholds: Thresholds) -> Result<ReplayReport, Error> {
    thresholds.validate()?;
    let mut all = Summary::default();
    let mut by_question = Map::<Summary>::new();
    for trace in traces {
        for (name, answer) in &trace.answers {
            let status = thresholds.status(answer);
            all.add(status);
            by_question.entry(name.clone()).or_default().add(status);
        }
    }
    Ok(ReplayReport {
        thresholds,
        total_traces: traces.len(),
        uncalibrated_traces: traces.iter().filter(|t| !t.calibrated).count(),
        total_answers: all.total,
        counts: all.counts,
        rates: all.rates,
        by_question,
    })
}

pub(crate) fn build_trace(
    model: &str,
    calibrated: bool,
    answers: &Map<RoutedAnswer>,
    meta: &Metadata,
    state: Option<String>,
) -> DecisionTrace {
    DecisionTrace {
        trace_version: "0.1".into(),
        timestamp: time::OffsetDateTime::now_utc()
            .format(&time::format_description::well_known::Rfc3339)
            .expect("RFC 3339 timestamp formatting"),
        model: model.to_owned(),
        calibrated,
        answers: answers
            .iter()
            .map(|(k, v)| (k.clone(), v.answer.clone()))
            .collect(),
        metadata: TraceMetadata {
            input_hash: meta.input_hash.clone(),
            escalated: meta.escalated,
            latency_ms: meta.latency_ms,
            stage1_latency_ms: meta.stage1_latency_ms,
            stage2_latency_ms: meta.stage2_latency_ms,
            state_stats: meta.state_stats.clone(),
            provider_stats: meta.provider_stats.clone(),
        },
        state,
    }
}
