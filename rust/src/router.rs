use crate::{Error, Map, Questions, RawAnswer, RoutedAnswer};
use serde::{Deserialize, Serialize};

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

#[derive(Debug, Clone, Copy, Serialize, Deserialize, PartialEq, Eq, Ord, PartialOrd)]
#[serde(rename_all = "lowercase")]
pub enum DecisionStatus {
    Accepted,
    Rejected,
    Uncertain,
    Refusal,
}

impl Thresholds {
    pub fn validate(self) -> Result<Self, Error> {
        if self.accept.is_finite()
            && self.reject.is_finite()
            && (0.0..=1.0).contains(&self.accept)
            && (0.0..=self.accept).contains(&self.reject)
        {
            Ok(self)
        } else {
            Err(Error::Invalid("invalid_thresholds"))
        }
    }

    pub fn resolve(self, o: Option<Override>) -> Self {
        let o = o.unwrap_or_default();
        Self {
            accept: o.accept.unwrap_or(self.accept),
            reject: o.reject.unwrap_or(self.reject),
        }
    }

    pub(crate) fn status(self, answer: &RawAnswer) -> DecisionStatus {
        let value = match answer {
            RawAnswer::Refusal { .. } => return DecisionStatus::Refusal,
            RawAnswer::Noul { noul } => *noul,
            RawAnswer::Choice { confidence, .. } | RawAnswer::Score { confidence, .. } => {
                *confidence
            }
        };
        if value >= self.accept {
            DecisionStatus::Accepted
        } else if value <= self.reject {
            DecisionStatus::Rejected
        } else {
            DecisionStatus::Uncertain
        }
    }
}

pub fn route(
    questions: &Questions,
    mut answers: Map<RawAnswer>,
    defaults: Thresholds,
    request: Option<Override>,
) -> Result<Map<RoutedAnswer>, Error> {
    questions
        .iter()
        .map(|(name, question)| {
            let thresholds = defaults
                .resolve(request)
                .resolve(question.thresholds)
                .validate()?;
            let answer = answers.remove(name).ok_or(Error::Protocol)?;
            Ok((
                name.clone(),
                RoutedAnswer {
                    status: thresholds.status(&answer),
                    thresholds,
                    answer,
                },
            ))
        })
        .collect()
}
