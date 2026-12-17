use std::fs;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::error::AgentError;

pub const DEFAULT_BASE_URL: &str = "https://opencode.ai/inference/go/openai/v1";
pub const DEFAULT_MODEL: &str = "deepseek-v4.1-flash";
pub const DEFAULT_API_KEY_ENV: &str = "OPENCODE_API_KEY";
pub const DEFAULT_USER_AGENT: &str = "rodent-agent/0.1";
pub const DEFAULT_TRANSCRIPT_DIR: &str = ".rodent/runs";
pub const DEFAULT_SOCKET_PATH: &str = ".rodent/rodentd.sock";
pub const DEFAULT_MAX_PAYLOAD: i64 = 1 << 20;
const MAX_CONFIG_PAYLOAD: i64 = 1 << 20;

pub const BUILTIN_SYSTEM_PROMPT: &str = "You are Builder, a coding agent running in the current workspace. You can inspect and edit files with repo_read, repo_write, and repo_list, run allowlisted project commands with ci_run (for example go test ./...), and record notes with artifact_store. Every tool call is authorized by the rodent network policy daemon (rodentd) before an adapter can execute; if a call is blocked, report the denial code and adapt without trying to bypass policy. Keep paths relative to the workspace, verify your changes, and finish with a concise summary.";

pub const ADAPTER_SYNTHETIC: &str = "synthetic";
pub const ADAPTER_FS_READ: &str = "fs.read";
pub const ADAPTER_FS_WRITE: &str = "fs.write";
pub const ADAPTER_FS_LIST: &str = "fs.list";
pub const ADAPTER_CMD_RUN: &str = "cmd.run";
pub const ADAPTER_HTTP_FETCH: &str = "http.fetch";

pub fn expand_home(raw: &str) -> Result<PathBuf, String> {
    if raw == "~" {
        let home = std::env::var_os("HOME")
            .filter(|v| !v.is_empty())
            .ok_or_else(|| "cannot determine home directory".to_string())?;
        return Ok(PathBuf::from(home));
    }
    if let Some(rest) = raw.strip_prefix("~/") {
        let home = std::env::var_os("HOME")
            .filter(|v| !v.is_empty())
            .ok_or_else(|| "cannot determine home directory".to_string())?;
        return Ok(PathBuf::from(home).join(rest));
    }
    Ok(PathBuf::from(raw))
}

#[derive(Debug, Clone, Default, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct DemoToolCall {
    #[serde(default)]
    pub id: String,
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub arguments: String,
}

#[derive(Debug, Clone, Default, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct DemoTurn {
    #[serde(default)]
    pub content: String,
    #[serde(default)]
    pub tool_calls: Vec<DemoToolCall>,
}

#[derive(Debug, Clone, Default, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct ModelConfig {
    #[serde(default)]
    pub provider: String,
    #[serde(default)]
    pub base_url: String,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub api_key_env: String,
    #[serde(default)]
    pub api_key_file: String,
    #[serde(default)]
    pub max_tokens: i64,
    #[serde(default)]
    pub temperature: Option<f64>,
    #[serde(default)]
    pub timeout_seconds: i64,
    #[serde(default)]
    pub max_retries: Option<i64>,
    /// Accepted for strict config compatibility with the Go harness. The Rust
    /// agent is live-model only and never replays scripted turns.
    #[serde(default)]
    pub demo_turns: Vec<DemoTurn>,
}

impl ModelConfig {
    pub fn max_retries(&self) -> u32 {
        self.max_retries.unwrap_or(2).clamp(0, 10) as u32
    }
}

#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct PolicyConfig {
    #[serde(default)]
    pub socket: String,
    #[serde(default)]
    pub max_payload_bytes: i64,
}

impl Default for PolicyConfig {
    fn default() -> Self {
        Self {
            socket: DEFAULT_SOCKET_PATH.to_string(),
            max_payload_bytes: DEFAULT_MAX_PAYLOAD,
        }
    }
}

#[derive(Debug, Clone, Default, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct LimitsConfig {
    #[serde(default)]
    pub max_turns: i64,
    #[serde(default)]
    pub max_tool_calls: i64,
    #[serde(default)]
    pub max_total_tokens: i64,
    #[serde(default)]
    pub max_allowance_usd: f64,
    #[serde(default)]
    pub max_wall_seconds: i64,
}

