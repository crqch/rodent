use thiserror::Error;

/// Fatal errors for one agent run or startup. Per-tool adapter failures are
/// handled as tool results and do not use this type.
#[derive(Debug, Error)]
pub enum AgentError {
    #[error("{0}")]
    Config(String),
    #[error("{0}")]
    Key(String),
    #[error("{0}")]
    Policy(String),
    #[error("{0}")]
    Provider(String),
    #[error("{0}")]
    Transcript(String),
    #[error("{0}")]
    Session(String),
    #[error("{0}")]
    Budget(String),
    #[error("run canceled")]
    Canceled,
    #[error("{0}")]
    Tool(String),
    #[error("{0}")]
    Internal(String),
}

impl AgentError {
    pub fn config(message: impl Into<String>) -> Self {
        Self::Config(message.into())
    }

    pub fn key(message: impl Into<String>) -> Self {
        Self::Key(message.into())
    }

    pub fn policy(message: impl Into<String>) -> Self {
        Self::Policy(message.into())
    }

    pub fn provider(message: impl Into<String>) -> Self {
        Self::Provider(message.into())
    }

    pub fn transcript(message: impl Into<String>) -> Self {
        Self::Transcript(message.into())
    }

    pub fn session(message: impl Into<String>) -> Self {
        Self::Session(message.into())
    }

    pub fn budget(message: impl Into<String>) -> Self {
        Self::Budget(message.into())
    }
}
