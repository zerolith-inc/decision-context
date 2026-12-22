use crate::{
    Decision, DecisionStatus, DecisionTrace, Error, InlineProvider, Map, ModelAdapter, ModelInput,
    Provider, Questions, Request, RoutedAnswer, StateBudget, Thresholds, compute_input_hash, pack,
    replay::build_trace,
    route,
    runner::{RunState, collect, elapsed_ms},
    validate_questions,
};
use std::{sync::Arc, time::Instant};

#[derive(Debug, Clone, Copy, serde::Deserialize, PartialEq, Eq)]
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
    pub state_budget: StateBudget,
    pub thresholds: Thresholds,
    pub escalation: EscalationConfig,
    pub trace_sink: Option<Arc<dyn Fn(DecisionTrace) + Send + Sync>>,
    pub include_raw_state_in_trace: bool,
}

impl DecisionEngine {
    pub fn new(adapter: Arc<dyn ModelAdapter>) -> Self {
        Self {
            adapter,
            providers: vec![],
            state_budget: StateBudget::default(),
            thresholds: Thresholds::default(),
            escalation: EscalationConfig::default(),
            trace_sink: None,
            include_raw_state_in_trace: false,
        }
    }

    async fn run_stage(
        &self,
        providers: &[Arc<dyn Provider>],
        request: &Request,
        stage: u8,
        questions: &Questions,
        max_chars: usize,
        run: &mut RunState,
    ) -> Result<(String, String, bool, Map<RoutedAnswer>), Error> {
        collect(
            providers,
            &request.input,
            stage,
            &mut run.meta,
            &mut run.sources,
        )
        .await?;
        let (state, stats) = pack(&run.sources, max_chars)?;
        run.meta.state_stats = stats;
        let wire_questions = questions
            .iter()
            .map(|(k, q)| (k.clone(), q.wire()))
            .collect();
        let output = self
            .adapter
            .decide(ModelInput {
                state: state.clone(),
                questions: wire_questions,
                model: request.model.clone(),
            })
            .await?;
        let routed = route(
            questions,
            output.answers,
            self.thresholds,
            request.thresholds,
        )?;
        Ok((state, output.model, output.calibrated, routed))
    }

    fn validate_request(&self, r: &Request) -> Result<StateBudget, Error> {
        validate_questions(&r.questions)?;
        let budget = r.state_budget.unwrap_or(self.state_budget);
        if budget.max_chars == 0 {
            return Err(Error::Invalid("invalid_budget"));
        }
        if r.chunks.iter().any(|c| c.id.trim().is_empty()) {
            return Err(Error::Invalid("invalid_chunk"));
        }
        if self
            .providers
            .iter()
            .chain(&self.escalation.escalate_providers)
            .any(|p| p.config().name.trim().is_empty())
        {
            return Err(Error::Invalid("invalid_provider"));
        }
        for q in r.questions.values() {
            self.thresholds
                .resolve(r.thresholds)
                .resolve(q.thresholds)
                .validate()?;
        }
        Ok(budget)
    }

    pub async fn decide(&self, r: Request) -> Result<Decision, Error> {
        let start = Instant::now();
        let budget = self.validate_request(&r)?;
        let mut providers = self.providers.clone();
        if !r.chunks.is_empty() {
            let mut p = InlineProvider::new(r.chunks.clone());
            p.config.name = "request".into();
            providers.push(Arc::new(p));
        }
        let mut run = RunState::default();
        let esc = &self.escalation;

        let s1_start = Instant::now();
        let (mut state, mut model, mut calibrated, mut answers) = self
            .run_stage(&providers, &r, 1, &r.questions, budget.max_chars, &mut run)
            .await?;
        run.meta.stage1_latency_ms = elapsed_ms(s1_start);

        let unresolved: Questions = r
            .questions
            .iter()
            .filter(|(k, _)| esc.escalate_on.contains(&answers[*k].status))
            .map(|(k, q)| (k.clone(), q.clone()))
            .collect();

        if !esc.escalate_providers.is_empty() && !unresolved.is_empty() {
            let s2_start = Instant::now();
            let s2_questions = match esc.re_evaluate {
                ReEvaluate::All => &r.questions,
                ReEvaluate::Unresolved => &unresolved,
            };
            let full_reeval =
                esc.re_evaluate == ReEvaluate::All || s2_questions.len() == r.questions.len();
            let (s2_state, s2_model, s2_calibrated, s2_answers) = self
                .run_stage(
                    &esc.escalate_providers,
                    &r,
                    2,
                    s2_questions,
                    budget.max_chars,
                    &mut run,
                )
                .await?;
            calibrated = if full_reeval {
                s2_calibrated
            } else {
                calibrated && s2_calibrated
            };
            answers.extend(s2_answers);
            model = s2_model;
            state = s2_state;
            run.meta.escalated = true;
            run.meta.stage2_latency_ms = Some(elapsed_ms(s2_start));
        }

        let mut meta = run.meta;
        meta.input_hash = compute_input_hash(&state, &r.questions);
        meta.latency_ms = elapsed_ms(start);
        if let Some(sink) = &self.trace_sink {
            sink(build_trace(
                &model,
                calibrated,
                &answers,
                &meta,
                self.include_raw_state_in_trace.then_some(state),
            ));
        }
        Ok(Decision {
            model,
            calibrated,
            answers,
            metadata: meta,
        })
    }
}