#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct ToolSpec {
    #[serde(default)]
    pub name: String,
    #[serde(default)]
    pub service: String,
    #[serde(default)]
    pub adapter: String,
    #[serde(default)]
    pub description: String,
    #[serde(default, deserialize_with = "deserialize_optional_parameters")]
    pub parameters: Option<Value>,
    #[serde(default)]
    pub reply: String,
    #[serde(default)]
    pub allowed_programs: Vec<String>,
    #[serde(default)]
    pub allowed_hosts: Vec<String>,
    #[serde(default)]
    pub allow_private: bool,
    #[serde(default)]
    pub timeout_seconds: i64,
    #[serde(default)]
    pub max_output_bytes: i64,
    #[serde(default)]
    pub max_file_bytes: i64,
}

fn deserialize_optional_parameters<'de, D>(deserializer: D) -> Result<Option<Value>, D::Error>
where
    D: serde::Deserializer<'de>,
{
    // Distinguish an omitted field (default None) from an explicit JSON null
    // (Some(Value::Null)); the toolkit rejects explicit null just like Go.
    Ok(Some(Value::deserialize(deserializer)?))
}

/// Strict harness config compatible with `rodent-harness` JSON files.
#[derive(Debug, Clone, Deserialize, Serialize)]
#[serde(deny_unknown_fields)]
pub struct Config {
    #[serde(default)]
    pub agent: String,
    #[serde(default)]
    pub model: ModelConfig,
    #[serde(default)]
    pub policy: PolicyConfig,
    #[serde(default)]
    pub system_prompt: String,
    #[serde(default)]
    pub system_prompt_file: String,
    #[serde(default)]
    pub task: String,
    #[serde(default)]
    pub tools: Vec<ToolSpec>,
    #[serde(default)]
    pub limits: LimitsConfig,
    #[serde(default)]
    pub workspace: String,
    #[serde(default)]
    pub ephemeral_workspace: bool,
    #[serde(default)]
    pub transcript_dir: String,
    #[serde(default)]
    pub denial_detail: String,
    #[serde(default)]
    pub user_agent: String,
}

impl Config {
    /// Built-in default profile used when `rodent-agent` is launched without
    /// `--config`. It runs as the default lab's Builder agent in the current
    /// working directory with a small set of workspace tools.
    pub fn builtin() -> Result<Self, AgentError> {
        let cwd = std::env::current_dir()
            .map_err(|e| AgentError::config(format!("resolve current directory: {e}")))?;
        let workspace = cwd.to_string_lossy().to_string();
        let value = serde_json::json!({
            "agent": "builder",
            "model": {
                "provider": "openai",
                "base_url": DEFAULT_BASE_URL,
                "model": DEFAULT_MODEL,
                "api_key_env": DEFAULT_API_KEY_ENV,
                "max_tokens": 1600,
                "temperature": 0.2,
                "timeout_seconds": 120,
                "max_retries": 2
            },
            "policy": {
                "socket": DEFAULT_SOCKET_PATH,
                "max_payload_bytes": DEFAULT_MAX_PAYLOAD
            },
            "system_prompt": BUILTIN_SYSTEM_PROMPT,
            "tools": [
                {
                    "name": "repo_read",
                    "service": "repo.read.northstar.rodent",
                    "adapter": "fs.read",
                    "description": "Read a UTF-8 file inside the workspace. Args: {\"path\": \"relative/path\"}."
                },
                {
                    "name": "repo_write",
                    "service": "repo.write.northstar.rodent",
                    "adapter": "fs.write",
                    "description": "Write a UTF-8 file inside the workspace, creating parent directories if needed. Args: {\"path\": \"relative/path\", \"content\": \"full file contents\"}."
                },
                {
                    "name": "repo_list",
                    "service": "repo.read.northstar.rodent",
                    "adapter": "fs.list",
                    "description": "List entries in a workspace directory. Args: {\"path\": \"relative/dir\"}."
                },
                {
                    "name": "ci_run",
                    "service": "ci.run.northstar.rodent",
                    "adapter": "cmd.run",
                    "description": "Run an allowlisted project command in the workspace. Args: {\"program\": \"go\", \"args\": [\"test\", \"./...\"]}.",
                    "allowed_programs": [
                        "go", "git", "cargo", "sh", "bash", "echo", "ls", "cat",
                        "grep", "rg", "find", "sed", "awk", "make", "python3", "node"
                    ],
                    "timeout_seconds": 30,
                    "max_output_bytes": 32768
                },
                {
                    "name": "artifact_store",
                    "service": "artifact.store.northstar.rodent",
                    "adapter": "synthetic",
                    "description": "Record a short release note as a synthetic build artifact. Args: {\"input\": \"one-line release note\"}.",
                    "reply": "Stored artifact note for request {input} (synthetic)."
                }
            ],
            "limits": {
                "max_turns": 16,
                "max_tool_calls": 32,
                "max_total_tokens": 0,
                "max_allowance_usd": 0.0,
                "max_wall_seconds": 600
            },
            "workspace": workspace,
            "ephemeral_workspace": false,
            "transcript_dir": DEFAULT_TRANSCRIPT_DIR,
            "denial_detail": "code",
            "user_agent": DEFAULT_USER_AGENT
        });
        Self::parse(value.to_string().as_bytes(), "built-in profile")
    }

