use std::collections::{HashMap, HashSet};
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::time::Duration;

use serde::de::DeserializeOwned;
use serde_json::{Value, json};
use tokio_util::sync::CancellationToken;

use crate::config::{
    ADAPTER_CMD_RUN, ADAPTER_FS_LIST, ADAPTER_FS_READ, ADAPTER_FS_WRITE, ADAPTER_HTTP_FETCH,
    ADAPTER_SYNTHETIC, ToolSpec,
};
use crate::error::AgentError;
use crate::provider::ToolSpec as ProviderToolSpec;

mod cmd;
mod fs_tools;
mod http;
mod synthetic;

pub const DEFAULT_MAX_OUTPUT: usize = 64 << 10;
pub const DEFAULT_MAX_FILE: usize = 256 << 10;
pub const DEFAULT_CMD_TIMEOUT_SECS: u64 = 10;
pub const DEFAULT_HTTP_TIMEOUT_SECS: u64 = 15;
pub const MAX_TIMEOUT_SECS: i64 = 300;
pub const MAX_OUTPUT_LIMIT: i64 = 16 << 20;
pub const MAX_FILE_LIMIT: i64 = 64 << 20;

const SYNTHETIC_SCHEMA: &str = r#"{"type":"object","properties":{"input":{"type":"string"}},"required":["input"],"additionalProperties":false}"#;
const FS_READ_SCHEMA: &str = r#"{"type":"object","properties":{"path":{"type":"string"}},"required":["path"],"additionalProperties":false}"#;
const FS_WRITE_SCHEMA: &str = r#"{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}"#;
const FS_LIST_SCHEMA: &str =
    r#"{"type":"object","properties":{"path":{"type":"string"}},"additionalProperties":false}"#;
const CMD_RUN_SCHEMA: &str = r#"{"type":"object","properties":{"program":{"type":"string"},"args":{"type":"array","items":{"type":"string"}}},"required":["program"],"additionalProperties":false}"#;
const HTTP_FETCH_SCHEMA: &str = r#"{"type":"object","properties":{"url":{"type":"string"},"method":{"type":"string","enum":["GET","POST"]},"body":{"type":"string"}},"required":["url"],"additionalProperties":false}"#;

#[derive(Debug, Clone)]
pub struct ExecResult {
    pub output: String,
    pub summary: String,
}

impl ExecResult {
    pub fn bytes(&self) -> usize {
        self.output.len()
    }
}

#[derive(Debug, Clone)]
pub enum Adapter {
    Synthetic {
        reply: String,
    },
    FsRead {
        max_file: usize,
    },
    FsWrite {
        max_file: usize,
    },
    FsList,
    CmdRun {
        allowed_programs: HashSet<String>,
        timeout: Duration,
        max_output: usize,
    },
    HttpFetch {
        allowed_hosts: Vec<http::HostRule>,
        allow_private: bool,
        timeout: Duration,
        max_output: usize,
    },
}

#[derive(Debug, Clone)]
pub struct Tool {
    pub name: String,
    pub service: String,
    pub description: String,
    pub parameters: Value,
    pub adapter: Adapter,
    pub workspace: PathBuf,
    pub agent: String,
}

#[derive(Debug, Clone)]
pub struct ToolRegistry {
    tools: HashMap<String, Arc<Tool>>,
    specs: Vec<ProviderToolSpec>,
    infos: Vec<(String, String, String)>,
}

