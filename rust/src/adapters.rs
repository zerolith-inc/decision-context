use crate::*;
use serde_json::{Value, json};
use std::sync::Arc;
#[derive(Clone, Debug)]
pub struct ModelInput {
    pub state: String,
    pub questions: Questions,
    pub model: Option<String>,
}
pub struct ModelOutput {
    pub model: String,
    pub calibrated: bool,
    pub answers: Map<RawAnswer>,
    pub usage: Option<Value>,
}
impl ModelOutput {
    pub fn new(model: impl Into<String>, calibrated: bool, answers: Map<RawAnswer>) -> Self {
        Self {
            model: model.into(),
            calibrated,
            answers,
            usage: None,
        }
    }
}
pub trait ModelAdapter: Send + Sync {
    fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput>;
}
struct Custom<F>(F);
impl<F, Fut> ModelAdapter for Custom<F>
where
    F: Fn(ModelInput) -> Fut + Send + Sync,
    Fut: Future<Output = Result<ModelOutput, Error>> + Send + 'static,
{
    fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput> {
        Box::pin(async move {
            let input = input.prepare()?;
            let config = AdapterConfig::default();
            let mut attempt = 0;
            loop {
                match (self.0)(input.clone()).await {
                    Err(e) if attempt < config.max_retries && e.retryable() => {
                        tokio::time::sleep(config.backoff(attempt)).await;
                        attempt += 1;
                    }
                    result => {
                        let output = result?;
                        for (name, q) in &input.questions {
                            let answer = output.answers.get(name).ok_or(Error::Protocol)?;
                            validate_answer(answer, q)?;
                        }
                        return Ok(output);
                    }
                }
            }
        })
    }
}
pub fn define_adapter<F, Fut>(f: F) -> Arc<dyn ModelAdapter>
where
    F: Fn(ModelInput) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<ModelOutput, Error>> + Send + 'static,
{
    Arc::new(Custom(f))
}
use reqwest::header::HeaderMap;
use std::{
    env,
    hash::{BuildHasher, RandomState},
    time::{Duration, SystemTime},
};
#[derive(Clone)]
pub struct AdapterConfig {
    pub base_url: Option<String>,
    pub api_key: Option<String>,
    pub account_id: Option<String>,
    pub model: Option<String>,
    pub timeout_ms: Option<u64>,
    pub max_retries: u32,
    pub backoff_initial_ms: u64,
    pub backoff_max_ms: u64,
    pub backoff_jitter: f64,
    pub max_retry_after_ms: u64,
    pub json_object: bool,
}
impl Default for AdapterConfig {
    fn default() -> Self {
        Self {
            base_url: None,
            api_key: None,
            account_id: None,
            model: None,
            timeout_ms: None,
            max_retries: 2,
            backoff_initial_ms: 500,
            backoff_max_ms: 5000,
            backoff_jitter: 0.25,
            max_retry_after_ms: 60000,
            json_object: false,
        }
    }
}
struct Gateway {
    config: AdapterConfig,
    client: reqwest::Client,
    cloud: bool,
    compat: bool,
}
macro_rules! gateway {
    ($name:ident,$base:literal,$model:literal,$key:literal,$kind:literal) => {
        pub struct $name(Gateway);
        impl $name {
            pub fn new(mut c: AdapterConfig) -> Self {
                let cloud = $kind == "cloudflare";
                let compat = $kind == "openai";
                let direct = $kind == "typesafe";
                let var = |key| env::var(key).ok().filter(|s| !s.is_empty());
                if direct {
                    c.base_url = c.base_url.or_else(|| var("TYPESAFE_BASE_URL"));
                    c.model = c.model.or_else(|| var("TYPESAFE_DEFAULT_MODEL"))
                }
                if compat {
                    c.base_url = c.base_url.or_else(|| var("OPENAI_BASE_URL"))
                }
                if cloud {
                    c.account_id = c.account_id.or_else(|| var("CLOUDFLARE_ACCOUNT_ID"))
                }
                c.api_key = c.api_key.or_else(|| var($key));
                if $kind == "vercel" {
                    c.api_key = c.api_key.or_else(|| var("VERCEL_AI_GATEWAY_API_KEY"))
                }
                c.base_url.get_or_insert_with(|| $base.into());
                c.model.get_or_insert_with(|| $model.into());
                Self(Gateway {
                    client: reqwest::Client::new(),
                    config: c,
                    cloud,
                    compat,
                })
            }
        }
        impl ModelAdapter for $name {
            fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput> {
                Box::pin(self.0.run(input))
            }
        }
    };
}
gateway!(
    TypeSafeAdapter,
    "https://api.typesafe.ai",
    "jev-latest",
    "TYPESAFE_API_KEY",
    "typesafe"
);
gateway!(
    CloudflareAdapter,
    "https://api.cloudflare.com/client/v4",
    "@cf/typesafe/jev",
    "CLOUDFLARE_API_TOKEN",
    "cloudflare"
);
gateway!(
    VercelAdapter,
    "https://ai-gateway.vercel.sh/typesafe",
    "jev-latest",
    "AI_GATEWAY_API_KEY",
    "vercel"
);
gateway!(
    OpenRouterAdapter,
    "https://openrouter.ai/api",
    "typesafe/jev-latest",
    "OPENROUTER_API_KEY",
    "openrouter"
);
gateway!(
    OrcaRouterAdapter,
    "https://api.orcarouter.ai",
    "typesafe/jev-latest",
    "ORCAROUTER_API_KEY",
    "orcarouter"
);
gateway!(
    OpenAICompatAdapter,
    "https://api.openai.com/v1",
    "gpt-4o-mini",
    "OPENAI_API_KEY",
    "openai"
);

