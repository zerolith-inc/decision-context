use axum::{
    Json, Router,
    http::{StatusCode, Uri},
    response::IntoResponse,
};
use decision_context::*;
use serde_json::{Value, from_value, json};
use std::{
    sync::{Arc, Mutex},
    time::Duration,
};
async fn serve(router: Router) -> String {
    let socket = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = socket.local_addr().unwrap();
    tokio::spawn(async move { axum::serve(socket, router).await.unwrap() });
    format!("http://{addr}")
}
fn request() -> Request {
    from_value(json!({"questions":{"q":{"type":"noul","instructions":"test\u{1}","thresholds":{"accept":0.9}}}})).unwrap()
}
#[tokio::test]
async fn gateways() {
    let calls = Arc::new(Mutex::new(vec![]));
    let log = calls.clone();
    let url = serve(
        Router::new().fallback(move |uri: Uri, Json(v): Json<Value>| {
            let log = log.clone();
            async move {
                let mut log = log.lock().unwrap();
                log.push((uri.path().to_owned(), v));
                if log.len() == 1 {
                    return (
                        StatusCode::TOO_MANY_REQUESTS,
                        [("Retry-After", "0")],
                        "wait",
                    )
                        .into_response();
                }
                let a = json!({"answers":{"q":{"noul":1.1}}});
                Json(if uri.path().contains("accounts") {
                    json!({"success":true,"result":a})
                } else if uri.path().contains("chat") {
                    json!({"choices":[{"message":{"refusal":"blocked"}}]})
                } else {
                    a
                })
                .into_response()
            }
        }),
    )
    .await;
    let cfg = AdapterConfig {
        base_url: Some(url),
        api_key: Some("key".into()),
        account_id: Some("id".into()),
        ..Default::default()
    };
    let adapters: Vec<Arc<dyn ModelAdapter>> = vec![
        Arc::new(TypeSafeAdapter::new(cfg.clone())),
        Arc::new(CloudflareAdapter::new(cfg.clone())),
        Arc::new(VercelAdapter::new(cfg.clone())),
        Arc::new(OpenRouterAdapter::new(cfg.clone())),
        Arc::new(OrcaRouterAdapter::new(cfg.clone())),
        Arc::new(OpenAICompatAdapter::new(cfg)),
    ];
    for (i, a) in adapters.into_iter().enumerate() {
        let r = DecisionEngine::new(a).decide(request()).await.unwrap();
        assert_eq!(r.calibrated, i != 5);
        assert_eq!(
            r.answers["q"].status,
            if i == 5 {
                DecisionStatus::Refusal
            } else {
                DecisionStatus::Accepted
            }
        )
    }
    let l = calls.lock().unwrap();
    assert_eq!(l.len(), 7);
    assert_eq!(l[2].0, "/accounts/id/ai/run/@cf/typesafe/jev");
    assert_eq!(l[0].0, "/v1/systemone");
    assert_eq!(l[0].1["questions"]["q"]["instructions"], "test ");
    assert!(l[0].1["questions"]["q"].get("thresholds").is_none());
    assert_eq!(l[6].1["response_format"]["type"], "json_schema")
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
    assert!(matches!(e.decide(request()).await, Err(Error::Timeout)))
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
#[tokio::test]
async fn providers_and_trace() {
    let url = serve(
        Router::new()
            .route(
                "/repos/a/b/issues/42",
                axum::routing::get(|| async { Json(json!({"title":"hello"})) }),
            )
            .fallback(|| async {
                axum::response::Html(
                    "<p>One &amp; two</p><script>bad</script><!--none--><div>&#x41;</div>",
                )
            }),
    )
    .await;
    let mut gh = GitHubProvider::from_url("https://github.com/a/b/issues/42").unwrap();
    gh.api_base_url = url.clone();
    let http = HttpProvider::new(url);
    assert_eq!(
        http.fetch(Value::Null).await.unwrap()[0].content,
        "One & two\nA"
    );
    let mut e = engine();
    e.providers = vec![
        Arc::new(gh),
        Arc::new(InlineProvider::from_map(
            [("x".into(), json!({"a":1}))].into(),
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
    assert_eq!(
        r.metadata.state_stats.included_chunks,
        ["github:a/b#issue-42", "x"]
    );
    assert_eq!(r.metadata.warnings[0].code, "timeout");
    assert!(log.lock().unwrap()[0].get("state").is_none());
    e.include_raw_state_in_trace = true;
    e.decide(request()).await.unwrap();
    assert!(
        log.lock().unwrap()[1]["state"]
            .as_str()
            .unwrap()
            .contains("hello")
    )
}
#[tokio::test]
async fn files() {
    use std::fs::*;
    let dir = std::env::temp_dir().join(format!("dc-{}", std::process::id()));
    create_dir(&dir).unwrap();
    write(dir.join("a"), "ok🚀").unwrap();
    write(dir.join("b"), "a\0b").unwrap();
    let mut p = FilesProvider::new(vec!["*".into(), "a".into()]);
    p.base_dir = Some(dir.clone());
    p.max_bytes_per_file = 4;
    let chunks = p.fetch(Value::Null).await.unwrap();
    assert_eq!(chunks.len(), 1);
    assert_eq!(chunks[0].content, "ok");
    assert_eq!(chunks[0].id, "file:a");
    p.paths = vec!["../".into()];
    assert!(p.fetch(Value::Null).await.is_err());
    #[cfg(unix)]
    {
        std::os::unix::fs::symlink(std::env::current_exe().unwrap(), dir.join("link")).unwrap();
        p.paths = vec!["link".into()];
        assert!(p.fetch(Value::Null).await.is_err())
    }
    remove_dir_all(dir).unwrap()
}
#[cfg(feature = "axum")]
#[tokio::test]
async fn handler() {
    use axum::{body::Body, http::Request as HttpRequest};
    use http_body_util::BodyExt;
    use tower::ServiceExt;
    let path = "/v1/decisions";
    for (code, method, url, body) in [
        (
            200,
            "POST",
            path,
            json!({"questions":request().questions,"chunks":null,"stateBudget":null}).to_string(),
        ),
        (
            200,
            "POST",
            path,
            json!({"questions":request().questions,"stateBudget":{}}).to_string(),
        ),
        (
            422,
            "POST",
            path,
            json!({"questions":request().questions,"stateBudget":{"maxChars":0}}).to_string(),
        ),
        (200, "POST", path, json!(request()).to_string()),
        (400, "POST", path, "{".into()),
        (404, "POST", "/", "".into()),
        (405, "GET", path, "".into()),
        (413, "POST", path, "x".repeat(4194305)),
        (422, "POST", path, "{}".into()),
        (502, "POST", path, json!(request()).to_string()),
        (504, "POST", path, json!(request()).to_string()),
    ] {
        let mut e = engine();
        if code >= 500 {
            e.adapter = define_adapter(move |_| async move {
                Err(if code == 504 {
                    Error::Timeout
                } else {
                    Error::Protocol
                })
            })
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
        assert_eq!(res.status().as_u16(), code);
        if code == 405 {
            assert_eq!(res.headers()["allow"], "POST")
        }
        let v: Value =
            serde_json::from_slice(&res.into_body().collect().await.unwrap().to_bytes()).unwrap();
        if code != 200 {
            assert!(v["error"]["code"].is_string())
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
async fn compat_fences_and_missing_answers() {
    for (content, ok) in [
        ("```json\n{\"answers\":{\"q\":{\"noul\":0.95}}}\n```", true),
        ("```JSON\n{\"answers\":{\"q\":{\"noul\":0.95}}}\n```", true),
        ("```Json\n{\"answers\":{\"q\":{\"noul\":0.95}}}\n```", true),
        ("```\n{\"answers\":{\"q\":{\"noul\":0.95}}}\n```", true),
        ("{}", false),
    ] {
        let url = serve(Router::new().fallback(move || async move {
            Json(json!({"calibrated":true,"choices":[{"message":{"content":content}}]}))
        }))
        .await;
        let e = DecisionEngine::new(Arc::new(OpenAICompatAdapter::new(AdapterConfig {
            base_url: Some(url),
            api_key: Some(String::new()),
            ..Default::default()
        })));
        let result = e.decide(request()).await;
        if ok {
            assert!(!result.unwrap().calibrated)
        } else {
            assert!(matches!(result, Err(Error::Protocol)))
        }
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

fn input(questions: Questions) -> ModelInput {
    ModelInput {
        state: "a\0b".into(),
        questions,
        model: None,
    }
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
async fn custom_wire_and_missing_answer() {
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
}

#[tokio::test]
async fn custom_retry_limit_and_cancellation() {
    use std::sync::atomic::{AtomicUsize, Ordering::SeqCst};
    for (status, expected) in [(429, 3), (400, 1)] {
        let calls = Arc::new(AtomicUsize::new(0));
        let count = calls.clone();
        let adapter = define_adapter(move |_| {
            count.fetch_add(1, SeqCst);
            async move { Err(Error::Status(status)) }
        });
        let run = || adapter.decide(input(request().questions));
        if status == 429 {
            assert!(
                tokio::time::timeout(Duration::from_millis(10), run())
                    .await
                    .is_err()
            );
            assert_eq!(calls.swap(0, SeqCst), 1);
        }
        assert!(matches!(run().await,Err(Error::Status(s)) if s==status));
        assert_eq!(calls.load(SeqCst), expected);
    }
}

#[tokio::test]
async fn custom_answer_validation() {
    for (question, answer) in [
        (
            Question::choice([("a".into(), None), ("b".into(), None)].into()),
            json!({"type":"choice","choice":"a","confidence":1.1,"probabilities":{"a":1}}),
        ),
        (
            Question::choice([("a".into(), None), ("b".into(), None)].into()),
            json!({"type":"choice","choice":"a","confidence":1,"probabilities":{"a":-0.1}}),
        ),
        (
            Question::score(vec!["a".into(), "b".into()]),
            json!({"type":"score","score":2,"confidence":1,"probabilities":{"0":1}}),
        ),
        (
            Question::score(vec!["a".into(), "b".into()]),
            json!({"type":"score","score":1,"confidence":1,"probabilities":{"a":1}}),
        ),
        (
            Question::score(vec!["a".into(), "b".into()]),
            json!({"type":"score","score":1,"confidence":1,"probabilities":{"0":1.1}}),
        ),
        (
            Question::choice([("a".into(), None), ("b".into(), None)].into()),
            json!({"type":"choice","choice":"x","confidence":1,"probabilities":{"a":1}}),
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
}

#[test]
fn unsupported_noul_key() {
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
async fn resolve_question_before_validating_thresholds() {
    let mut r = request();
    r.thresholds = Some(Override {
        reject: Some(0.85),
        accept: None,
    });
    let result = engine().decide(r).await.unwrap();
    assert_eq!(
        json!(result.answers["q"].thresholds),
        json!({"accept":0.9,"reject":0.85})
    );
}

#[tokio::test]
async fn github_targets() {
    let url = serve(Router::new().fallback(|uri: Uri, headers: axum::http::HeaderMap| async move {
        assert_eq!(headers["accept"], "application/vnd.github+json");
        Json(match uri.path() {
            "/repos/a/b/readme" => json!({"encoding":"base64","content":"SGVs \nbG8="}),
            "/repos/a/b/issues/1" | "/repos/a/b/pulls/1" => json!({"title":"Bug","body":"Down"}),
            "/repos/a/b/issues/1/comments" => json!([{"user":{"login":"bob"},"body":"Fixed"}]),
            "/repos/a/b/pulls/1/files" => json!([{"filename":"x","status":"modified","additions":2,"deletions":1}]),
            "/repos/a/b" => json!({"full_name":"a/b","description":"Demo","language":"Rust","stargazers_count":0,"default_branch":"main"}),
            _ => panic!("unexpected path"),
        })
    })).await;
    for (suffix, expected) in [
        ("/readme", "Hello"),
        ("/issues/1", "# Bug\n\nDown"),
        ("/pull/1", "# Bug\n\nDown"),
        (
            "",
            "# a/b\n\nDemo\n\nLanguage: Rust\nStars: 0\nDefault branch: main",
        ),
    ] {
        let mut gh = GitHubProvider::from_url(&format!("https://github.com/a/b{suffix}")).unwrap();
        gh.api_base_url = url.clone();
        gh.token = None;
        assert_eq!(gh.fetch(Value::Null).await.unwrap()[0].content, expected);
        let extra = match suffix {
            "/issues/1" => "## Comments\n\n- bob: Fixed",
            "/pull/1" => "## Files\n\n- x (modified, +2/-1)",
            _ => continue,
        };
        gh.include_comments = true;
        gh.include_files = true;
        assert_eq!(
            gh.fetch(Value::Null).await.unwrap()[0].content,
            format!("{expected}\n\n{extra}")
        );
    }
}

#[tokio::test]
async fn github_rejects_invalid_segments() {
    for segment in ["", ".", "..", "a/../../orgs", "a b", "a?", "%2e", "日本"] {
        assert!(GitHubProvider::new(segment, "b", GitHubTarget::Repo).is_err());
        assert!(GitHubProvider::new("a", segment, GitHubTarget::Repo).is_err());
    }
    for url in [
        "https://github.com/a/%2F",
        "https://github.com/../a/b",
        "https://github.com//a/b",
    ] {
        assert!(GitHubProvider::from_url(url).is_err());
    }
    let mut gh = GitHubProvider::from_url("https://github.com/a/b").unwrap();
    gh.api_base_url = serve(Router::new().fallback(|| async { "unexpected" })).await;
    gh.token = None;
    gh.owner = "..".into();
    assert!(matches!(
        gh.fetch(Value::Null).await,
        Err(Error::Invalid(_))
    ));
}

#[tokio::test]
async fn html_hidden_and_embedded_tags() {
    for html in [
        r#"<script src="/app.js" /><style /><noscript />"#,
        "<iframe>fallback <b>markup</b></iframe><svg><title><b>icon</b></title></svg>",
    ] {
        let url = serve(Router::new().fallback(move || async move {
            axum::response::Html(format!("{html}<p>Database primary is down</p>"))
        }))
        .await;
        let chunks = HttpProvider::new(url).fetch(Value::Null).await.unwrap();
        assert!(chunks[0].content.ends_with("Database primary is down"));
        assert!(!chunks[0].content.contains('<'));
    }
}

#[tokio::test]
async fn relative_file_aliases() {
    let files = FilesProvider::new(vec!["./README.md".into(), "README.md".into()]);
    let chunks = files.fetch(Value::Null).await.unwrap();
    assert_eq!(chunks.len(), 1);
    assert_eq!(chunks[0].id, "file:README.md");
    assert_eq!(chunks[0].metadata["path"], "README.md");
}

#[tokio::test]
async fn github_readme_fallback() {
    let mut gh = GitHubProvider::new("a-b", "b.c_d", GitHubTarget::Readme).unwrap();
    gh.token = None;
    gh.api_base_url = serve(Router::new().fallback(|| async { "# Plain" })).await;
    assert_eq!(gh.fetch(Value::Null).await.unwrap()[0].content, "# Plain");
    gh.api_base_url = serve(
        Router::new().fallback(|| async { Json(json!({"encoding":"base64","content":"!"})) }),
    )
    .await;
    assert!(matches!(gh.fetch(Value::Null).await, Err(Error::Protocol)));
}

#[tokio::test]
async fn engine_budget_defaults_and_override() {
    let mut e = engine();
    assert_eq!(e.state_budget.max_chars, 24000);
    e.state_budget.max_chars = 512;
    assert_eq!(
        e.decide(request())
            .await
            .unwrap()
            .metadata
            .state_stats
            .max_chars,
        512
    );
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