impl ToolRegistry {
    pub fn build(specs: &[ToolSpec], workspace: &Path, agent: &str) -> Result<Self, AgentError> {
        let mut tools = HashMap::new();
        let mut provider_specs = Vec::with_capacity(specs.len());
        let mut infos = Vec::with_capacity(specs.len());
        let workspace_ready = if workspace.as_os_str().is_empty() {
            None
        } else {
            let canonical = std::fs::canonicalize(workspace).map_err(|e| {
                AgentError::config(format!(
                    "workspace {:?} is invalid: {e}",
                    workspace.display()
                ))
            })?;
            let meta = std::fs::metadata(&canonical)
                .map_err(|e| AgentError::config(format!("stat workspace: {e}")))?;
            if !meta.is_dir() {
                return Err(AgentError::config(format!(
                    "workspace {:?} is not a directory",
                    workspace.display()
                )));
            }
            Some(canonical)
        };

        for (i, spec) in specs.iter().enumerate() {
            let service = spec.service.trim().to_string();
            if service.is_empty() {
                return Err(AgentError::config(format!(
                    "tool spec {i}: service is required"
                )));
            }
            let adapter_name = spec.adapter.trim().to_string();
            let name = if spec.name.trim().is_empty() {
                derive_tool_name(&service)
            } else {
                spec.name.trim().to_string()
            };
            if !valid_tool_name(&name) {
                return Err(AgentError::config(format!(
                    "tool spec {i} ({service}): invalid tool name {name:?}: must match ^[A-Za-z0-9_-]{{1,64}}$"
                )));
            }
            if tools.contains_key(&name) {
                return Err(AgentError::config(format!(
                    "tool spec {i}: duplicate tool name {name:?}"
                )));
            }
            let description = if spec.description.trim().is_empty() {
                service.clone()
            } else {
                spec.description.trim().to_string()
            };
            validate_tool_limits(&name, spec)?;
            let adapter = match adapter_name.as_str() {
                ADAPTER_SYNTHETIC => Adapter::Synthetic {
                    reply: spec.reply.clone(),
                },
                ADAPTER_FS_READ | ADAPTER_FS_WRITE | ADAPTER_FS_LIST => {
                    workspace_ready.clone().ok_or_else(|| {
                        AgentError::config(format!(
                            "tool spec {i} ({name}): workspace is required for fs.* and cmd.run tools"
                        ))
                    })?;
                    match adapter_name.as_str() {
                        ADAPTER_FS_READ => Adapter::FsRead {
                            max_file: if spec.max_file_bytes == 0 {
                                DEFAULT_MAX_FILE
                            } else {
                                spec.max_file_bytes as usize
                            },
                        },
                        ADAPTER_FS_WRITE => Adapter::FsWrite {
                            max_file: if spec.max_file_bytes == 0 {
                                DEFAULT_MAX_FILE
                            } else {
                                spec.max_file_bytes as usize
                            },
                        },
                        _ => Adapter::FsList,
                    }
                }
                ADAPTER_CMD_RUN => {
                    workspace_ready.clone().ok_or_else(|| {
                        AgentError::config(format!(
                            "tool spec {i} ({name}): workspace is required for fs.* and cmd.run tools"
                        ))
                    })?;
                    if spec.allowed_programs.is_empty() {
                        return Err(AgentError::config(format!(
                            "tool spec {i} ({name}): cmd.run requires a non-empty allowed_programs list"
                        )));
                    }
                    let mut programs = HashSet::new();
                    for program in &spec.allowed_programs {
                        validate_program_name(program).map_err(|e| {
                            AgentError::config(format!(
                                "tool spec {i} ({name}): invalid allowed_programs entry {program:?}: {e}"
                            ))
                        })?;
                        programs.insert(program.clone());
                    }
                    Adapter::CmdRun {
                        allowed_programs: programs,
                        timeout: timeout_duration(spec.timeout_seconds, DEFAULT_CMD_TIMEOUT_SECS),
                        max_output: output_limit(spec.max_output_bytes),
                    }
                }
                ADAPTER_HTTP_FETCH => {
                    let rules = http::HostRule::parse_list(&spec.allowed_hosts).map_err(|e| {
                        AgentError::config(format!("tool spec {i} ({name}): allowed_hosts: {e}"))
                    })?;
                    Adapter::HttpFetch {
                        allowed_hosts: rules,
                        allow_private: spec.allow_private,
                        timeout: timeout_duration(spec.timeout_seconds, DEFAULT_HTTP_TIMEOUT_SECS),
                        max_output: output_limit(spec.max_output_bytes),
                    }
                }
                other => {
                    return Err(AgentError::config(format!(
                        "tool spec {i} ({name}): unknown adapter {other:?} (want one of synthetic, fs.read, fs.write, fs.list, cmd.run, http.fetch)"
                    )));
                }
            };

            let parameters = if let Some(p) = &spec.parameters {
                if !p.is_object() {
                    return Err(AgentError::config(format!(
                        "tool spec {i} ({name}): parameters must be a JSON object"
                    )));
                }
                p.clone()
            } else {
                let raw = match adapter_name.as_str() {
                    ADAPTER_SYNTHETIC => SYNTHETIC_SCHEMA,
                    ADAPTER_FS_READ => FS_READ_SCHEMA,
                    ADAPTER_FS_WRITE => FS_WRITE_SCHEMA,
                    ADAPTER_FS_LIST => FS_LIST_SCHEMA,
                    ADAPTER_CMD_RUN => CMD_RUN_SCHEMA,
                    ADAPTER_HTTP_FETCH => HTTP_FETCH_SCHEMA,
                    _ => unreachable!(),
                };
                serde_json::from_str(raw).unwrap_or_else(|_| json!({"type":"object"}))
            };

            let tool = Arc::new(Tool {
                name: name.clone(),
                service: service.clone(),
                description: description.clone(),
                parameters: parameters.clone(),
                adapter,
                workspace: workspace_ready.clone().unwrap_or_default(),
                agent: agent.to_string(),
            });
            provider_specs.push(ProviderToolSpec {
                name: name.clone(),
                description: description.clone(),
                parameters,
            });
            infos.push((name.clone(), service.clone(), description));
            tools.insert(name, tool);
        }
        Ok(Self {
            tools,
            specs: provider_specs,
            infos,
        })
    }

