use crate::*;
use std::{cmp::Reverse, collections::HashSet};
#[derive(serde::Deserialize)]
pub struct Source {
    pub name: String,
    #[serde(default)]
    pub priority: i32,
    pub chunks: Vec<ContextChunk>,
}
fn normalize(s: &str) -> String {
    s.replace("\r\n", "\n").replace('\r', "\n")
}
fn header(s: &str) -> String {
    normalize(s).replace('\n', " ")
}
pub fn pack(sources: &[Source], max_chars: usize) -> Result<(String, StateStats), Error> {
    if max_chars == 0 {
        return Err(Error::Invalid("invalid_budget"));
    }
    let mut chunks: Vec<_> = sources
        .iter()
        .flat_map(|p| p.chunks.iter().map(move |c| (p, c)))
        .collect();
    chunks.sort_by_key(|(p, c)| Reverse(c.priority.unwrap_or(p.priority)));
    let mut seen = HashSet::new();
    let mut state = String::new();
    let mut stats = StateStats {
        max_chars,
        ..Default::default()
    };
    const SUFFIX: &str = "\n...[truncated]";
    for (p, c) in chunks {
        if c.id.trim().is_empty() {
            return Err(Error::Invalid("invalid_chunk"));
        }
        if !seen.insert(&c.id) {
            continue;
        }
        let sep = if state.is_empty() { "" } else { "\n\n" };
        let mut h = format!("{sep}### [{}] {}\n", header(&p.name), header(&c.id));
        for (k, v) in &c.metadata {
            h += &format!("{}: {}\n", header(k), header(v))
        }
        let b = normalize(&c.content);
        let len = h.chars().count();
        let full = len + b.chars().count();
        let avail = max_chars - stats.char_count;
        if full <= avail {
            state += &h;
            state += &b;
            stats.char_count += full;
            stats.included_chunks.push(c.id.clone())
        } else if avail > len + SUFFIX.len() {
            state += &h;
            state.extend(b.chars().take(avail - len - SUFFIX.len()));
            state += SUFFIX;
            stats.char_count = max_chars;
            stats.truncated_chunks.push(c.id.clone())
        } else {
            stats.dropped_chunks.push(c.id.clone())
        }
    }
    Ok((state, stats))
}
