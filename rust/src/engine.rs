use crate::*;
use serde_json::Value;
use std::{
    sync::Arc,
    time::{Duration, Instant},
};
use tokio::{task::JoinSet, time::timeout};
#[derive(serde::Deserialize, PartialEq)]
#[serde(rename_all = "lowercase")]
pub enum ReEvaluate {
    All,
    Unresolved,
}
pub struct EscalationConfig {
    pub escalate_providers: Vec<Arc<dyn Provider>>,
    pub escalate_on: Vec<DecisionStatus>,
    pub re_evaluate: ReEvaluate,
}
impl Default for EscalationConfig {
    fn default() -> Self {
        Self {
            escalate_providers: vec![],
            escalate_on: vec![DecisionStatus::Uncertain, DecisionStatus::Refusal],
            re_evaluate: ReEvaluate::Unresolved,
        }
    }
}
pub struct DecisionEngine {
    pub adapter: Arc<dyn ModelAdapter>,
    pub providers: Vec<Arc<dyn Provider>>,
    pub thresholds: Thresholds,
    pub escalation: EscalationConfig,
    pub trace_sink: Option<Arc<dyn Fn(DecisionTrace) + Send + Sync>>,
    pub include_raw_state_in_trace: bool,
}
fn elapsed(t: Instant) -> u64 {
    t.elapsed().as_millis() as u64
}
async fn collect(
    providers: &[Arc<dyn Provider>],
    input: &Value,
    stage: u8,
    meta: &mut Metadata,
    sources: &mut Vec<Source>,
) -> Result<(), Error> {
    let mut jobs = JoinSet::new();
    for (i, p) in providers.iter().enumerate() {
        let p = p.clone();
        let input = input.clone();
        jobs.spawn(async move {
            let c = p.config().clone();
            let start = Instant::now();
            let result = timeout(Duration::from_millis(c.timeout_ms), p.fetch(input))
                .await
                .unwrap_or(Err(Error::Timeout))
                .and_then(|chunks| {
                    if chunks.iter().any(|x| x.id.trim().is_empty()) {
                        Err(Error::Provider("empty chunk id".into()))
                    } else {
                        Ok(chunks)
                    }
                });
            (i, c, result, elapsed(start))
        });
    }
    let mut ordered = Vec::new();
    while let Some(job) = jobs.join_next().await {
        let row = job.map_err(|_| Error::Provider("provider task failed".into()))?;
        if row.1.required
            && let Err(e) = &row.2
        {
            return Err(if matches!(e, Error::Timeout) {
                Error::Timeout
            } else {
                Error::Required(row.1.name)
            });
        }
        ordered.push(row)
    }
    ordered.sort_by_key(|row| row.0);
    for (_, c, result, latency_ms) in ordered {
        let mut stat = ProviderStat {
            name: c.name.clone(),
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
                    name: c.name,
                    priority: c.priority,
                    chunks,
                })
            }
            Err(e) => {
                stat.status = if matches!(e, Error::Timeout) {
                    "timeout"
                } else {
                    "error"
                }
                .into();
                stat.error = Some(e.to_string());
                meta.warnings.push(ProviderWarning {
                    provider: c.name,
                    stage,
                    code: stat.status.clone(),
                    message: e.to_string(),
                })
            }
        }
        meta.provider_stats.push(stat)
    }
    Ok(())
}
impl DecisionEngine {
    pub fn new(adapter: Arc<dyn ModelAdapter>) -> Self {
        Self {
            adapter,
            providers: vec![],
            thresholds: Default::default(),
            escalation: Default::default(),
            trace_sink: None,
            include_raw_state_in_trace: false,
        }
    }
    pub async fn decide(&self, r: Request) -> Result<Decision, Error> {
        let start = Instant::now();
        if !(1..=100).contains(&r.questions.len()) || r.questions.contains_key("") {
            return Err(Error::Invalid("invalid_questions"));
        }
        if r.state_budget.max_chars == 0 {
            return Err(Error::Invalid("invalid_budget"));
        }
        if r.chunks.iter().any(|c| c.id.trim().is_empty()) {
            return Err(Error::Invalid("invalid_chunk"));
        }
        let esc = &self.escalation;
        if self
            .providers
            .iter()
            .chain(&esc.escalate_providers)
            .any(|p| p.config().name.trim().is_empty())
        {
            return Err(Error::Invalid("invalid_provider"));
        }
        for q in r.questions.values() {
            q.validate()?;
            self.thresholds
                .resolve(r.thresholds)
                .resolve(q.thresholds)
                .validate()?;
        }
        let mut providers = self.providers.clone();
        if !r.chunks.is_empty() {
            let mut p = InlineProvider::new(r.chunks);
            p.config.name = "request".into();
            providers.push(Arc::new(p));
        }
        let mut meta = Metadata::default();
        let mut sources = vec![];
        let mut questions = r.questions.clone();
        let mut answers = Map::new();
        let mut calibrated = true;
        let (state, model) = loop {
            let t = Instant::now();
            collect(
                if meta.escalated {
                    &esc.escalate_providers
                } else {
                    &providers
                },
                &r.input,
                if meta.escalated { 2 } else { 1 },
                &mut meta,
                &mut sources,
            )
            .await?;
            let (state, stats) = pack(&sources, r.state_budget.max_chars)?;
            meta.state_stats = stats;
            let output = self
                .adapter
                .decide(ModelInput {
                    state: state.clone(),
                    questions: questions
                        .iter()
                        .map(|(k, q)| (k.clone(), q.wire()))
                        .collect(),
                    model: r.model.clone(),
                })
                .await?;
            calibrated &= output.calibrated;
            answers.extend(route(
                &questions,
                output.answers,
                self.thresholds,
                r.thresholds,
            )?);
            if meta.escalated {
                meta.stage2_latency_ms = Some(elapsed(t));
                break (state, output.model);
            }
            meta.stage1_latency_ms = elapsed(t);
            if esc.escalate_providers.is_empty()
                || !answers
                    .values()
                    .any(|a| esc.escalate_on.contains(&a.status))
            {
                break (state, output.model);
            }
            if esc.re_evaluate == ReEvaluate::Unresolved {
                questions.retain(|k, _| esc.escalate_on.contains(&answers[k].status))
            }
            meta.escalated = true;
        };
        meta.input_hash = compute_input_hash(&state, &r.questions);
        meta.latency_ms = elapsed(start);
        if let Some(sink) = &self.trace_sink {
            sink(DecisionTrace {
                trace_version: "0.1".into(),
                timestamp: time::OffsetDateTime::now_utc()
                    .format(&time::format_description::well_known::Rfc3339)
                    .unwrap(),
                model: model.clone(),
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
                state: self.include_raw_state_in_trace.then_some(state),
            })
        }
        Ok(Decision {
            model,
            calibrated,
            answers,
            metadata: meta,
        })
    }
}
