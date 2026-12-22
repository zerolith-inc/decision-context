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
fn error(status: u16, code: &str, message: &str) -> Response {
    (
        StatusCode::from_u16(status).unwrap(),
        Json(json!({"error":{"code":code,"message":message}})),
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
            post(move |body: Result<Bytes, BytesRejection>| async move {
                let Ok(body) = body else {
                    return error(413, "body_too_large", "Body exceeds 4 MiB");
                };
                let Ok(v) = serde_json::from_slice::<serde_json::Value>(&body) else {
                    return error(400, "invalid_json", "Invalid JSON");
                };
                let Ok(req) = serde_json::from_value::<Request>(v) else {
                    return error(422, "invalid_request", "Invalid request");
                };
                match engine.decide(req).await {
                    Ok(d) => Json(d).into_response(),
                    Err(e) => error(
                        match e {
                            Error::Invalid(_) => 422,
                            Error::Timeout => 504,
                            _ => 502,
                        },
                        e.code(),
                        &e.to_string(),
                    ),
                }
            }),
        )
        .fallback(|| async { error(404, "not_found", "Not found") })
        .method_not_allowed_fallback(|| async {
            (
                [("allow", "POST")],
                error(405, "method_not_allowed", "Expected POST"),
            )
        })
        .layer(DefaultBodyLimit::max(4 * 1024 * 1024))
}
