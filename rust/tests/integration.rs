use axum::{
    Json, Router,
    http::{HeaderMap, StatusCode, Uri},
    response::IntoResponse,
};
use decision_context::*;
use serde_json::{Value, from_value, json};
use std::{
    sync::{
        Arc, Mutex,
        atomic::{AtomicUsize, Ordering::SeqCst},
    },
    time::Duration,
};

async fn serve(router: Router) -> String {
    let socket = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = socket.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(socket, router).await.unwrap() });
    format!("http://{addr}")
}

fn request() -> Request {
    from_value(json!({
        "questions": {
            "q": {
                "type": "noul",
                "instructions": "test\u{1}",
                "thresholds": { "accept": 0.9 }
            }
        }
    }))
    .unwrap()
}

fn engine() -> DecisionEngine {
    DecisionEngine::new(define_adapter(|r| async move {
        assert!(r.questions["q"].thresholds.is_none());
        Ok(ModelOutput::new(
            "mock",
            true,
            [("q".into(), RawAnswer::Noul { noul: 0.85 })].into(),
        ))
    }))
}

fn input(questions: Questions) -> ModelInput {
    ModelInput {
        state: "a\0b".into(),
        questions,
        model: None,
    }
}

#[tokio::test]
async fn gateways_and_custom_client() {
    let calls = Arc::new(Mutex::new(vec![]));
    let log = calls.clone();
    let url = serve(Router::new().fallback(
        move |uri: Uri, headers: HeaderMap, Json(v): Json<Value>| {
            let log = log.clone();
            async move {
                let mut log = log.lock().unwrap();
                let auth = headers
                    .get("authorization")
                    .and_then(|h| h.to_str().ok())
                    .map(String::from);
                log.push((uri.path().to_owned(), auth, v));
                if log.len() == 1 {
                    return (
                        StatusCode::TOO_MANY_REQUESTS,
                        [("Retry-After", "0")],
                        "wait",
                    )
                        .into_response();
                }
                let a = json!({
                    "answers": { "q": { "noul": 1.1 } },
                    "usage": { "prompt_tokens": 12, "completion_tokens": 4 }
                });
                Json(if uri.path().contains("accounts") {
                    json!({ "success": true, "result": a })
                } else {
                    a
                })
                .into_response()
            }
        },
    ))
    .await;

    let shared_client = reqwest::Client::builder().build().unwrap();
    let cfg = AdapterConfig {
        base_url: Some(url.clone()),
        api_key: Some("key".into()),
        client: Some(shared_client.clone()),
        ..Default::default()
    };
    let cf_cfg = CloudflareConfig {
        adapter: cfg.clone(),
        account_id: Some("id".into()),
    };
    let adapters: Vec<Arc<dyn ModelAdapter>> = vec![
        Arc::new(TypeSafeAdapter::new(cfg.clone())),
        Arc::new(CloudflareAdapter::new(cf_cfg)),
        Arc::new(VercelAdapter::new(cfg.clone())),
        Arc::new(OpenRouterAdapter::new(cfg.clone())),
        Arc::new(OrcaRouterAdapter::new(cfg.clone())),
        Arc::new(SystemOneAdapter::new(AdapterConfig {
            base_url: Some(url),
            api_key: None,
            model: Some("test-model".into()),
            client: Some(shared_client),
            ..Default::default()
        })),
    ];
    for adapter in adapters {
        let out = adapter.decide(input(request().questions)).await.unwrap();
        assert!(out.calibrated);
        assert_eq!(
            out.usage,
            Some(Usage {
                input_tokens: Some(12),
                output_tokens: Some(4),
            })
        );
    }
    let l = calls.lock().unwrap();
    assert_eq!(l.len(), 7);
    assert_eq!(l[0].0, "/v1/systemone");
    assert_eq!(l[0].1.as_deref(), Some("Bearer key"));
    assert_eq!(l[0].2["questions"]["q"]["instructions"], "test ");
    assert!(l[0].2["questions"]["q"].get("thresholds").is_none());
    assert_eq!(l[2].0, "/accounts/id/ai/run/@cf/typesafe/jev");
    assert_eq!(l[6].1, None);
}

