use crate::*;
use serde::Serialize;
use sha2::{Digest, Sha256};
use std::collections::BTreeMap;
pub fn compute_input_hash(state: &str, questions: &Questions) -> String {
    let qs: Map<_> = questions
        .iter()
        .map(|(k, q)| (k.clone(), q.wire()))
        .collect();
    let mut canonical = serde_json::json!({"questions": qs, "state":state});
    // Also canonicalize when another crate enables serde_json's preserve_order.
    canonical.sort_all_objects();
    let bytes = serde_json::to_vec(&canonical).unwrap();
    format!("{:x}", Sha256::digest(bytes))
}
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
    fn add(&mut self, s: DecisionStatus) {
        self.total += 1;
        *self.counts.entry(s).or_default() += 1;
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
        for (k, a) in &trace.answers {
            let s = thresholds.status(a);
            all.add(s);
            by_question.entry(k.clone()).or_default().add(s)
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
