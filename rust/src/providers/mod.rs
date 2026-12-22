pub mod inline;

pub use inline::InlineProvider;

use crate::{ContextChunk, Error, ProviderConfig, Task};
use serde_json::Value;
use std::{future::Future, sync::Arc};

pub trait Provider: Send + Sync {
    fn config(&self) -> &ProviderConfig;
    fn fetch(&self, input: Value) -> Task<'_, Vec<ContextChunk>>;
}

struct FnProvider<F>(ProviderConfig, F);

impl<F, Fut> Provider for FnProvider<F>
where
    F: Fn(Value) -> Fut + Send + Sync,
    Fut: Future<Output = Result<Vec<ContextChunk>, Error>> + Send + 'static,
{
    fn config(&self) -> &ProviderConfig {
        &self.0
    }

    fn fetch(&self, input: Value) -> Task<'_, Vec<ContextChunk>> {
        Box::pin((self.1)(input))
    }
}

pub fn fn_provider<F, Fut>(config: ProviderConfig, f: F) -> Arc<dyn Provider>
where
    F: Fn(Value) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<Vec<ContextChunk>, Error>> + Send + 'static,
{
    Arc::new(FnProvider(config, f))
}