#[tokio::test]
async fn cloudflare_escaping_and_errors() {
    let seen_path = Arc::new(Mutex::new(String::new()));
    let path_log = seen_path.clone();
    let url = serve(Router::new().fallback(move |uri: Uri| {
        let path_log = path_log.clone();
        async move {
            *path_log.lock().unwrap() = uri.to_string();
            Json(json!({
                "success": false,
                "errors": [
                    { "message": "bad token" },
                    { "message": "quota exceeded" }
                ]
            }))
        }
    }))
    .await;

    let missing = CloudflareAdapter::new(CloudflareConfig {
        adapter: AdapterConfig {
            base_url: Some(url.clone()),
            ..Default::default()
        },
        account_id: Some("   ".into()),
    });
    assert!(matches!(
        missing.decide(input(request().questions)).await,
        Err(Error::Config("missing_account_id"))
    ));

    let adapter = CloudflareAdapter::new(CloudflareConfig {
        adapter: AdapterConfig {
            base_url: Some(url),
            api_key: None,
            ..Default::default()
        },
        account_id: Some("org/1?a#b".into()),
    });
    let err = adapter
        .decide(input(request().questions))
        .await
        .unwrap_err();
    match err {
        Error::Upstream {
            status,
            message,
            retry_after,
        } => {
            assert_eq!(status, 200);
            assert_eq!(message, "bad token; quota exceeded");
            assert_eq!(retry_after, None);
        }
        other => panic!("expected Error::Upstream, got {other:?}"),
    }
    assert_eq!(
        *seen_path.lock().unwrap(),
        "/accounts/org%2F1%3Fa%23b/ai/run/@cf/typesafe/jev"
    );
}

#[tokio::test]
async fn upstream_error_bodies_and_utf8_truncation() {
    let cases = [
        (
            400,
            json!({"error":{"message":"invalid field"}}).to_string(),
            "HTTP 400: invalid field",
        ),
        (
            401,
            json!({"errors":[{"message":"unauthorized key"}]}).to_string(),
            "HTTP 401: unauthorized key",
        ),
        (
            403,
            json!({"message":"forbidden"}).to_string(),
            "HTTP 403: forbidden",
        ),
        (
            422,
            json!({"detail":"bad schema"}).to_string(),
            "HTTP 422: bad schema",
        ),
        (
            404,
            "  plain failure  ".to_owned(),
            "HTTP 404: plain failure",
        ),
        (400, String::new(), "HTTP 400"),
    ];
    for (code, body, expected_display) in cases {
        let url = serve(Router::new().fallback(move || {
            let body = body.clone();
            async move { (StatusCode::from_u16(code).unwrap(), body) }
        }))
        .await;
        let adapter = SystemOneAdapter::new(AdapterConfig {
            base_url: Some(url),
            model: Some("test-model".into()),
            max_retries: 0,
            ..Default::default()
        });
        let err = adapter
            .decide(input(request().questions))
            .await
            .unwrap_err();
        assert_eq!(err.to_string(), expected_display);
    }

    // Multibyte UTF-8 truncation at 4096 bytes.
    let big_body = format!("{}é", "a".repeat(4095));
    let url = serve(Router::new().fallback(move || {
        let big_body = big_body.clone();
        async move { (StatusCode::BAD_REQUEST, big_body) }
    }))
    .await;
    let adapter = SystemOneAdapter::new(AdapterConfig {
        base_url: Some(url),
        model: Some("test-model".into()),
        max_retries: 0,
        ..Default::default()
    });
    let err = adapter
        .decide(input(request().questions))
        .await
        .unwrap_err();
    match err {
        Error::Upstream {
            status, message, ..
        } => {
            assert_eq!(status, 400);
            assert_eq!(message.len(), 4095);
            assert!(message.is_ascii());
        }
        other => panic!("expected Error::Upstream, got {other:?}"),
    }
}