    pub fn specs(&self) -> &[ProviderToolSpec] {
        &self.specs
    }

    pub fn get(&self, name: &str) -> Option<Arc<Tool>> {
        self.tools.get(name).cloned()
    }

    pub fn tool_infos(&self) -> Vec<(String, String, String)> {
        self.infos.clone()
    }
}

impl Tool {
    pub async fn execute(
        &self,
        args: &Value,
        cancel: &CancellationToken,
    ) -> Result<ExecResult, String> {
        if cancel.is_cancelled() {
            return Err("context canceled".into());
        }
        match &self.adapter {
            Adapter::Synthetic { reply } => {
                let payload = serde_json::to_string(args).unwrap_or_else(|_| "{}".into());
                Ok(synthetic::exec(reply, &self.name, &self.service, &payload))
            }
            Adapter::FsRead { max_file } => fs_tools::exec_read(args, &self.workspace, *max_file),
            Adapter::FsWrite { max_file } => fs_tools::exec_write(args, &self.workspace, *max_file),
            Adapter::FsList => fs_tools::exec_list(args, &self.workspace),
            Adapter::CmdRun {
                allowed_programs,
                timeout,
                max_output,
            } => {
                cmd::exec(
                    args,
                    &self.workspace,
                    allowed_programs,
                    *timeout,
                    *max_output,
                    cancel,
                )
                .await
            }
            Adapter::HttpFetch {
                allowed_hosts,
                allow_private,
                timeout,
                max_output,
            } => {
                http::exec(
                    args,
                    allowed_hosts,
                    *allow_private,
                    *timeout,
                    *max_output,
                    cancel,
                )
                .await
            }
        }
    }
}

fn derive_tool_name(service: &str) -> String {
    let mut out = String::new();
    for ch in service.chars() {
        match ch {
            'A'..='Z' | 'a'..='z' | '0'..='9' | '_' | '-' => out.push(ch),
            _ => out.push('_'),
        }
    }
    out
}

fn valid_tool_name(name: &str) -> bool {
    let len = name.len();
    (1..=64).contains(&len)
        && name
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-')
}

