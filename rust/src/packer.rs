use crate::{ContextChunk, Error, StateStats};
use std::{cmp::Reverse, collections::HashSet};

const TRUNCATION_SUFFIX: &str = "\n...[truncated]";

#[derive(serde::Deserialize)]
pub struct Source {
    pub name: String,
    #[serde(default)]
    pub priority: i32,
    pub chunks: Vec<ContextChunk>,
}

fn normalize_newlines(s: &str) -> String {
    s.replace("\r\n", "\n").replace('\r', "\n")
}

fn sanitize_header(s: &str) -> String {
    normalize_newlines(s).replace('\n', " ")
}

pub fn pack(sources: &[Source], max_chars: usize) -> Result<(String, StateStats), Error> {
    if max_chars == 0 {
        return Err(Error::Invalid("invalid_budget"));
    }

    let mut chunks: Vec<_> = sources
        .iter()
        .flat_map(|src| src.chunks.iter().map(move |chunk| (src, chunk)))
        .collect();
    chunks.sort_by_key(|(src, chunk)| Reverse(chunk.priority.unwrap_or(src.priority)));

    let mut seen = HashSet::new();
    let mut state = String::new();
    let mut stats = StateStats {
        max_chars,
        ..Default::default()
    };

    for (src, chunk) in chunks {
        if chunk.id.trim().is_empty() {
            return Err(Error::Invalid("invalid_chunk"));
        }
        if !seen.insert(&chunk.id) {
            continue;
        }

        let sep = if state.is_empty() { "" } else { "\n\n" };
        let mut header = format!(
            "{sep}### [{}] {}\n",
            sanitize_header(&src.name),
            sanitize_header(&chunk.id)
        );
        for (k, v) in &chunk.metadata {
            header.push_str(&format!("{}: {}\n", sanitize_header(k), sanitize_header(v)));
        }

        let body = normalize_newlines(&chunk.content);
        let header_len = header.chars().count();
        let full_len = header_len + body.chars().count();
        let avail = max_chars - stats.char_count;

        if full_len <= avail {
            state.push_str(&header);
            state.push_str(&body);
            stats.char_count += full_len;
            stats.included_chunks.push(chunk.id.clone());
        } else if avail > header_len + TRUNCATION_SUFFIX.len() {
            let keep = avail - header_len - TRUNCATION_SUFFIX.len();
            state.push_str(&header);
            state.extend(body.chars().take(keep));
            state.push_str(TRUNCATION_SUFFIX);
            stats.char_count = max_chars;
            stats.truncated_chunks.push(chunk.id.clone());
        } else {
            stats.dropped_chunks.push(chunk.id.clone());
        }
    }

    Ok((state, stats))
}
