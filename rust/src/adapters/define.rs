use crate::{
    AdapterConfig, Error, ModelAdapter, ModelInput, ModelOutput, Task,
    adapters::{
        normalize::{prepare_input, validate_answer},
        retry::{adjust_delay, backoff_builder},
    },
};
use backon::Retryable;
use std::{future::Future, sync::Arc};

struct CustomAdapter<F> {
    config: AdapterConfig,
    f: F,
}

impl<F, Fut> ModelAdapter for CustomAdapter<F>
where
    F: Fn(ModelInput) -> Fut + Send + Sync,
    Fut: Future<Output = Result<ModelOutput, Error>> + Send + 'static,
{
    fn decide(&self, input: ModelInput) -> Task<'_, ModelOutput> {
        Box::pin(async move {
            let input = prepare_input(input)?;
            let output = (|| (self.f)(input.clone()))
                .retry(backoff_builder(&self.config))
                .when(Error::is_retryable)
                .adjust(|err, dur| adjust_delay(&self.config, err, dur))
                .await?;
            for (name, question) in &input.questions {
                let answer = output.answers.get(name).ok_or(Error::Protocol)?;
                validate_answer(answer, question)?;
            }
            Ok(output)
        })
    }
}

pub fn define_adapter<F, Fut>(f: F) -> Arc<dyn ModelAdapter>
where
    F: Fn(ModelInput) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<ModelOutput, Error>> + Send + 'static,
{
    define_adapter_with_config(AdapterConfig::default(), f)
}

pub fn define_adapter_with_config<F, Fut>(config: AdapterConfig, f: F) -> Arc<dyn ModelAdapter>
where
    F: Fn(ModelInput) -> Fut + Send + Sync + 'static,
    Fut: Future<Output = Result<ModelOutput, Error>> + Send + 'static,
{
    Arc::new(CustomAdapter { config, f })
}
