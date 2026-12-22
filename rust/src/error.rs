use std::time::Duration;

#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error("{0}")]
    Invalid(&'static str),
    #[error("{0}")]
    Config(&'static str),
    #[error("invalid model response")]
    Protocol,
    #[error("operation timed out")]
    Timeout,
    #[error("required provider failed: {0}")]
    Required(String),
    #[error("{}", format_upstream(*status, message))]
    Upstream {
        status: u16,
        message: String,
        retry_after: Option<Duration>,
    },
    #[error("transport error")]
    Transport,
    #[error("provider error: {0}")]
    Provider(String),
}

fn format_upstream(status: u16, message: &str) -> String {
    let detail = message.trim();
    if detail.is_empty() {
        format!("HTTP {status}")
    } else {
        format!("HTTP {status}: {detail}")
    }
}

impl Error {
    pub fn code(&self) -> &str {
        match self {
            Self::Invalid(s) | Self::Config(s) => s,
            Self::Timeout => "timeout",
            Self::Required(_) => "required_provider_failed",
            Self::Protocol => "adapter_protocol_error",
            Self::Upstream { .. } | Self::Transport | Self::Provider(_) => "upstream_error",
        }
    }

    pub fn is_retryable(&self) -> bool {
        matches!(
            self,
            Self::Timeout
                | Self::Transport
                | Self::Upstream {
                    status: 408 | 429 | 500..=599,
                    ..
                }
        )
    }

    pub fn retry_after(&self) -> Option<Duration> {
        match self {
            Self::Upstream { retry_after, .. } => *retry_after,
            _ => None,
        }
    }
}

impl From<reqwest::Error> for Error {
    fn from(e: reqwest::Error) -> Self {
        if e.is_timeout() {
            Self::Timeout
        } else {
            Self::Transport
        }
    }
}
