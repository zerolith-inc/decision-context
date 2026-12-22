use crate::{DecisionEngine, Error, Request};
use axum::{
    Json, Router,
    body::Bytes,
    extract::{DefaultBodyLimit, rejection::BytesRejection},
    http::StatusCode,
    response::{IntoResponse, Response},
    routing::post,
};
use serde_json::json;
use std::sync::Arc;

const MAX_BODY_BYTES: usize = 4 * 1024 * 1024;

fn error_response(status: StatusCode, code: &str, message: &str) -> Response {
    (
        status,
        Json(json!({
            "error": {
                "code": code,
                "message": message,
            }
        })),
    )
        .into_response()
}

impl DecisionEngine {
    pub fn router(self) -> Router {
        router(Arc::new(self))
    }
}

pub fn router(engine: Arc<DecisionEngine>) -> Router {
    Router::new()
        .route(
            "/v1/decisions",
            post(move |body: Result<Bytes, BytesRejection>| {
                let engine = engine.clone();
                async move {
                    let Ok(body) = body else {
                        return error_response(
                            StatusCode::PAYLOAD_TOO_LARGE,
                            "body_too_large",
                            "Request body exceeds 4 MiB limit",
                        );
                    };
                    let Ok(value) = serde_json::from_slice::<serde_json::Value>(&body) else {
                        return error_response(
                            StatusCode::BAD_REQUEST,
                            "invalid_json",
                            "Request body is not valid JSON",
                        );
                    };
                    let Ok(req) = serde_json::from_value::<Request>(value) else {
                        return error_response(
                            StatusCode::UNPROCESSABLE_ENTITY,
                            "validation_error",
                            "Request body does not match decision request schema",
                        );
                    };
                    match engine.decide(req).await {
                        Ok(decision) => Json(decision).into_response(),
                        Err(err) => {
                            let (status, code, message) = match &err {
                                Error::Invalid(_) => (
                                    StatusCode::UNPROCESSABLE_ENTITY,
                                    "validation_error",
                                    err.to_string(),
                                ),
                                Error::Timeout => {
                                    (StatusCode::GATEWAY_TIMEOUT, "timeout", err.to_string())
                                }
                                Error::Upstream { status, .. } => (
                                    StatusCode::BAD_GATEWAY,
                                    "upstream_error",
                                    format!("upstream model request failed (HTTP {status})"),
                                ),
                                Error::Config(cfg) => (
                                    StatusCode::BAD_GATEWAY,
                                    "upstream_error",
                                    format!("adapter configuration error: {cfg}"),
                                ),
                                _ => (StatusCode::BAD_GATEWAY, "upstream_error", err.to_string()),
                            };
                            error_response(status, code, &message)
                        }
                    }
                }
            }),
        )
        .fallback(|| async {
            error_response(StatusCode::NOT_FOUND, "not_found", "Endpoint not found")
        })
        .method_not_allowed_fallback(|| async {
            (
                [("allow", "POST")],
                error_response(
                    StatusCode::METHOD_NOT_ALLOWED,
                    "method_not_allowed",
                    "Only POST is allowed for /v1/decisions",
                ),
            )
        })
        .layer(DefaultBodyLimit::max(MAX_BODY_BYTES))
}