#[tokio::test]
async fn retry_after_does_not_exceed_max_retries() {
    let hits = Arc::new(AtomicUsize::new(0));
    let count = hits.clone();
    let url = serve(Router::new().fallback(move || {
        count.fetch_add(1, SeqCst);
        async {
            (
                StatusCode::TOO_MANY_REQUESTS,
                [("retry-after-ms", "5")],
                "slow down",
            )
        }
    }))
    .await;
    let adapter = SystemOneAdapter::new(AdapterConfig {
        base_url: Some(url),
        model: Some("test-model".into()),
        max_retries: 2,
        backoff_initial_ms: 1000,
        ..Default::default()
    });
    let err = adapter
        .decide(input(request().questions))
        .await
        .unwrap_err();
    assert!(matches!(err, Error::Upstream { status: 429, .. }));
    assert_eq!(hits.load(SeqCst), 3);
}

#[tokio::test]
async fn missing_api_key_only_for_default_endpoint() {
    // Only reliable when env vars aren't set in the test process.
    if std::env::var("TYPESAFE_API_KEY").is_ok() || std::env::var("TYPESAFE_BASE_URL").is_ok() {
        return;
    }
    let ts = TypeSafeAdapter::new(AdapterConfig::default());
    assert!(matches!(
        ts.decide(input(request().questions)).await,
        Err(Error::Config("missing_api_key"))
    ));
    for base in [
        "https://api.typesafe.ai/",
        "https://api.typesafe.ai/v1/systemone",
        "https://api.typesafe.ai/v1/systemone/",
    ] {
        let explicit_default = TypeSafeAdapter::new(AdapterConfig {
            base_url: Some(base.into()),
            api_key: Some(String::new()),
            ..Default::default()
        });
        assert!(matches!(
            explicit_default.decide(input(request().questions)).await,
            Err(Error::Config("missing_api_key"))
        ));
    }
}

#[tokio::test]
async fn stage2_calibrated_aggregation() {
    let q_two: Questions = from_value(json!({
        "a": { "type": "noul", "instructions": "A?" },
        "b": { "type": "noul", "instructions": "B?" }
    }))
    .unwrap();

    let run = |re_evaluate: ReEvaluate, s1_noul: (f64, f64), s1_cal: bool, s2_cal: bool| {
        let q_two = q_two.clone();
        async move {
            let calls = Arc::new(AtomicUsize::new(0));
            let c = calls.clone();
            let mut e = DecisionEngine::new(define_adapter(move |req| {
                let n = c.fetch_add(1, SeqCst);
                async move {
                    if n == 0 {
                        Ok(ModelOutput::new(
                            "s1",
                            s1_cal,
                            [
                                ("a".into(), RawAnswer::Noul { noul: s1_noul.0 }),
                                ("b".into(), RawAnswer::Noul { noul: s1_noul.1 }),
                            ]
                            .into(),
                        ))
                    } else {
                        Ok(ModelOutput::new(
                            "s2",
                            s2_cal,
                            req.questions
                                .into_keys()
                                .map(|k| (k, RawAnswer::Noul { noul: 0.9 }))
                                .collect(),
                        ))
                    }
                }
            }));
            e.escalation = EscalationConfig {
                escalate_providers: vec![Arc::new(InlineProvider::new(vec![ContextChunk::new(
                    "extra", "info",
                )]))],
                re_evaluate,
                ..Default::default()
            };
            e.decide(Request {
                questions: q_two,
                ..Default::default()
            })
            .await
            .unwrap()
        }
    };

    // Partial unresolved: AND
    assert!(
        !run(ReEvaluate::Unresolved, (0.95, 0.5), true, false)
            .await
            .calibrated
    );
    assert!(
        !run(ReEvaluate::Unresolved, (0.95, 0.5), false, true)
            .await
            .calibrated
    );
    assert!(
        run(ReEvaluate::Unresolved, (0.95, 0.5), true, true)
            .await
            .calibrated
    );
    // All unresolved: stage 2 wins
    assert!(
        run(ReEvaluate::Unresolved, (0.5, 0.5), false, true)
            .await
            .calibrated
    );
    // ReEvaluate::All: stage 2 wins
    assert!(
        run(ReEvaluate::All, (0.95, 0.5), false, true)
            .await
            .calibrated
    );
}