fn sanitize(s: &str) -> String {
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
impl ModelInput {
    fn prepare(mut self) -> Result<Self, Error> {
        validate_questions(&self.questions)?;
        self.state = sanitize(&self.state);
        for q in self.questions.values_mut() {
            *q = q.wire();
            let clean = |s: &mut String| *s = sanitize(s);
            if let Some(text) = &mut q.instructions {
                clean(text);
            }
            match &mut q.kind {
                Kind::Noul { criteria: Some(c) } | Kind::Choice { criteria: c } => {
                    c.values_mut().flatten().for_each(clean)
                }
                Kind::Score { criteria } => criteria.iter_mut().for_each(clean),
                _ => {}
            }
        }
        Ok(self)
    }
}
impl Error {
    fn retryable(&self) -> bool {
        matches!(
            self,
            Self::Timeout | Self::Transport | Self::Status(408 | 429 | 500..=599)
        )
    }
}
impl AdapterConfig {
    fn backoff(&self, attempt: u32) -> Duration {
        let backoff = self
            .backoff_initial_ms
            .saturating_mul(1u64.checked_shl(attempt).unwrap_or(u64::MAX))
            .min(self.backoff_max_ms);
        let rand = RandomState::new().hash_one(attempt) as f64 / u64::MAX as f64;
        Duration::from_millis((backoff as f64 * (1. - rand * self.backoff_jitter)).round() as u64)
    }
}
fn object(properties: Value) -> Value {
    json!({"type":"object","properties":properties,"required":properties.as_object().unwrap().keys().collect::<Vec<_>>(),"additionalProperties":false})
}
fn schema(q: &Questions) -> Value {
    let mut props = json!({});
    for (k, v) in q {
        let number = json!({"type":"number"});
        let answer = match &v.kind {
            Kind::Noul { .. } => object(json!({"noul":number})),
            kind => {
                let mut probabilities = json!({});
                let mut fields = json!({"confidence":number});
                if let Kind::Choice { criteria } = kind {
                    for label in criteria.keys() {
                        probabilities[label] = number.clone()
                    }
                    fields["choice"] =
                        json!({"type":"string","enum":criteria.keys().collect::<Vec<_>>()})
                } else if let Kind::Score { criteria } = kind {
                    for i in 0..criteria.len() {
                        probabilities[i.to_string()] = number.clone()
                    }
                    fields["score"] = number
                }
                fields["probabilities"] = object(probabilities);
                object(fields)
            }
        };
        props[k] = json!({"anyOf":[answer,object(json!({"refusal":{"type":"string"}}))]});
    }
    object(json!({"answers":object(props)}))
}
fn retry_after(h: &HeaderMap, max: u64) -> Option<Duration> {
    let bounded = |ms: f64| {
        if (0.0..=max as f64).contains(&ms) {
            Some(Duration::from_millis(ms.round() as u64))
        } else {
            None
        }
    };
    if let Some(d) = h
        .get("retry-after-ms")
        .and_then(|v| v.to_str().ok()?.parse().ok())
        .and_then(bounded)
    {
        return Some(d);
    }
    let raw = h.get("retry-after")?.to_str().ok()?;
    if let Ok(n) = raw.parse::<f64>() {
        return bounded(n * 1000.);
    }
    let d = httpdate::parse_http_date(raw)
        .ok()?
        .duration_since(SystemTime::now())
        .ok()?;
    (d <= Duration::from_millis(max)).then_some(d)
}
impl Gateway {
    async fn post(&self, url: &str, body: &Value) -> Result<Value, Error> {
        let c = &self.config;
        let timeout =
            Duration::from_millis(
                c.timeout_ms
                    .unwrap_or(if self.compat { 30000 } else { 10000 }),
            );
        let mut attempt = 0;
        loop {
            let mut req = self.client.post(url).timeout(timeout).json(body);
            if let Some(key) = &c.api_key
                && !key.is_empty()
            {
                req = req.bearer_auth(key)
            }
            let mut delay = None;
            let result = match req.send().await {
                Err(e) if e.is_builder() => return Err(Error::Transport),
                Err(e) => Err(e.into()),
                Ok(r) if r.status().is_success() => match r.bytes().await {
                    Ok(b) => return serde_json::from_slice(&b).map_err(|_| Error::Protocol),
                    Err(e) => Err(e.into()),
                },
                Ok(r) => {
                    let status = r.status().as_u16();
                    if !Error::Status(status).retryable() {
                        return Err(Error::Status(status));
                    }
                    delay = retry_after(r.headers(), c.max_retry_after_ms);
                    Err(Error::Status(status))
                }
            };
            if attempt >= c.max_retries {
                return result;
            }
            tokio::time::sleep(delay.unwrap_or_else(|| c.backoff(attempt))).await;
            attempt += 1;
        }
    }
    async fn run(&self, input: ModelInput) -> Result<ModelOutput, Error> {
        let input = input.prepare()?;
        let c = &self.config;
        let base = c.base_url.as_ref().unwrap().trim_end_matches('/');
        let model = input.model.or_else(|| c.model.clone()).unwrap();
        let suffix = if self.compat {
            "/chat/completions"
        } else {
            "/v1/systemone"
        };
        let url = if self.cloud {
            format!(
                "{base}/accounts/{}/ai/run/{model}",
                c.account_id
                    .as_deref()
                    .ok_or(Error::Invalid("missing_account_id"))?
            )
        } else if base.ends_with(suffix) {
            base.into()
        } else {
            format!("{base}{suffix}")
        };
        let mut body = json!({"state":input.state,"questions":input.questions});
        if self.compat {
            let format = if c.json_object {
                json!({"type":"json_object"})
            } else {
                json!({"type":"json_schema","json_schema":{"name":"decisions","strict":true,"schema":schema(&input.questions)}})
            };
            body = json!({"model":model,"messages":[{"role":"system","content":"Evaluate each question against the supplied state. Return JSON with answers keyed by question name. Use noul (probability), choice or score (zero-based), with probabilities and confidence for choice and score. Use refusal for insufficient evidence."},{"role":"user","content":body.to_string()}],"temperature":0,"response_format":format});
        } else if !self.cloud {
            body["model"] = json!(model)
        }
        let mut v = self.post(&url, &body).await?;
        if self.cloud && v.get("success").is_some() {
            if v["success"] != true {
                return Err(Error::Protocol);
            }
            v = v["result"].take()
        }
        let model = v["model"].as_str().map(String::from).unwrap_or(model);
        let usage = v.get("usage").cloned();
        if self.compat {
            let first = &v["choices"][0];
            let msg = &first["message"];
            if first["finish_reason"] == "content_filter" || refused(msg) {
                let reason = msg["refusal"].as_str().unwrap_or("content_filter");
                return Ok(ModelOutput {
                    model,
                    calibrated: false,
                    usage,
                    answers: input
                        .questions
                        .keys()
                        .map(|k| {
                            (
                                k.clone(),
                                RawAnswer::Refusal {
                                    reason: Some(reason.into()),
                                },
                            )
                        })
                        .collect(),
                });
            }
            let text = msg["content"].as_str().ok_or(Error::Protocol)?.trim();
            let text =
                if let Some(inner) = text.strip_prefix("```").and_then(|s| s.strip_suffix("```")) {
                    if inner
                        .get(..4)
                        .is_some_and(|s| s.eq_ignore_ascii_case("json"))
                    {
                        &inner[4..]
                    } else {
                        inner
                    }
                } else {
                    text
                };
            v = serde_json::from_str(text).map_err(|_| Error::Protocol)?;
        }
        let data = v.get("answers").unwrap_or(&v);
        let answers = input
            .questions
            .iter()
            .map(|(k, q)| {
                Ok((
                    k.clone(),
                    normalize(data.get(k).ok_or(Error::Protocol)?, q)?,
                ))
            })
            .collect::<Result<_, Error>>()?;
        Ok(ModelOutput {
            model,
            calibrated: !self.compat,
            answers,
            usage,
        })
    }
}
fn refused(v: &Value) -> bool {
    v["type"] == "refusal"
        || v["refusal"] == true
        || v["refusal"].as_str().is_some_and(|s| !s.is_empty())
}
fn normalize(v: &Value, q: &Question) -> Result<RawAnswer, Error> {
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
            noul: v["noul"].as_f64().ok_or(Error::Protocol)?.clamp(0., 1.),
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
        probabilities.values().copied().fold(0., f64::max)
    } else {
        v["confidence"].as_f64().ok_or(Error::Protocol)?
    };
    let answer = if matches!(q.kind, Kind::Choice { .. }) {
        RawAnswer::Choice {
            choice: v["choice"].as_str().ok_or(Error::Protocol)?.into(),
            probabilities,
            confidence,
        }
    } else {
        let Kind::Score { criteria } = &q.kind else {
            return Err(Error::Protocol);
        };
        // Numeric labels can overlap indexes. Interpret the entire map in one namespace.
        let probabilities = if probabilities.keys().all(|k| score_index(k, criteria.len())) {
            probabilities
        } else {
            probabilities
                .into_iter()
                .map(|(label, p)| {
                    let index = criteria
                        .iter()
                        .position(|v| v == &label)
                        .ok_or(Error::Protocol)?;
                    Ok((index.to_string(), p))
                })
                .collect::<Result<_, Error>>()?
        };
        RawAnswer::Score {
            score: v["score"].as_f64().ok_or(Error::Protocol)?,
            probabilities,
            confidence,
        }
    };
    validate_answer(&answer, q)?;
    Ok(answer)
}