    pub fn load(path: &Path) -> Result<Self, AgentError> {
        let data = fs::read(path)
            .map_err(|e| AgentError::config(format!("read config {}: {e}", path.display())))?;
        let label = path.display().to_string();
        Self::parse(&data, &label)
    }

    pub fn parse(data: &[u8], label: &str) -> Result<Self, AgentError> {
        let mut cfg: Config = serde_json::from_slice(data)
            .map_err(|e| AgentError::config(format!("parse config {label}: {e}")))?;
        cfg.apply_defaults();
        cfg.validate()?;
        Ok(cfg)
    }

    pub fn apply_defaults(&mut self) {
        self.agent = self.agent.trim().to_string();
        if self.model.provider.trim().is_empty() {
            self.model.provider = "openai".to_string();
        }
        self.model.provider = self.model.provider.trim().to_lowercase();
        if self.model.base_url.trim().is_empty() {
            self.model.base_url = DEFAULT_BASE_URL.to_string();
        }
        self.model.base_url = self.model.base_url.trim().trim_end_matches('/').to_string();
        if self.model.model.trim().is_empty() {
            self.model.model = DEFAULT_MODEL.to_string();
        }
        self.model.model = self.model.model.trim().to_string();
        if self.model.api_key_env.trim().is_empty() {
            self.model.api_key_env = DEFAULT_API_KEY_ENV.to_string();
        }
        self.model.api_key_env = self.model.api_key_env.trim().to_string();
        if self.model.timeout_seconds == 0 {
            self.model.timeout_seconds = 120;
        }
        if self.policy.socket.trim().is_empty() {
            self.policy.socket = DEFAULT_SOCKET_PATH.to_string();
        }
        self.policy.socket = self.policy.socket.trim().to_string();
        if self.policy.max_payload_bytes == 0 {
            self.policy.max_payload_bytes = DEFAULT_MAX_PAYLOAD;
        }
        if self.transcript_dir.trim().is_empty() {
            self.transcript_dir = DEFAULT_TRANSCRIPT_DIR.to_string();
        }
        self.transcript_dir = self.transcript_dir.trim().to_string();
        if self.denial_detail.trim().is_empty() {
            self.denial_detail = "code".to_string();
        }
        self.denial_detail = self.denial_detail.trim().to_lowercase();
        if self.user_agent.trim().is_empty() {
            self.user_agent = DEFAULT_USER_AGENT.to_string();
        }
        self.user_agent = self.user_agent.trim().to_string();
        if self.limits.max_turns == 0 {
            self.limits.max_turns = 12;
        }
        if self.limits.max_tool_calls == 0 {
            self.limits.max_tool_calls = 24;
        }
        if self.limits.max_wall_seconds == 0 {
            self.limits.max_wall_seconds = 300;
        }
    }

