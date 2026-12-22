use serde::{Deserialize, Serialize};
use serde_json::Value;
use std::{collections::BTreeMap, pin::Pin};
pub type Map<T> = BTreeMap<String, T>;
pub type Questions = Map<Question>;
pub type Task<'a, T> = Pin<Box<dyn Future<Output = Result<T, Error>> + Send + 'a>>;
#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error("{0}")]
    Invalid(&'static str),
    #[error("invalid model response")]
    Protocol,
    #[error("operation timed out")]
    Timeout,
    #[error("required provider failed: {0}")]
    Required(String),
    #[error("upstream HTTP status {0}")]
    Status(u16),
    #[error("transport error")]
    Transport,
    #[error("provider error: {0}")]
    Provider(String),
}
impl Error {
    pub fn code(&self) -> &str {
        match self {
            Self::Invalid(s) => s,
            Self::Timeout => "timeout",
            Self::Required(_) => "required_provider_failed",
            Self::Protocol => "adapter_protocol_error",
            _ => "upstream_error",
        }
    }
}
impl From<reqwest::Error> for Error {
    fn from(e: reqwest::Error) -> Self {
        if e.is_timeout() {
            Self::Timeout
        } else {
            Self::Transport
        }
    }
}
#[derive(Debug, Clone, Copy, Serialize, Deserialize)]
pub struct Thresholds {
    pub accept: f64,
    pub reject: f64,
}
impl Default for Thresholds {
    fn default() -> Self {
        Self {
            accept: 0.8,
            reject: 0.2,
        }
    }
}
#[derive(Debug, Clone, Copy, Default, Serialize, Deserialize)]
pub struct Override {
    pub accept: Option<f64>,
    pub reject: Option<f64>,
}
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Question {
    #[serde(flatten)]
    pub kind: Kind,
    pub instructions: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub thresholds: Option<Override>,
}
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "lowercase")]
pub enum Kind {
    Noul {
        #[serde(default, deserialize_with = "deserialize_noul_criteria")]
        criteria: Option<Map<Option<String>>>,
    },
    Choice {
        criteria: Map<Option<String>>,
    },
    Score {
        criteria: Vec<String>,
    },
}
fn valid_noul_keys(criteria: &Map<Option<String>>) -> bool {
    criteria
        .keys()
        .all(|k| matches!(k.as_str(), "true" | "false"))
}
fn deserialize_noul_criteria<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Option<Map<Option<String>>>, D::Error> {
    let criteria = Option::deserialize(d)?;
    if !criteria.as_ref().is_none_or(valid_noul_keys) {
        return Err(serde::de::Error::custom("invalid noul criterion"));
    }
    Ok(criteria)
}
pub(crate) fn validate_questions(questions: &Questions) -> Result<(), Error> {
    if !(1..=100).contains(&questions.len()) || questions.contains_key("") {
        return Err(Error::Invalid("invalid_questions"));
    }
    questions.values().try_for_each(Question::validate)
}
impl Question {
    pub fn noul(text: impl Into<String>) -> Self {
        Self {
            kind: Kind::Noul { criteria: None },
            instructions: Some(text.into()),
            thresholds: None,
        }
    }
    pub fn choice(criteria: Map<Option<String>>) -> Self {
        Self {
            kind: Kind::Choice { criteria },
            instructions: None,
            thresholds: None,
        }
    }
    pub fn score(levels: Vec<String>) -> Self {
        Self {
            kind: Kind::Score { criteria: levels },
            instructions: None,
            thresholds: None,
        }
    }
    pub fn validate(&self) -> Result<(), Error> {
        let present = |s: &String| !s.trim().is_empty();
        let ok = match &self.kind {
            Kind::Noul { criteria } => {
                criteria.as_ref().is_none_or(valid_noul_keys)
                    && (self.instructions.as_ref().is_some_and(present)
                        || criteria
                            .as_ref()
                            .is_some_and(|c| c.values().flatten().any(present)))
            }
            Kind::Choice { criteria } => {
                (2..=255).contains(&criteria.len()) && !criteria.contains_key("")
            }
            Kind::Score { criteria } => {
                (2..=10).contains(&criteria.len()) && criteria.iter().all(present)
            }
        };
        if ok {
            Ok(())
        } else {
            Err(Error::Invalid("invalid_question"))
        }
    }
    pub(crate) fn wire(&self) -> Self {
        let mut q = self.clone();
        q.thresholds = None;
        match &mut q.kind {
            Kind::Noul { criteria } => {
                if let Some(c) = criteria {
                    if c.is_empty() {
                        *criteria = None
                    } else {
                        for k in ["true", "false"] {
                            c.entry(k.into()).or_default();
                        }
                    }
                }
            }
            Kind::Choice { criteria } => {
                for v in criteria.values_mut() {
                    if v.as_deref() == Some("") {
                        *v = None
                    }
                }
            }
            _ => {}
        }
        q
    }
}
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(tag = "type", rename_all = "lowercase")]
pub enum RawAnswer {
    Noul {
        noul: f64,
    },
    Choice {
        choice: String,
        probabilities: Map<f64>,
        confidence: f64,
    },
    Score {
        score: f64,
        probabilities: Map<f64>,
        confidence: f64,
    },
    Refusal {
        #[serde(skip_serializing_if = "Option::is_none")]
        reason: Option<String>,
    },
}
#[derive(Debug, Clone, Copy, Serialize, Deserialize, PartialEq, Eq, Ord, PartialOrd)]
#[serde(rename_all = "lowercase")]
pub enum DecisionStatus {
    Accepted,
    Rejected,
    Uncertain,
    Refusal,
}
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RoutedAnswer {
    pub status: DecisionStatus,
    pub thresholds: Thresholds,
    pub answer: RawAnswer,
}
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct ContextChunk {
    pub id: String,
    pub content: String,
    #[serde(default)]
    pub metadata: Map<String>,
    pub priority: Option<i32>,
}
impl ContextChunk {
    pub fn new(id: impl Into<String>, content: impl Into<String>) -> Self {
        Self {
            id: id.into(),
            content: content.into(),
            ..Self::default()
        }
    }
}
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct ProviderConfig {
    pub name: String,
    pub priority: i32,
    pub timeout_ms: u64,
    pub required: bool,
}
impl Default for ProviderConfig {
    fn default() -> Self {
        Self {
            name: String::new(),
            priority: 0,
            timeout_ms: 5000,
            required: false,
        }
    }
}
impl ProviderConfig {
    pub fn new(name: impl Into<String>) -> Self {
        Self {
            name: name.into(),
            ..Self::default()
        }
    }
}
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct ProviderStat {
    pub name: String,
    pub stage: u8,
    pub status: String,
    pub chunk_count: usize,
    pub latency_ms: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub error: Option<String>,
}
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct ProviderWarning {
    pub provider: String,
    pub stage: u8,
    pub code: String,
    pub message: String,
}
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct StateStats {
    pub char_count: usize,
    pub max_chars: usize,
    pub included_chunks: Vec<String>,
    pub truncated_chunks: Vec<String>,
    pub dropped_chunks: Vec<String>,
}
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct Metadata {
    pub input_hash: String,
    pub escalated: bool,
    pub latency_ms: u64,
    pub stage1_latency_ms: u64,
    pub stage2_latency_ms: Option<u64>,
    pub state_stats: StateStats,
    pub provider_stats: Vec<ProviderStat>,
    #[serde(default)]
    pub warnings: Vec<ProviderWarning>,
}
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct DecisionTrace {
    pub trace_version: String,
    pub timestamp: String,
    pub model: String,
    pub calibrated: bool,
    pub answers: Map<RawAnswer>,
    #[serde(flatten)]
    pub metadata: TraceMetadata,
    #[serde(skip_serializing_if = "Option::is_none")]
    pub state: Option<String>,
}
#[derive(Debug, Clone, Serialize, Deserialize)]
#[serde(rename_all = "camelCase")]
pub struct TraceMetadata {
    pub input_hash: String,
    pub escalated: bool,
    pub latency_ms: u64,
    pub stage1_latency_ms: u64,
    pub stage2_latency_ms: Option<u64>,
    pub state_stats: StateStats,
    pub provider_stats: Vec<ProviderStat>,
}
#[derive(Debug, Serialize)]
pub struct Decision {
    pub model: String,
    pub calibrated: bool,
    pub answers: Map<RoutedAnswer>,
    pub metadata: Metadata,
}
#[derive(Debug, Clone, Copy, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct StateBudget {
    pub max_chars: usize,
}
impl Default for StateBudget {
    fn default() -> Self {
        Self { max_chars: 24000 }
    }
}
#[derive(Debug, Clone, Default, Serialize, Deserialize)]
#[serde(default, rename_all = "camelCase")]
pub struct Request {
    pub questions: Questions,
    pub input: Value,
    pub model: Option<String>,
    #[serde(deserialize_with = "nullable_chunks")]
    pub chunks: Vec<ContextChunk>,
    pub thresholds: Option<Override>,
    #[serde(deserialize_with = "optional_budget")]
    pub state_budget: Option<StateBudget>,
}

fn nullable_chunks<'de, D: serde::Deserializer<'de>>(d: D) -> Result<Vec<ContextChunk>, D::Error> {
    Ok(Option::deserialize(d)?.unwrap_or_default())
}

fn optional_budget<'de, D: serde::Deserializer<'de>>(
    d: D,
) -> Result<Option<StateBudget>, D::Error> {
    let mut fields = Option::<Map<Value>>::deserialize(d)?.unwrap_or_default();
    fields
        .remove("maxChars")
        .map(|v| {
            serde_json::from_value(v)
                .map(|max_chars| StateBudget { max_chars })
                .map_err(serde::de::Error::custom)
        })
        .transpose()
}