fn validate_tool_limits(name: &str, spec: &ToolSpec) -> Result<(), AgentError> {
    if spec.timeout_seconds < 0 || spec.timeout_seconds > MAX_TIMEOUT_SECS {
        return Err(AgentError::config(format!(
            "tool {name:?}: timeout_seconds must be between 0 and {MAX_TIMEOUT_SECS} (0 uses adapter default), got {}",
            spec.timeout_seconds
        )));
    }
    if spec.max_output_bytes < 0 || spec.max_output_bytes > MAX_OUTPUT_LIMIT {
        return Err(AgentError::config(format!(
            "tool {name:?}: max_output_bytes must be between 0 and {MAX_OUTPUT_LIMIT} (0 uses adapter default), got {}",
            spec.max_output_bytes
        )));
    }
    if spec.max_file_bytes < 0 || spec.max_file_bytes > MAX_FILE_LIMIT {
        return Err(AgentError::config(format!(
            "tool {name:?}: max_file_bytes must be between 0 and {MAX_FILE_LIMIT} (0 uses adapter default), got {}",
            spec.max_file_bytes
        )));
    }
    Ok(())
}

fn timeout_duration(seconds: i64, default_secs: u64) -> Duration {
    Duration::from_secs(if seconds == 0 {
        default_secs
    } else {
        seconds as u64
    })
}

fn output_limit(configured: i64) -> usize {
    if configured == 0 {
        DEFAULT_MAX_OUTPUT
    } else {
        configured as usize
    }
}

pub fn validate_program_name(program: &str) -> Result<(), String> {
    if program.is_empty() || program.trim().is_empty() {
        return Err("must not be empty".into());
    }
    if program.contains('/') || program.contains('\\') {
        return Err("must not contain path separators".into());
    }
    if program.contains('\0') {
        return Err("must not contain NUL bytes".into());
    }
    Ok(())
}