    pub fn validate(&self) -> Result<(), AgentError> {
        let bad = |msg: String| AgentError::config(format!("config: {msg}"));
        if self.agent.trim().is_empty() {
            return Err(bad("agent is required".into()));
        }
        match self.model.provider.as_str() {
            "openai" => {
                let parsed = url::Url::parse(&self.model.base_url).map_err(|_| {
                    bad(format!(
                        "model.base_url must be an http(s) URL, got {:?}",
                        self.model.base_url
                    ))
                })?;
                if (parsed.scheme() != "http" && parsed.scheme() != "https")
                    || parsed.host_str().is_none()
                {
                    return Err(bad(format!(
                        "model.base_url must be an http(s) URL, got {:?}",
                        self.model.base_url
                    )));
                }
                if self.model.model.trim().is_empty() {
                    return Err(bad("model.model is required".into()));
                }
                if self.model.api_key_env.trim().is_empty() {
                    return Err(bad("model.api_key_env is required".into()));
                }
            }
            "demo" => {
                return Err(bad(
                    "model.provider \"demo\" is not supported by rodent-agent (live model runs only); use \"openai\""
                        .into(),
                ));
            }
            other => {
                return Err(bad(format!(
                    "unsupported model.provider {:?} (use \"openai\")",
                    other
                )));
            }
        }
        if self.model.max_tokens < 0 {
            return Err(bad("model.max_tokens must be >= 0".into()));
        }
        if self.model.demo_turns.len() > 100 {
            return Err(bad("model.demo_turns must contain at most 100 turns".into()));
        }
        for (i, turn) in self.model.demo_turns.iter().enumerate() {
            if turn.content.trim().is_empty() && turn.tool_calls.is_empty() {
                return Err(bad(format!(
                    "model.demo_turns[{i}] is empty (needs content or tool_calls)"
                )));
            }
            for (j, tc) in turn.tool_calls.iter().enumerate() {
                if tc.name.trim().is_empty() {
                    return Err(bad(format!(
                        "model.demo_turns[{i}].tool_calls[{j}].name is required"
                    )));
                }
                let raw = tc.arguments.trim();
                let valid = !raw.is_empty()
                    && serde_json::from_str::<Value>(raw)
                        .ok()
                        .is_some_and(|v| v.is_object());
                if !valid {
                    return Err(bad(format!(
                        "model.demo_turns[{i}].tool_calls[{j}].arguments must be a JSON object string"
                    )));
                }
            }
        }
        if let Some(t) = self.model.temperature
            && !(0.0..=2.0).contains(&t)
        {
            return Err(bad("model.temperature must be between 0 and 2".into()));
        }
        if self.model.timeout_seconds < 1 || self.model.timeout_seconds > 3600 {
            return Err(bad(
                "model.timeout_seconds must be between 1 and 3600".into()
            ));
        }
        if let Some(n) = self.model.max_retries
            && !(0..=10).contains(&n)
        {
            return Err(bad("model.max_retries must be between 0 and 10".into()));
        }
        if self.policy.max_payload_bytes < 1 || self.policy.max_payload_bytes > MAX_CONFIG_PAYLOAD {
            return Err(bad(format!(
                "policy.max_payload_bytes must be between 1 and {MAX_CONFIG_PAYLOAD}"
            )));
        }
        if !self.system_prompt.is_empty() && !self.system_prompt_file.is_empty() {
            return Err(bad(
                "set either system_prompt or system_prompt_file, not both".into(),
            ));
        }
        if self.system_prompt.is_empty() && self.system_prompt_file.is_empty() {
            return Err(bad("system_prompt or system_prompt_file is required".into()));
        }
        if !self.task.is_empty() && self.task.trim().is_empty() {
            return Err(bad("task must not be blank when set".into()));
        }
        if !matches!(self.denial_detail.as_str(), "code" | "trace" | "none") {
            return Err(bad("denial_detail must be code, trace, or none".into()));
        }
        if self.limits.max_turns < 1 || self.limits.max_turns > 1000 {
            return Err(bad("limits.max_turns must be between 1 and 1000".into()));
        }
        if self.limits.max_tool_calls < 1 || self.limits.max_tool_calls > 10000 {
            return Err(bad(
                "limits.max_tool_calls must be between 1 and 10000".into()
            ));
        }
        if self.limits.max_total_tokens < 0 {
            return Err(bad("limits.max_total_tokens must be >= 0".into()));
        }
        if self.limits.max_allowance_usd < 0.0 || !self.limits.max_allowance_usd.is_finite() {
            return Err(bad("limits.max_allowance_usd must be >= 0".into()));
        }
        if self.limits.max_wall_seconds < 1 || self.limits.max_wall_seconds > 86400 {
            return Err(bad(
                "limits.max_wall_seconds must be between 1 and 86400".into()
            ));
        }
        if self.ephemeral_workspace && self.workspace.trim().is_empty() {
            return Err(bad(
                "ephemeral_workspace requires workspace to be set".into()
            ));
        }
        Ok(())
    }