#[tokio::test]
async fn timeout() {
    let url = serve(Router::new().fallback(|| async {
        tokio::time::sleep(Duration::from_secs(1)).await;
        "{}"
    }))
    .await;
    let e = DecisionEngine::new(Arc::new(TypeSafeAdapter::new(AdapterConfig {
        base_url: Some(url),
        timeout_ms: Some(20),
        max_retries: 0,
        ..Default::default()
    })));
    assert!(matches!(e.decide(request()).await, Err(Error::Timeout)));
}

#[tokio::test]
async fn providers_and_trace() {
    let mut e = engine();
    e.providers = vec![
        Arc::new(InlineProvider::from_map(
            [("x".into(), json!({ "a": 1 }))].into(),
        )),
        fn_provider(
            ProviderConfig {
                timeout_ms: 2,
                ..ProviderConfig::new("slow")
            },
            |_| std::future::pending(),
        ),
    ];
    let log = Arc::new(Mutex::new(vec![]));
    let sink = log.clone();
    e.trace_sink = Some(Arc::new(move |t| sink.lock().unwrap().push(json!(t))));
    let r = e.decide(request()).await.unwrap();
    assert_eq!(r.metadata.state_stats.included_chunks, ["x"]);
    assert_eq!(r.metadata.warnings[0].code, "timeout");
    assert!(log.lock().unwrap()[0].get("state").is_none());
    e.include_raw_state_in_trace = true;
    e.decide(request()).await.unwrap();
    assert!(
        log.lock().unwrap()[1]["state"]
            .as_str()
            .unwrap()
            .contains("x")
    );
}

