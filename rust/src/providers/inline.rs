use crate::{ContextChunk, Map, Provider, ProviderConfig, Task};
use serde_json::Value;

pub struct InlineProvider {
    pub config: ProviderConfig,
    pub chunks: Vec<ContextChunk>,
}

impl InlineProvider {
    pub fn new(chunks: Vec<ContextChunk>) -> Self {
        Self {
            config: ProviderConfig {
                timeout_ms: 1000,
                ..ProviderConfig::new("inline")
            },
            chunks,
        }
    }

    pub fn from_map(data: Map<Value>) -> Self {
        Self::new(
            data.into_iter()
                .map(|(k, mut v)| {
                    v.sort_all_objects();
                    let content = match v {
                        Value::String(s) => s,
                        _ => serde_json::to_string_pretty(&v).expect("JSON value serialization"),
                    };
                    ContextChunk::new(k, content)
                })
                .collect(),
        )
    }
}

impl Provider for InlineProvider {
    fn config(&self) -> &ProviderConfig {
        &self.config
    }

    fn fetch(&self, _: Value) -> Task<'_, Vec<ContextChunk>> {
        Box::pin(async move { Ok(self.chunks.clone()) })
    }
}