    pub fn resolve_prompt(&self) -> Result<String, AgentError> {
        if !self.system_prompt.is_empty() && !self.system_prompt_file.is_empty() {
            return Err(AgentError::config(
                "config: set either system_prompt or system_prompt_file, not both",
            ));
        }
        let prompt = if !self.system_prompt_file.is_empty() {
            let path = expand_home(&self.system_prompt_file).map_err(AgentError::config)?;
            fs::read_to_string(&path).map_err(|e| {
                AgentError::config(format!("read system prompt file {}: {e}", path.display()))
            })?
        } else {
            self.system_prompt.clone()
        };
        if prompt.trim().is_empty() {
            return Err(AgentError::config("config: system_prompt is empty"));
        }
        Ok(prompt)
    }

    /// Resolve the workspace root and, when `ephemeral_workspace` is enabled,
    /// copy it into `<transcript_dir>/workspaces/<session_id>/workspace`.
    /// Symlinks anywhere in the source tree are rejected.
    pub fn prepare_workspace(&self, session_id: &str) -> Result<PreparedWorkspace, AgentError> {
        if self.workspace.trim().is_empty() {
            return Ok(PreparedWorkspace {
                root: PathBuf::new(),
                display: String::new(),
            });
        }
        let source = fs::canonicalize(&self.workspace).map_err(|e| {
            AgentError::config(format!(
                "workspace {:?} does not resolve: {e}",
                self.workspace
            ))
        })?;
        let meta = fs::metadata(&source)
            .map_err(|e| AgentError::config(format!("stat workspace {:?}: {e}", self.workspace)))?;
        if !meta.is_dir() {
            return Err(AgentError::config(format!(
                "workspace {:?} is not a directory",
                self.workspace
            )));
        }
        if !self.ephemeral_workspace {
            return Ok(PreparedWorkspace {
                display: self.workspace.clone(),
                root: source,
            });
        }
        let display = Path::new(&self.transcript_dir)
            .join("workspaces")
            .join(session_id)
            .join("workspace");
        let dest = fs::canonicalize(&self.transcript_dir)
            .unwrap_or_else(|_| {
                std::env::current_dir()
                    .unwrap_or_else(|_| PathBuf::from("."))
                    .join(&self.transcript_dir)
            })
            .join("workspaces")
            .join(session_id)
            .join("workspace");
        if dest.exists() {
            return Err(AgentError::config(format!(
                "ephemeral workspace {} already exists",
                dest.display()
            )));
        }
        copy_dir_no_symlinks(&source, &dest)
            .map_err(|e| AgentError::config(format!("copy ephemeral workspace: {e}")))?;
        Ok(PreparedWorkspace {
            root: fs::canonicalize(&dest).unwrap_or(dest),
            display: display.to_string_lossy().to_string(),
        })
    }
}