fn score_index(key: &str, levels: usize) -> bool {
    matches!(key.as_bytes(), [b'0'..=b'9']) && usize::from(key.as_bytes()[0] - b'0') < levels
}

fn validate_answer(answer: &RawAnswer, q: &Question) -> Result<(), Error> {
    match (answer, &q.kind) {
        (RawAnswer::Refusal { .. }, _) => Ok(()),
        (RawAnswer::Noul { noul }, Kind::Noul { .. }) if (0.0..=1.0).contains(noul) => Ok(()),
        (
            RawAnswer::Choice {
                choice,
                probabilities,
                confidence,
            },
            Kind::Choice { criteria },
        ) if criteria.contains_key(choice)
            && !probabilities.is_empty()
            && (0.0..=1.0).contains(confidence)
            && probabilities
                .iter()
                .all(|(k, p)| criteria.contains_key(k) && (0.0..=1.0).contains(p)) =>
        {
            Ok(())
        }
        (
            RawAnswer::Score {
                score,
                probabilities,
                confidence,
            },
            Kind::Score { criteria },
        ) if (0.0..=(criteria.len() - 1) as f64).contains(score)
            && (0.0..=1.0).contains(confidence)
            && !probabilities.is_empty()
            && probabilities
                .iter()
                .all(|(k, p)| score_index(k, criteria.len()) && (0.0..=1.0).contains(p)) =>
        {
            Ok(())
        }
        _ => Err(Error::Protocol),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    #[test]
    fn retry_precedence() {
        let mut h = HeaderMap::new();
        h.insert("retry-after", "3".parse().unwrap());
        h.insert("retry-after-ms", "250".parse().unwrap());
        assert_eq!(retry_after(&h, 60000), Some(Duration::from_millis(250)));
        h.insert("retry-after-ms", "60001".parse().unwrap());
        assert_eq!(retry_after(&h, 60000), Some(Duration::from_secs(3)));
        h.insert(
            "retry-after",
            httpdate::fmt_http_date(SystemTime::now() + Duration::from_secs(20))
                .parse()
                .unwrap(),
        );
        assert!(retry_after(&h, 60000).is_some());
    }
    #[test]
    fn labels_and_confidence() {
        let q = Question::score(vec!["Low".into(), "High".into()]);
        let a = normalize(&json!({"score":0.8,"scores":{"Low":0.2,"High":0.8}}), &q).unwrap();
        assert_eq!(
            json!(a),
            json!({"type":"score","score":0.8,"probabilities":{"0":0.2,"1":0.8},"confidence":0.8})
        );
        let q = Question::choice([("a".into(), None), ("b".into(), None)].into());
        let a = normalize(&json!({"choice":"a","scores":{"a":0.6,"b":0.4}}), &q).unwrap();
        assert_eq!(json!(a)["confidence"], 0.6);
        assert!(matches!(
            normalize(&json!({"refusal":true}), &q),
            Ok(RawAnswer::Refusal { .. })
        ));
    }
    #[test]
    fn numeric_labels_and_indexes() {
        let q = Question::score(vec!["1".into(), "2".into()]);
        for probabilities in [json!({"0":0.9,"1":0.1}), json!({"1":0.9,"2":0.1})] {
            let answer = normalize(&json!({"score":0,"probabilities":probabilities}), &q).unwrap();
            assert_eq!(json!(answer)["probabilities"], json!({"0":0.9,"1":0.1}));
        }
        for p in [json!({"0":0.9,"2":0.1}), json!({"01":1})] {
            assert!(matches!(
                normalize(&json!({"score":0,"probabilities":p}), &q),
                Err(Error::Protocol)
            ));
        }
    }
    #[test]
    fn undeclared_choices() {
        let q = Question::choice([("a".into(), None), ("b".into(), None)].into());
        for answer in [
            json!({"choice":"a","scores":{"a":1},"confidence":1.01}),
            json!({"choice":"a","scores":{"a":-0.01}}),
            json!({"choice":"x","scores":{"a":1}}),
            json!({"choice":"a","scores":{"x":1}}),
        ] {
            assert!(matches!(normalize(&answer, &q), Err(Error::Protocol)));
        }
    }
}