#[cfg(feature = "axum")]
#[tokio::test]
async fn handler() {
    use axum::{body::Body, http::Request as HttpRequest};
    use http_body_util::BodyExt;
    use tower::ServiceExt;
    let path = "/v1/decisions";
    let cases = [
        (
            200,
            "POST",
            path,
            json!({"questions":request().questions,"chunks":null,"stateBudget":null}).to_string(),
            None,
        ),
        (
            200,
            "POST",
            path,
            json!({"questions":request().questions,"stateBudget":{}}).to_string(),
            None,
        ),
        (
            422,
            "POST",
            path,
            json!({"questions":request().questions,"stateBudget":{"maxChars":0}}).to_string(),
            Some("validation_error"),
        ),
        (200, "POST", path, json!(request()).to_string(), None),
        (400, "POST", path, "{".into(), Some("invalid_json")),
        (404, "POST", "/", "".into(), Some("not_found")),
        (405, "GET", path, "".into(), Some("method_not_allowed")),
        (
            413,
            "POST",
            path,
            "x".repeat(4194305),
            Some("body_too_large"),
        ),
        (422, "POST", path, "{}".into(), Some("validation_error")),
        (
            422,
            "POST",
            path,
            json!({"questions":"super-secret"}).to_string(),
            Some("validation_error"),
        ),
        (
            502,
            "POST",
            path,
            json!(request()).to_string(),
            Some("upstream_error"),
        ),
        (
            504,
            "POST",
            path,
            json!(request()).to_string(),
            Some("timeout"),
        ),
    ];
    for (status, method, url, body, expected_code) in cases {
        let mut e = engine();
        if status >= 500 {
            e.adapter = define_adapter(move |_| async move {
                Err(if status == 504 {
                    Error::Timeout
                } else {
                    Error::Protocol
                })
            });
        }
        let res = e
            .router()
            .oneshot(
                HttpRequest::builder()
                    .method(method)
                    .uri(url)
                    .body(Body::from(body))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(res.status().as_u16(), status);
        if status == 405 {
            assert_eq!(res.headers()["allow"], "POST");
        }
        let v: Value =
            serde_json::from_slice(&res.into_body().collect().await.unwrap().to_bytes()).unwrap();
        if let Some(code) = expected_code {
            assert_eq!(v["error"]["code"], code);
            let msg = v["error"]["message"].as_str().unwrap();
            assert!(!msg.is_empty());
            assert!(!msg.contains("super-secret"));
        }
    }
}

#[tokio::test]
async fn validation() {
    for n in [1, 2, 10, 11, 255, 256] {
        assert_eq!(
            Question::score(vec!["ok".into(); n]).validate().is_ok(),
            (2..=10).contains(&n)
        );
        assert_eq!(
            Question::choice((0..n).map(|i| (i.to_string(), None)).collect())
                .validate()
                .is_ok(),
            (2..=255).contains(&n)
        );
    }
    assert!(Question::noul(" ").validate().is_err());
    let e = DecisionEngine::new(define_adapter(|req| async move {
        Ok(ModelOutput::new(
            "test",
            true,
            req.questions
                .into_keys()
                .map(|k| (k, RawAnswer::Noul { noul: 0.9 }))
                .collect(),
        ))
    }));
    for n in [0, 1, 100, 101] {
        let r = Request {
            questions: (0..n)
                .map(|i| (i.to_string(), Question::noul("?")))
                .collect(),
            ..Default::default()
        };
        assert_eq!(e.decide(r).await.is_ok(), (1..=100).contains(&n));
    }
}

#[tokio::test]
async fn cancellation_during_retry() {
    let (tx, mut rx) = tokio::sync::mpsc::unbounded_channel();
    let url = serve(Router::new().fallback(move || {
        tx.send(()).unwrap();
        async {
            (
                StatusCode::TOO_MANY_REQUESTS,
                [("retry-after-ms", "100")],
                "",
            )
        }
    }))
    .await;
    let e = DecisionEngine::new(Arc::new(TypeSafeAdapter::new(AdapterConfig {
        base_url: Some(url),
        ..Default::default()
    })));
    let job = tokio::spawn(async move { e.decide(request()).await });
    rx.recv().await.unwrap();
    tokio::time::sleep(Duration::from_millis(10)).await;
    job.abort();
    assert!(job.await.unwrap_err().is_cancelled());
    assert!(
        tokio::time::timeout(Duration::from_millis(150), rx.recv())
            .await
            .is_err()
    );
}

#[tokio::test]
async fn direct_batch_validation() {
    let gateway = TypeSafeAdapter::new(AdapterConfig {
        base_url: Some("invalid".into()),
        ..Default::default()
    });
    let custom = define_adapter(|_| async { Err(Error::Protocol) });
    for adapter in [&gateway as &dyn ModelAdapter, custom.as_ref()] {
        for questions in [
            Questions::new(),
            [("".into(), Question::noul("?"))].into(),
            [("q".into(), Question::score(vec![]))].into(),
            (0..101)
                .map(|i| (i.to_string(), Question::noul("?")))
                .collect(),
        ] {
            assert!(matches!(
                adapter.decide(input(questions)).await,
                Err(Error::Invalid(_))
            ));
        }
    }
}

#[tokio::test]
async fn custom_wire_and_retry_limit() {
    let adapter = define_adapter(|i| async move {
        assert_eq!(i.state, "a b");
        assert!(i.questions["q"].thresholds.is_none());
        assert_eq!(i.questions["q"].instructions.as_deref(), Some("test "));
        assert_eq!(json!(i.questions["s"])["criteria"], json!(["a ", "b"]));
        Ok(ModelOutput::new("m", true, Map::new()))
    });
    let mut q = request().questions;
    q.insert(
        "s".into(),
        Question::score(vec!["a\u{80}".into(), "b".into()]),
    );
    assert!(matches!(
        adapter.decide(input(q)).await,
        Err(Error::Protocol)
    ));

    for (status, expected) in [(429, 3), (400, 1)] {
        let calls = Arc::new(AtomicUsize::new(0));
        let count = calls.clone();
        let adapter = define_adapter(move |_| {
            count.fetch_add(1, SeqCst);
            async move {
                Err(Error::Upstream {
                    status,
                    message: String::new(),
                    retry_after: None,
                })
            }
        });
        let err = adapter
            .decide(input(request().questions))
            .await
            .unwrap_err();
        assert!(matches!(err, Error::Upstream { status: s, .. } if s == status));
        assert_eq!(calls.load(SeqCst), expected);
    }
}

#[tokio::test]
async fn custom_answer_validation_and_noul_key() {
    for (question, answer) in [
        (
            Question::choice([("a".into(), None), ("b".into(), None)].into()),
            json!({"type":"choice","choice":"a","confidence":1.1,"probabilities":{"a":1}}),
        ),
        (
            Question::choice([("a".into(), None), ("b".into(), None)].into()),
            json!({"type":"choice","choice":"x","confidence":1,"probabilities":{"a":1}}),
        ),
        (
            Question::score(vec!["a".into(), "b".into()]),
            json!({"type":"score","score":2,"confidence":1,"probabilities":{"0":1}}),
        ),
        (
            Question::score(vec!["a".into(), "b".into()]),
            json!({"type":"score","score":1,"confidence":1,"probabilities":{"2":1}}),
        ),
    ] {
        let adapter = define_adapter(move |_| {
            let answer = from_value(answer.clone()).unwrap();
            async move { Ok(ModelOutput::new("m", true, [("q".into(), answer)].into())) }
        });
        assert!(matches!(
            adapter.decide(input([("q".into(), question)].into())).await,
            Err(Error::Protocol)
        ));
    }

    assert!(
        from_value::<Question>(json!({"type":"noul","criteria":{"true":"ok","other":"bad"}}))
            .is_err()
    );
    let mut q = Question::noul("test");
    q.kind = Kind::Noul {
        criteria: Some([("true".into(), Some("ok".into())), ("other".into(), None)].into()),
    };
    assert!(matches!(q.validate(), Err(Error::Invalid(_))));
}

#[tokio::test]
async fn thresholds_and_budget_defaults() {
    let mut r = request();
    r.thresholds = Some(Override {
        reject: Some(0.85),
        accept: None,
    });
    let mut e = engine();
    let result = e.decide(r).await.unwrap();
    assert_eq!(
        json!(result.answers["q"].thresholds),
        json!({"accept":0.9,"reject":0.85})
    );
    assert_eq!(e.state_budget.max_chars, 24000);
    e.state_budget.max_chars = 512;
    for (budget, expected) in [
        (Value::Null, 512),
        (json!({}), 512),
        (json!({"maxChars":123}), 123),
    ] {
        let r =
            from_value(json!({"questions":request().questions,"stateBudget":budget,"chunks":null}))
                .unwrap();
        assert_eq!(
            e.decide(r).await.unwrap().metadata.state_stats.max_chars,
            expected
        );
    }
}

#[tokio::test]
async fn usage_normalization_variants() {
    for (usage_json, expected) in [
        (
            json!({"inputTokens": 10, "outputTokens": 5}),
            Some(Usage {
                input_tokens: Some(10),
                output_tokens: Some(5),
            }),
        ),
        (
            json!({"input_tokens": 7, "output_tokens": 3}),
            Some(Usage {
                input_tokens: Some(7),
                output_tokens: Some(3),
            }),
        ),
        (
            json!({"prompt_tokens": 11, "completion_tokens": 2}),
            Some(Usage {
                input_tokens: Some(11),
                output_tokens: Some(2),
            }),
        ),
        (json!({}), None),
        (Value::Null, None),
    ] {
        let url = serve(Router::new().fallback(move || {
            let usage_json = usage_json.clone();
            async move { Json(json!({"answers": {"q": {"noul": 0.9}}, "usage": usage_json})) }
        }))
        .await;
        let adapter = SystemOneAdapter::new(AdapterConfig {
            base_url: Some(url),
            model: Some("test-model".into()),
            ..Default::default()
        });
        let out = adapter.decide(input(request().questions)).await.unwrap();
        assert_eq!(out.usage, expected);
    }
}

#[tokio::test]
async fn normalize_labels_numeric_scores_and_invalid_choices() {
    let q_score = Question::score(vec!["Low".into(), "High".into()]);
    let q_num_score = Question::score(vec!["1".into(), "2".into()]);
    let q_choice = Question::choice([("a".into(), None), ("b".into(), None)].into());

    let url = serve(Router::new().fallback(|| async {
        Json(json!({
            "answers": {
                "s": { "score": 0.8, "scores": { "Low": 0.2, "High": 0.8 } },
                "n": { "score": 0, "probabilities": { "1": 0.9, "2": 0.1 } },
                "c": { "choice": "a", "scores": { "a": 0.6, "b": 0.4 } },
                "r": { "refusal": true }
            }
        }))
    }))
    .await;
    let adapter = SystemOneAdapter::new(AdapterConfig {
        base_url: Some(url),
        model: Some("test-model".into()),
        ..Default::default()
    });
    let questions: Questions = [
        ("s".into(), q_score),
        ("n".into(), q_num_score),
        ("c".into(), q_choice.clone()),
        ("r".into(), q_choice.clone()),
    ]
    .into();
    let out = adapter.decide(input(questions)).await.unwrap();
    assert_eq!(
        json!(out.answers["s"]),
        json!({"type":"score","score":0.8,"probabilities":{"0":0.2,"1":0.8},"confidence":0.8})
    );
    assert_eq!(
        json!(out.answers["n"])["probabilities"],
        json!({"0":0.9,"1":0.1})
    );
    assert_eq!(json!(out.answers["c"])["confidence"], 0.6);
    assert!(matches!(out.answers["r"], RawAnswer::Refusal { .. }));

    for bad in [
        json!({"choice":"a","scores":{"a":1},"confidence":1.01}),
        json!({"choice":"a","scores":{"a":-0.01}}),
        json!({"choice":"x","scores":{"a":1}}),
        json!({"choice":"a","scores":{"x":1}}),
    ] {
        let bad_url = serve(Router::new().fallback(move || {
            let bad = bad.clone();
            async move { Json(json!({ "answers": { "c": bad } })) }
        }))
        .await;
        let bad_adapter = SystemOneAdapter::new(AdapterConfig {
            base_url: Some(bad_url),
            model: Some("test-model".into()),
            ..Default::default()
        });
        assert!(matches!(
            bad_adapter
                .decide(input([("c".into(), q_choice.clone())].into()))
                .await,
            Err(Error::Protocol)
        ));
    }
}

#[tokio::test]
async fn system_one_requires_model_and_emits_it_on_wire() {
    let seen = Arc::new(Mutex::new(None));
    let log = seen.clone();
    let url = serve(Router::new().fallback(move |Json(v): Json<Value>| {
        let log = log.clone();
        async move {
            *log.lock().unwrap() = Some(v);
            Json(json!({ "answers": { "q": { "noul": 0.9 } } }))
        }
    }))
    .await;

    let missing_model = SystemOneAdapter::new(AdapterConfig {
        base_url: Some(url.clone()),
        ..Default::default()
    });
    assert!(matches!(
        missing_model.decide(input(request().questions)).await,
        Err(Error::Config("missing_model"))
    ));
    assert!(seen.lock().unwrap().is_none());

    let mut req_input = input(request().questions);
    req_input.model = Some("req-model".into());
    let out = missing_model.decide(req_input).await.unwrap();
    assert_eq!(out.model, "req-model");
    assert_eq!(
        seen.lock().unwrap().as_ref().unwrap()["model"],
        json!("req-model")
    );

    let blank_model = SystemOneAdapter::new(AdapterConfig {
        base_url: Some(url),
        model: Some("   ".into()),
        ..Default::default()
    });
    assert!(matches!(
        blank_model.decide(input(request().questions)).await,
        Err(Error::Config("missing_model"))
    ));
}

#[tokio::test]
async fn define_adapter_with_config_honors_retries_and_backoff() {
    let hits = Arc::new(AtomicUsize::new(0));
    let count = hits.clone();
    let adapter = define_adapter_with_config(
        AdapterConfig {
            max_retries: 2,
            backoff_initial_ms: 15,
            backoff_max_ms: 20,
            backoff_jitter: 0.0,
            ..Default::default()
        },
        move |_| {
            count.fetch_add(1, SeqCst);
            async move { Err(Error::Transport) }
        },
    );
    let started = tokio::time::Instant::now();
    let err = adapter
        .decide(input(request().questions))
        .await
        .unwrap_err();
    let elapsed = started.elapsed();
    assert!(matches!(err, Error::Transport));
    assert_eq!(hits.load(SeqCst), 3);
    // Exact zero-jitter delays: 15ms + 20ms = 35ms (capped at backoff_max_ms=20ms).
    assert!(elapsed >= Duration::from_millis(30), "elapsed: {elapsed:?}");

    let no_retry_hits = Arc::new(AtomicUsize::new(0));
    let c2 = no_retry_hits.clone();
    let no_retry = define_adapter_with_config(
        AdapterConfig {
            max_retries: 0,
            ..Default::default()
        },
        move |_| {
            c2.fetch_add(1, SeqCst);
            async move {
                Err(Error::Upstream {
                    status: 429,
                    message: String::new(),
                    retry_after: Some(Duration::from_millis(5)),
                })
            }
        },
    );
    let _ = no_retry.decide(input(request().questions)).await;
    assert_eq!(no_retry_hits.load(SeqCst), 1);
}

#[tokio::test]
async fn invalid_header_and_bad_url_return_config_errors() {
    let url = serve(Router::new().fallback(|| async { Json(json!({})) })).await;
    let bad_key = SystemOneAdapter::new(AdapterConfig {
        base_url: Some(url),
        api_key: Some("sk-abc\r\nX-Injected: 1".into()),
        model: Some("test-model".into()),
        ..Default::default()
    });
    assert!(matches!(
        bad_key.decide(input(request().questions)).await,
        Err(Error::Config("invalid_header"))
    ));

    let bad_url = SystemOneAdapter::new(AdapterConfig {
        base_url: Some("not-a-url".into()),
        api_key: Some("sk-ok".into()),
        model: Some("test-model".into()),
        ..Default::default()
    });
    assert!(matches!(
        bad_url.decide(input(request().questions)).await,
        Err(Error::Config("invalid_base_url"))
    ));
}

#[cfg(feature = "axum")]
#[tokio::test]
async fn handler_maps_config_to_502_and_redacts_upstream_body() {
    use axum::{body::Body, http::Request as HttpRequest};
    use http_body_util::BodyExt;
    use tower::ServiceExt;

    for (err_kind, expected_contains) in [
        ("invalid_header", "invalid_header"),
        ("upstream_secret", "HTTP 401"),
    ] {
        let mut e = engine();
        e.adapter = define_adapter(move |_| async move {
            Err(if err_kind == "invalid_header" {
                Error::Config("invalid_header")
            } else {
                Error::Upstream {
                    status: 401,
                    message: "leaked sk-super-secret-token".into(),
                    retry_after: None,
                }
            })
        });
        let res = e
            .router()
            .oneshot(
                HttpRequest::builder()
                    .method("POST")
                    .uri("/v1/decisions")
                    .body(Body::from(json!(request()).to_string()))
                    .unwrap(),
            )
            .await
            .unwrap();
        assert_eq!(res.status(), StatusCode::BAD_GATEWAY);
        let v: Value =
            serde_json::from_slice(&res.into_body().collect().await.unwrap().to_bytes()).unwrap();
        assert_eq!(v["error"]["code"], "upstream_error");
        let msg = v["error"]["message"].as_str().unwrap();
        assert!(msg.contains(expected_contains), "unexpected msg: {msg}");
        assert!(!msg.contains("sk-super-secret-token"), "leaked body: {msg}");
    }

    // Direct SDK call still preserves full upstream message.
    let direct = define_adapter(|_| async {
        Err(Error::Upstream {
            status: 401,
            message: "leaked sk-super-secret-token".into(),
            retry_after: None,
        })
    });
    let err = direct.decide(input(request().questions)).await.unwrap_err();
    assert!(err.to_string().contains("sk-super-secret-token"));
}