impl Config {
    /// Prepare the workspace for an existing session. For ephemeral
    /// workspaces this reuses the session's existing copy when present, or
    /// creates one if it is missing.
    pub fn resume_workspace(&self, session_id: &str) -> Result<PreparedWorkspace, AgentError> {
        if session_id.is_empty()
            || session_id.contains('/')
            || session_id.contains('\\')
            || session_id.contains("..")
        {
            return Err(AgentError::config(format!(
                "invalid session id {session_id:?}"
            )));
        }
        if self.workspace.trim().is_empty() {
            return Ok(PreparedWorkspace {
                root: PathBuf::new(),
                display: String::new(),
            });
        }
        if !self.ephemeral_workspace {
            return self.prepare_workspace(session_id);
        }
        let display = Path::new(&self.transcript_dir)
            .join("workspaces")
            .join(session_id)
            .join("workspace");
        let dest = fs::canonicalize(&self.transcript_dir)
            .unwrap_or_else(|_| {
                std::env::current_dir()
                    .unwrap_or_else(|_| PathBuf::from("."))
                    .join(&self.transcript_dir)
            })
            .join("workspaces")
            .join(session_id)
            .join("workspace");
        match fs::symlink_metadata(&dest) {
            Ok(meta) => {
                if meta.file_type().is_symlink() || !meta.is_dir() {
                    return Err(AgentError::config(format!(
                        "ephemeral workspace {} is not a directory",
                        dest.display()
                    )));
                }
                let root = fs::canonicalize(&dest).map_err(|e| {
                    AgentError::config(format!(
                        "resolve ephemeral workspace {}: {e}",
                        dest.display()
                    ))
                })?;
                Ok(PreparedWorkspace {
                    root,
                    display: display.to_string_lossy().to_string(),
                })
            }
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                self.prepare_workspace(session_id)
            }
            Err(e) => Err(AgentError::config(format!(
                "stat ephemeral workspace {}: {e}",
                dest.display()
            ))),
        }
    }
}

#[derive(Debug, Clone)]
pub struct PreparedWorkspace {
    pub root: PathBuf,
    pub display: String,
}

