use crate::{
    Error, Kind, Map, ModelInput, ModelOutput, Question, RawAnswer, Usage, validate_questions,
};
use serde_json::Value;

pub(crate) fn sanitize(s: &str) -> String {
    s.chars()
        .map(|c| {
            if (c.is_control() && !matches!(c, '\n' | '\t' | '\r'))
                || matches!(c, '\u{fdd0}'..='\u{fdef}' | '\u{fffe}' | '\u{ffff}')
            {
                ' '
            } else {
                c
            }
        })
        .collect()
}

pub(crate) fn prepare_input(mut input: ModelInput) -> Result<ModelInput, Error> {
    validate_questions(&input.questions)?;
    input.state = sanitize(&input.state);
    for q in input.questions.values_mut() {
        *q = q.wire();
        let clean = |s: &mut String| *s = sanitize(s);
        if let Some(text) = &mut q.instructions {
            clean(text);
        }
        match &mut q.kind {
            Kind::Noul { criteria: Some(c) } | Kind::Choice { criteria: c } => {
                c.values_mut().flatten().for_each(clean);
            }
            Kind::Score { criteria } => criteria.iter_mut().for_each(clean),
            Kind::Noul { criteria: None } => {}
        }
    }
    Ok(input)
}

pub(crate) fn normalize_usage(value: Option<&Value>) -> Option<Usage> {
    let obj = value?.as_object()?;
    let pick = |keys: &[&str]| {
        keys.iter()
            .find_map(|k| obj.get(*k).and_then(Value::as_u64))
    };
    let usage = Usage {
        input_tokens: pick(&["inputTokens", "input_tokens", "prompt_tokens"]),
        output_tokens: pick(&["outputTokens", "output_tokens", "completion_tokens"]),
    };
    if usage.input_tokens.is_none() && usage.output_tokens.is_none() {
        None
    } else {
        Some(usage)
    }
}

pub(crate) fn normalize_response(
    v: &Value,
    input: &ModelInput,
    default_model: &str,
    calibrated: bool,
) -> Result<ModelOutput, Error> {
    let model = v["model"]
        .as_str()
        .map(String::from)
        .unwrap_or_else(|| default_model.to_owned());
    let usage = normalize_usage(v.get("usage"));
    let data = v.get("answers").unwrap_or(v);
    let answers = input
        .questions
        .iter()
        .map(|(name, question)| {
            let raw = data.get(name).ok_or(Error::Protocol)?;
            Ok((name.clone(), normalize_answer(raw, question)?))
        })
        .collect::<Result<Map<_>, Error>>()?;
    Ok(ModelOutput {
        model,
        calibrated,
        answers,
        usage,
    })
}

fn refused(v: &Value) -> bool {
    v["type"] == "refusal"
        || v["refusal"] == true
        || v["refusal"].as_str().is_some_and(|s| !s.is_empty())
}

pub(crate) fn normalize_answer(v: &Value, q: &Question) -> Result<RawAnswer, Error> {
    if refused(v) {
        return Ok(RawAnswer::Refusal {
            reason: v["reason"]
                .as_str()
                .or_else(|| v["refusal"].as_str())
                .map(String::from),
        });
    }
    if matches!(q.kind, Kind::Noul { .. }) {
        return Ok(RawAnswer::Noul {
            noul: v["noul"].as_f64().ok_or(Error::Protocol)?.clamp(0.0, 1.0),
        });
    }
    let probs = v["probabilities"]
        .as_object()
        .or_else(|| v["scores"].as_object())
        .ok_or(Error::Protocol)?;
    let probabilities: Map<f64> = probs
        .iter()
        .map(|(k, p)| Ok((k.clone(), p.as_f64().ok_or(Error::Protocol)?)))
        .collect::<Result<_, Error>>()?;
    let confidence = if v["confidence"].is_null() {
        probabilities
            .values()
            .copied()
            .fold(0.0, f64::max)
            .clamp(0.0, 1.0)
    } else {
        v["confidence"].as_f64().ok_or(Error::Protocol)?
    };
    let answer = match &q.kind {
        Kind::Choice { .. } => RawAnswer::Choice {
            choice: v["choice"].as_str().ok_or(Error::Protocol)?.into(),
            probabilities,
            confidence,
        },
        Kind::Score { criteria } => {
            // Numeric labels can overlap indexes; interpret the entire map in one namespace.
            let probabilities = if probabilities.keys().all(|k| score_index(k, criteria.len())) {
                probabilities
            } else {
                probabilities
                    .into_iter()
                    .map(|(label, p)| {
                        let idx = criteria
                            .iter()
                            .position(|c| c == &label)
                            .ok_or(Error::Protocol)?;
                        Ok((idx.to_string(), p))
                    })
                    .collect::<Result<_, Error>>()?
            };
            RawAnswer::Score {
                score: v["score"].as_f64().ok_or(Error::Protocol)?,
                probabilities,
                confidence,
            }
        }
        Kind::Noul { .. } => return Err(Error::Protocol),
    };
    validate_answer(&answer, q)?;
    Ok(answer)
}

fn score_index(key: &str, levels: usize) -> bool {
    matches!(key.as_bytes(), [b'0'..=b'9']) && usize::from(key.as_bytes()[0] - b'0') < levels
}

pub(crate) fn validate_answer(answer: &RawAnswer, q: &Question) -> Result<(), Error> {
    let ok = match (answer, &q.kind) {
        (RawAnswer::Refusal { .. }, _) => true,
        (RawAnswer::Noul { noul }, Kind::Noul { .. }) => (0.0..=1.0).contains(noul),
        (
            RawAnswer::Choice {
                choice,
                probabilities,
                confidence,
            },
            Kind::Choice { criteria },
        ) => {
            criteria.contains_key(choice)
                && !probabilities.is_empty()
                && (0.0..=1.0).contains(confidence)
                && probabilities
                    .iter()
                    .all(|(k, p)| criteria.contains_key(k) && (0.0..=1.0).contains(p))
        }
        (
            RawAnswer::Score {
                score,
                probabilities,
                confidence,
            },
            Kind::Score { criteria },
        ) => {
            (0.0..=(criteria.len() - 1) as f64).contains(score)
                && (0.0..=1.0).contains(confidence)
                && !probabilities.is_empty()
                && probabilities
                    .iter()
                    .all(|(k, p)| score_index(k, criteria.len()) && (0.0..=1.0).contains(p))
        }
        _ => false,
    };
    if ok { Ok(()) } else { Err(Error::Protocol) }
}
