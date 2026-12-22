use crate::{Map, Questions};
use sha2::{Digest, Sha256};

pub fn compute_input_hash(state: &str, questions: &Questions) -> String {
    let normalized: Map<_> = questions
        .iter()
        .map(|(k, q)| (k.clone(), q.wire()))
        .collect();
    let mut canonical = serde_json::json!({
        "questions": normalized,
        "state": state,
    });
    // Also canonicalize when another crate enables serde_json's preserve_order.
    canonical.sort_all_objects();
    let bytes = serde_json::to_vec(&canonical).expect("canonical JSON serialization");
    format!("{:x}", Sha256::digest(bytes))
}
