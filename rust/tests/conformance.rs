use decision_context::*;
use serde_json::{Value, from_value, json};
use std::sync::{Arc, Mutex};
fn fixture(name: &str) -> Value {
    serde_json::from_str(
        &std::fs::read_to_string(format!("../spec/conformance/{name}.json")).unwrap(),
    )
    .unwrap()
}
fn check(c: &Value, result: Result<Value, Error>) {
    if c["expectedError"].is_string() {
        assert_eq!(result.unwrap_err().code(), c["expectedError"])
    } else {
        assert_eq!(result.unwrap(), c["expected"], "{}", c["name"])
    }
}
#[test]
fn packing() {
    for c in fixture("state_packing")["cases"].as_array().unwrap() {
        check(
            c,
            pack(
                &from_value::<Vec<Source>>(c["providers"].clone()).unwrap(),
                from_value(c["maxChars"].clone()).unwrap(),
            )
            .map(|(state, s)| {
                let mut v = json!(s);
                v.as_object_mut().unwrap().remove("maxChars");
                v["state"] = json!(state);
                v
            }),
        )
    }
}
#[test]
fn routing() {
    for c in fixture("routing")["cases"].as_array().unwrap() {
        check(
            c,
            route(
                &from_value(c["questions"].clone()).unwrap(),
                from_value(c["rawAnswers"].clone()).unwrap(),
                from_value(c["defaultThresholds"].clone()).unwrap(),
                from_value(c["requestThresholds"].clone()).unwrap(),
            )
            .map(|r| json!(r)),
        )
    }
}
#[test]
fn offline() {
    let f = fixture("replay");
    for c in f["hashCases"].as_array().unwrap() {
        assert_eq!(
            compute_input_hash(
                c["state"].as_str().unwrap(),
                &from_value(c["questions"].clone()).unwrap()
            ),
            c["expectedInputHash"]
        )
    }
    for c in f["replayCases"].as_array().unwrap() {
        check(
            c,
            replay(
                &from_value::<Vec<DecisionTrace>>(c["traces"].clone()).unwrap(),
                from_value(c["thresholds"].clone()).unwrap(),
            )
            .map(|r| json!(r)),
        )
    }
}
fn providers(v: &Value) -> Vec<Arc<dyn Provider>> {
    v.as_array()
        .unwrap()
        .iter()
        .map(|p| {
            let p = p.clone();
            fn_provider(from_value(p.clone()).unwrap(), move |_| {
                let p = p.clone();
                async move {
                    match p["behavior"].as_str().unwrap() {
                        "timeout" => Err(Error::Timeout),
                        "error" => Err(Error::Protocol),
                        _ => Ok(from_value(p["chunks"].clone()).unwrap()),
                    }
                }
            })
        })
        .collect()
}
#[tokio::test]
async fn escalation() {
    for c in fixture("escalation")["cases"].as_array().unwrap() {
        let calls = Arc::new(Mutex::new(Vec::new()));
        let log = calls.clone();
        let data = c.clone();
        let mut e = DecisionEngine::new(define_adapter(move |req| {
            let mut l = log.lock().unwrap();
            l.push(req);
            let answers =
                from_value(data[format!("stage{}ModelAnswers", l.len())].clone()).unwrap();
            async move { Ok(ModelOutput::new("mock", true, answers)) }
        }));
        e.providers = providers(&c["stage1Providers"]);
        e.thresholds = from_value(c["defaultThresholds"].clone()).unwrap();
        e.escalation = EscalationConfig {
            escalate_providers: providers(&c["escalateProviders"]),
            escalate_on: from_value(c["escalateOn"].clone()).unwrap(),
            re_evaluate: from_value(c["reEvaluate"].clone()).unwrap(),
        };
        let result = e
            .decide(
                from_value(
                    json!({"questions":c["questions"],"stateBudget":{"maxChars":c["maxChars"]}}),
                )
                .unwrap(),
            )
            .await;
        check(c,result.map(|r|{let l=calls.lock().unwrap();assert_eq!(l.len(),1+r.metadata.escalated as usize);
json!({"answers":r.answers,"escalated":r.metadata.escalated,"stage1State":l[0].state,"stage2State":l.get(1).map(|q|&q.state),"stage2EvaluatedQuestions":l.get(1).map(|q|q.questions.keys().collect::<Vec<_>>()).unwrap_or_default(),"stateStats":r.metadata.state_stats,"warningProviders":r.metadata.warnings.iter().map(|w|&w.provider).collect::<Vec<_>>()})}))
    }
}
