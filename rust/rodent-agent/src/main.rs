use std::fs;
use std::io::IsTerminal;
use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

use clap::Parser;
use rodent_agent::agent::Agent;
use rodent_agent::config::Config;
use rodent_agent::error::AgentError;
use rodent_agent::provider::Provider;
use rodent_agent::provider::openai::OpenAIClient;
use rodent_agent::secrets;
use rodent_agent::ui::{self, App, UiOptions};

/// Terminal-native agent client for the rodent network policy harness.
///
/// Launches directly into an interactive session using a built-in default
/// agent; no config file is required. Pass --config FILE for a strict harness
/// profile instead. Every model tool call is authorized by rodentd before a
/// tool adapter can execute, model output streams into the TUI, and each run
/// writes a JSONL transcript while session history is saved for resume.
#[derive(Debug, Parser)]
#[command(name = "rodent-agent", version, about, long_about = None)]
struct Cli {
    /// Optional strict harness config file (JSON); omit for the built-in agent
    #[arg(long, value_name = "FILE")]
    config: Option<PathBuf>,

    /// Start a fresh session instead of resuming the latest one
    #[arg(long = "new")]
    new_session: bool,

    /// Initial prompt text (overrides config.task)
    #[arg(long, value_name = "TEXT", conflicts_with = "task_file")]
    task: Option<String>,

    /// Read the initial prompt from a file (overrides config.task)
    #[arg(long, value_name = "FILE")]
    task_file: Option<PathBuf>,

    /// Workspace root for fs.* and cmd.run adapters
    #[arg(long, value_name = "DIR")]
    workspace: Option<String>,

    /// rodentd Unix socket path
    #[arg(long, value_name = "PATH")]
    socket: Option<String>,

    /// Transcript directory override
    #[arg(long, value_name = "DIR")]
    transcript_dir: Option<String>,

    /// Model id override
    #[arg(long, value_name = "ID")]
    model: Option<String>,

    /// OpenAI-compatible base URL override
    #[arg(long, value_name = "URL")]
    base_url: Option<String>,

    /// Environment variable holding the API key
    #[arg(long, value_name = "NAME")]
    api_key_env: Option<String>,

    /// Read the API key from FILE (must be mode 0600; supports ~)
    #[arg(long, value_name = "FILE")]
    api_key_file: Option<String>,

    /// Disable colors (NO_COLOR is also honored)
    #[arg(long)]
    no_color: bool,
}

fn apply_overrides(cfg: &mut Config, cli: &Cli) -> Result<(), AgentError> {
    if let Some(workspace) = &cli.workspace {
        cfg.workspace = workspace.clone();
    }
    if let Some(socket) = &cli.socket {
        cfg.policy.socket = socket.clone();
    }
    if let Some(dir) = &cli.transcript_dir {
        cfg.transcript_dir = dir.clone();
    }
    if let Some(model) = &cli.model {
        cfg.model.model = model.clone();
    }
    if let Some(base_url) = &cli.base_url {
        cfg.model.base_url = base_url.clone();
    }
    if let Some(env) = &cli.api_key_env {
        cfg.model.api_key_env = env.clone();
    }
    if let Some(file) = &cli.api_key_file {
        cfg.model.api_key_file = file.clone();
    }
    cfg.apply_defaults();
    cfg.validate()
}

fn resolve_task(cli: &Cli, cfg: &Config) -> Result<String, AgentError> {
    let task = if let Some(task) = &cli.task {
        task.clone()
    } else if let Some(path) = &cli.task_file {
        fs::read_to_string(path)
            .map_err(|e| AgentError::config(format!("read task file {}: {e}", path.display())))?
    } else {
        cfg.task.clone()
    };
    Ok(task.trim().to_string())
}

async fn run(cli: Cli) -> Result<(), AgentError> {
    let mut cfg = match &cli.config {
        Some(path) => Config::load(path)?,
        None => Config::builtin()?,
    };
    apply_overrides(&mut cfg, &cli)?;
    let task = resolve_task(&cli, &cfg)?;

    let key = secrets::resolve_api_key(&cfg)?;
    let key_source = key.source.clone();
    let client = OpenAIClient::new(
        &cfg.model.base_url,
        key,
        cfg.model.timeout_seconds,
        cfg.model.max_retries(),
        &cfg.user_agent,
    )?;
    let provider: Arc<dyn Provider> = Arc::new(client);
    let mut agent = Agent::new(cfg, provider)?;
    let mut resume_warning = None;
    if !cli.new_session
        && let Some(session) = agent.latest_session()
    {
        match agent.load_session(&session) {
            Ok(()) => {
                // Explicit CLI overrides win over the model stored in a session.
                if let Some(model) = &cli.model {
                    agent.config.model.model = model.trim().to_string();
                }
                if let Some(base_url) = &cli.base_url {
                    agent.config.model.base_url = base_url.trim().trim_end_matches('/').to_string();
                }
            }
            Err(err) => {
                resume_warning = Some(format!(
                    "Could not resume session {}: {err}. Started a fresh session.",
                    session.session_id
                ));
            }
        }
    }

    let health = agent.policy_client().health().await;
    let (daemon_label, offline) = match health {
        Ok(h) => {
            let label = if h.version.trim().is_empty() {
                "ok".to_string()
            } else {
                format!("ok {}", h.version.trim())
            };
            (label, None)
        }
        Err(err) => ("offline".to_string(), Some(err.to_string())),
    };

    let color = !cli.no_color && std::env::var_os("NO_COLOR").is_none();
    let mut app = App::new(
        agent,
        UiOptions {
            key_source,
            daemon_label,
            color,
            initial_input: task,
        },
    );
    if let Some(msg) = offline {
        app.push_notice(
            format!("rodentd unavailable: {msg}. Tool calls will fail until it is running."),
            true,
        );
    }
    if let Some(msg) = resume_warning {
        app.push_notice(msg, true);
    }
    ui::run_tui(app).await
}

#[tokio::main]
async fn main() -> ExitCode {
    let cli = Cli::parse();
    if !std::io::stdout().is_terminal() || !std::io::stdin().is_terminal() {
        eprintln!(
            "rodent-agent: the interactive TUI requires a terminal (stdout/stdin is not a TTY)"
        );
        return ExitCode::from(2);
    }
    match run(cli).await {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("rodent-agent: {err}");
            ExitCode::from(1)
        }
    }
}
