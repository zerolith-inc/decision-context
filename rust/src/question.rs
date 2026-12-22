use crate::{Error, Map, Override};
use serde::{Deserialize, Serialize};

pub type Questions = Map<Question>;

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
                        *criteria = None;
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
                        *v = None;
                    }
                }
            }
            Kind::Score { .. } => {}
        }
        q
    }
}