/// Strict tool-argument decoding: JSON object only, no explicit null fields,
/// unknown fields rejected.
pub fn decode_args<T: DeserializeOwned>(args: &Value) -> Result<T, String> {
    let Some(obj) = args.as_object() else {
        return Err("invalid arguments: expected a JSON object".into());
    };
    for (name, value) in obj {
        if value.is_null() {
            return Err(format!(
                "invalid arguments: field {name:?} must not be null"
            ));
        }
    }
    serde_json::from_value::<T>(args.clone()).map_err(|e| format!("invalid arguments: {e}"))
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    fn spec(value: Value) -> ToolSpec {
        serde_json::from_value(value).unwrap()
    }

    #[test]
    fn builds_registry_validates_specs_and_exposes_provider_specs() {
        let ws = tempfile::tempdir().unwrap();
        let specs = vec![
            spec(json!({
                "service": "web.search.atlas.rodent",
                "adapter": "synthetic",
                "reply": "hi {input}"
            })),
            spec(json!({
                "name": "read_file",
                "service": "repo.read.atlas.rodent",
                "adapter": "fs.read",
                "max_file_bytes": 100,
                "parameters": {"type": "object", "properties": {"path": {"type": "string"}}}
            })),
            spec(json!({
                "name": "run",
                "service": "sandbox.run.atlas.rodent",
                "adapter": "cmd.run",
                "allowed_programs": ["echo"],
                "timeout_seconds": 3,
                "max_output_bytes": 128
            })),
            spec(json!({
                "name": "fetch",
                "service": "web.fetch.atlas.rodent",
                "adapter": "http.fetch",
                "allowed_hosts": ["example.com", "*.example.org:443"],
                "timeout_seconds": 4
            })),
        ];
        let registry = ToolRegistry::build(&specs, ws.path(), "scout").unwrap();
        let infos = registry.tool_infos();
        assert_eq!(infos.len(), 4);
        let by_name: HashMap<_, _> = infos.into_iter().map(|(n, s, d)| (n, (s, d))).collect();
        assert_eq!(
            by_name["web_search_atlas_rodent"].0,
            "web.search.atlas.rodent"
        );
        assert_eq!(by_name["read_file"].1, "repo.read.atlas.rodent");
        assert!(registry.specs().iter().any(|s| s.name == "read_file"));
        let read_spec = registry
            .specs()
            .iter()
            .find(|s| s.name == "read_file")
            .unwrap();
        assert_eq!(read_spec.parameters["properties"]["path"]["type"], "string");

        let tool = registry.get("web_search_atlas_rodent").unwrap();
        let rt = tokio::runtime::Runtime::new().unwrap();
        let res = rt
            .block_on(tool.execute(&json!({"input": "q"}), &CancellationToken::new()))
            .unwrap();
        assert_eq!(res.output, r#"hi {"input":"q"}"#);
        assert_eq!(res.summary, "synthetic reply (16 bytes)");
        let cancel = CancellationToken::new();
        cancel.cancel();
        assert_eq!(
            rt.block_on(tool.execute(&json!({"input": "q"}), &cancel))
                .unwrap_err(),
            "context canceled"
        );
    }

    #[test]
    fn rejects_invalid_tool_specs() {
        let ws = tempfile::tempdir().unwrap();
        let cases = [
            (
                vec![json!({"service": "", "adapter": "synthetic"})],
                "service is required",
            ),
            (
                vec![json!({"service": "a.b", "adapter": "nope"})],
                "unknown adapter",
            ),
            (
                vec![
                    json!({"name": "same", "service": "a", "adapter": "synthetic"}),
                    json!({"name": "same", "service": "b", "adapter": "synthetic"}),
                ],
                "duplicate tool name",
            ),
            (
                vec![json!({"name": "bad name", "service": "a", "adapter": "synthetic"})],
                "invalid tool name",
            ),
            (
                vec![json!({"service": "a", "adapter": "cmd.run", "allowed_programs": []})],
                "non-empty allowed_programs",
            ),
            (
                vec![json!({"service": "a", "adapter": "cmd.run", "allowed_programs": ["../sh"]})],
                "path separators",
            ),
            (
                vec![
                    json!({"service": "a", "adapter": "http.fetch", "allowed_hosts": ["http://x"]}),
                ],
                "not a URL",
            ),
            (
                vec![json!({"service": "a", "adapter": "synthetic", "parameters": []})],
                "parameters must be a JSON object",
            ),
            (
                vec![json!({"service": "a", "adapter": "synthetic", "parameters": null})],
                "parameters must be a JSON object",
            ),
            (
                vec![json!({"service": "a", "adapter": "synthetic", "parameters": "x"})],
                "parameters must be a JSON object",
            ),
            (
                vec![json!({"service": "a", "adapter": "synthetic", "timeout_seconds": 301})],
                "timeout_seconds must be between",
            ),
            (
                vec![json!({"service": "a", "adapter": "synthetic", "max_output_bytes": -1})],
                "max_output_bytes must be between",
            ),
            (
                vec![json!({"service": "a", "adapter": "synthetic", "max_file_bytes": 1 << 30})],
                "max_file_bytes must be between",
            ),
        ];
        for (specs, want) in cases {
            let specs: Vec<ToolSpec> = specs.into_iter().map(spec).collect();
            let err = ToolRegistry::build(&specs, ws.path(), "scout")
                .unwrap_err()
                .to_string();
            assert!(err.contains(want), "{err}");
        }
        let specs = vec![spec(json!({"service": "a", "adapter": "fs.list"}))];
        let err = ToolRegistry::build(&specs, Path::new(""), "scout")
            .unwrap_err()
            .to_string();
        assert!(err.contains("workspace is required"), "{err}");
        let specs = vec![spec(json!({"service": "a", "adapter": "fs.read"}))];
        let err = ToolRegistry::build(&specs, Path::new(""), "scout")
            .unwrap_err()
            .to_string();
        assert!(err.contains("workspace is required"), "{err}");
        let specs = vec![spec(
            json!({"service": "a", "adapter": "cmd.run", "allowed_programs": ["echo"]}),
        )];
        let err = ToolRegistry::build(&specs, Path::new(""), "scout")
            .unwrap_err()
            .to_string();
        assert!(err.contains("workspace is required"), "{err}");
        let fs_specs = vec![spec(json!({"service": "a", "adapter": "fs.list"}))];
        let err = ToolRegistry::build(&fs_specs, &ws.path().join("missing"), "scout")
            .unwrap_err()
            .to_string();
        assert!(err.contains("invalid"), "{err}");
    }
}