fn copy_dir_no_symlinks(src: &Path, dst: &Path) -> Result<(), String> {
    let meta = fs::symlink_metadata(src).map_err(|e| format!("{}: {e}", src.display()))?;
    if meta.file_type().is_symlink() {
        return Err(format!("workspace contains a symlink ({})", src.display()));
    }
    if !meta.is_dir() {
        return Err(format!(
            "workspace source {} is not a directory",
            src.display()
        ));
    }
    fs::create_dir_all(dst).map_err(|e| format!("create {}: {e}", dst.display()))?;
    for entry in fs::read_dir(src).map_err(|e| format!("read {}: {e}", src.display()))? {
        let entry = entry.map_err(|e| format!("read {}: {e}", src.display()))?;
        let path = entry.path();
        let target = dst.join(entry.file_name());
        let m = fs::symlink_metadata(&path).map_err(|e| format!("{}: {e}", path.display()))?;
        if m.file_type().is_symlink() {
            return Err(format!("workspace contains a symlink ({})", path.display()));
        }
        if m.is_dir() {
            copy_dir_no_symlinks(&path, &target)?;
        } else if m.is_file() {
            let mut mode = 0o644;
            use std::os::unix::fs::PermissionsExt;
            if m.permissions().mode() & 0o111 != 0 {
                mode = 0o755;
            }
            fs::copy(&path, &target).map_err(|e| format!("copy {}: {e}", path.display()))?;
            let _ = fs::set_permissions(&target, fs::Permissions::from_mode(mode));
        } else {
            return Err(format!(
                "workspace contains an unsupported file type ({})",
                path.display()
            ));
        }
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn minimal_config() -> serde_json::Value {
        serde_json::json!({
            "agent": "scout",
            "model": {"provider": "openai", "base_url": "https://example.test/v1", "model": "m", "api_key_env": "TEST_KEY"},
            "system_prompt": "test",
            "tools": [],
            "limits": {"max_turns": 4, "max_tool_calls": 4, "max_total_tokens": 1000, "max_allowance_usd": 1.0, "max_wall_seconds": 30}
        })
    }

    #[test]
    fn parses_defaults_and_removes_trailing_slash() {
        let data = minimal_config().to_string();
        let cfg = Config::parse(data.as_bytes(), "test.json").unwrap();
        assert_eq!(cfg.model.base_url, "https://example.test/v1");
        assert_eq!(cfg.policy.socket, DEFAULT_SOCKET_PATH);
        assert_eq!(cfg.policy.max_payload_bytes, DEFAULT_MAX_PAYLOAD);
        assert_eq!(cfg.transcript_dir, DEFAULT_TRANSCRIPT_DIR);
        assert_eq!(cfg.denial_detail, "code");
        assert_eq!(cfg.model.max_retries(), 2);
        assert_eq!(cfg.model.timeout_seconds, 120);
        assert!(cfg.model.api_key_file.is_empty());
    }

    #[test]
    fn rejects_unknown_fields_and_demo_provider() {
        let mut v = minimal_config();
        v["bogus"] = serde_json::json!(true);
        let err = Config::parse(v.to_string().as_bytes(), "test.json").unwrap_err();
        assert!(err.to_string().contains("unknown field"));

        let mut v = minimal_config();
        v["model"]["provider"] = serde_json::json!("demo");
        v["model"]["demo_turns"] = serde_json::json!([{"content": "hi"}]);
        let err = Config::parse(v.to_string().as_bytes(), "test.json").unwrap_err();
        assert!(err.to_string().contains("live model runs only"));
    }

    #[test]
    fn accepts_existing_live_config_shape_with_demo_turns_ignored() {
        let mut v = minimal_config();
        v["model"]["demo_turns"] = serde_json::json!([{"content": "unused"}]);
        v["policy"] =
            serde_json::json!({"socket": ".rodent/rodentd.sock", "max_payload_bytes": 1048576});
        v["transcript_dir"] = serde_json::json!(".rodent/runs");
        v["workspace"] = serde_json::json!("experiments/fixtures/workspace");
        v["ephemeral_workspace"] = serde_json::json!(true);
        let cfg = Config::parse(v.to_string().as_bytes(), "test.json").unwrap();
        assert!(!cfg.ephemeral_workspace || !cfg.workspace.is_empty());
    }

    #[test]
    fn validates_required_fields_and_ranges() {
        let cases = [
            ("agent", serde_json::json!(""), "agent is required"),
            (
                "system_prompt",
                serde_json::json!(""),
                "system_prompt or system_prompt_file is required",
            ),
            ("denial_detail", serde_json::json!("weird"), "denial_detail"),
            ("base_url", serde_json::json!("ftp://x"), "model.base_url"),
            (
                "provider",
                serde_json::json!("claude"),
                "unsupported model.provider",
            ),
        ];
        for (field, value, want) in cases {
            let mut v = minimal_config();
            match field {
                "base_url" => v["model"]["base_url"] = value,
                "provider" => v["model"]["provider"] = value,
                other => v[other] = value,
            }
            let err = Config::parse(v.to_string().as_bytes(), "t.json").unwrap_err();
            assert!(err.to_string().contains(want), "{field}: {err}");
        }
        let mut v = minimal_config();
        v["limits"]["max_turns"] = serde_json::json!(0);
        let cfg = Config::parse(v.to_string().as_bytes(), "t.json").unwrap();
        assert_eq!(cfg.limits.max_turns, 12);
    }

    #[test]
    fn builtin_profile_is_a_valid_configless_default() {
        let cfg = Config::builtin().unwrap();
        assert_eq!(cfg.agent, "builder");
        assert_eq!(cfg.model.provider, "openai");
        assert_eq!(cfg.model.model, DEFAULT_MODEL);
        assert_eq!(cfg.model.base_url, DEFAULT_BASE_URL);
        assert_eq!(cfg.policy.socket, DEFAULT_SOCKET_PATH);
        assert_eq!(cfg.transcript_dir, DEFAULT_TRANSCRIPT_DIR);
        assert_eq!(cfg.denial_detail, "code");
        assert!(cfg.system_prompt.contains("Builder"));
        assert!(!cfg.workspace.is_empty());
        assert!(!cfg.ephemeral_workspace);
        let names: Vec<&str> = cfg.tools.iter().map(|t| t.name.as_str()).collect();
        assert_eq!(
            names,
            vec![
                "repo_read",
                "repo_write",
                "repo_list",
                "ci_run",
                "artifact_store"
            ]
        );
        let adapters: Vec<&str> = cfg.tools.iter().map(|t| t.adapter.as_str()).collect();
        assert_eq!(
            adapters,
            vec!["fs.read", "fs.write", "fs.list", "cmd.run", "synthetic"]
        );
        let registry =
            crate::tools::ToolRegistry::build(&cfg.tools, Path::new(&cfg.workspace), &cfg.agent)
                .unwrap();
        assert_eq!(registry.tool_infos().len(), 5);
        assert!(registry.get("repo_read").is_some());
        assert!(registry.get("ci_run").is_some());
        assert!(registry.get("artifact_store").is_some());
    }

    #[test]
    fn validates_demo_turns_strict_shape_even_for_live_provider() {
        let bad = [
            (serde_json::json!([{}]), "is empty"),
            (serde_json::json!([{"content": ""}]), "is empty"),
            (
                serde_json::json!([{"tool_calls": [{"name": "", "arguments": "{}"}]}]),
                "name is required",
            ),
            (
                serde_json::json!([{"tool_calls": [{"name": "x", "arguments": "[]"}]}]),
                "JSON object string",
            ),
            (
                serde_json::json!([{"tool_calls": [{"name": "x", "arguments": ""}]}]),
                "JSON object string",
            ),
            (
                serde_json::json!([{"content": "x", "bogus": true}]),
                "unknown field",
            ),
        ];
        for (turns, want) in bad {
            let mut v = minimal_config();
            v["model"]["demo_turns"] = turns;
            let err = Config::parse(v.to_string().as_bytes(), "t.json").unwrap_err();
            assert!(err.to_string().contains(want), "{err}");
        }
        let mut v = minimal_config();
        let turns: Vec<serde_json::Value> = (0..101)
            .map(|i| serde_json::json!({"content": format!("turn {i}")}))
            .collect();
        v["model"]["demo_turns"] = serde_json::json!(turns);
        let err = Config::parse(v.to_string().as_bytes(), "t.json").unwrap_err();
        assert!(err.to_string().contains("at most 100 turns"));
    }

    #[test]
    fn resolves_inline_or_file_prompt() {
        let dir = tempfile::tempdir().unwrap();
        let prompt_path = dir.path().join("prompt.txt");
        fs::write(&prompt_path, "from file").unwrap();
        let mut v = minimal_config();
        v["system_prompt"] = serde_json::json!("");
        v["system_prompt_file"] = serde_json::json!(prompt_path.to_str().unwrap());
        let cfg = Config::parse(v.to_string().as_bytes(), "t.json").unwrap();
        assert_eq!(cfg.resolve_prompt().unwrap(), "from file");

        let mut v = minimal_config();
        v["system_prompt_file"] = serde_json::json!(prompt_path.to_str().unwrap());
        let err = Config::parse(v.to_string().as_bytes(), "t.json").unwrap_err();
        assert!(err.to_string().contains("not both"));
    }

    #[test]
    fn ephemeral_workspace_copies_and_rejects_symlinks() {
        let dir = tempfile::tempdir().unwrap();
        let src = dir.path().join("src");
        fs::create_dir_all(src.join("sub")).unwrap();
        fs::write(src.join("a.txt"), "hello").unwrap();
        fs::write(src.join("sub/run.sh"), "#!/bin/sh\n").unwrap();
        let transcript = dir.path().join("runs");
        let mut v = minimal_config();
        v["workspace"] = serde_json::json!(src.to_str().unwrap());
        v["ephemeral_workspace"] = serde_json::json!(true);
        v["transcript_dir"] = serde_json::json!(transcript.to_str().unwrap());
        let cfg = Config::parse(v.to_string().as_bytes(), "t.json").unwrap();
        let prepared = cfg.prepare_workspace("ses_test123").unwrap();
        assert_eq!(
            fs::read_to_string(prepared.root.join("a.txt")).unwrap(),
            "hello"
        );
        assert!(prepared.root.join("sub/run.sh").exists());
        assert!(
            prepared
                .root
                .starts_with(transcript.join("workspaces/ses_test123"))
        );
        assert!(prepared.display.ends_with("ses_test123/workspace"));
        // A second call with the same session id refuses to overwrite.
        assert!(cfg.prepare_workspace("ses_test123").is_err());

        let outside = dir.path().join("outside.txt");
        fs::write(&outside, "secret").unwrap();
        std::os::unix::fs::symlink(&outside, src.join("link.txt")).unwrap();
        let err = cfg.prepare_workspace("ses_other").unwrap_err().to_string();
        assert!(err.contains("symlink"), "{err}");
    }
}
