use std::sync::Arc;
use std::time::{Duration, Instant};

use serde_json::{Map, Value, json};
use tokio_util::sync::CancellationToken;

use crate::config::Config;
use crate::error::AgentError;
use crate::policy::{AuthorizeRequest, AuthorizeResponse, CompleteRequest, PolicyClient};
use crate::provider::{
    ChatRequest, DeltaCallback, Message, Provider, StreamDelta, ToolCall, Usage,
};
use crate::session::{SessionFile, SessionRun, SessionStore, now_timestamp};
use crate::tools::ToolRegistry;
use crate::transcript::{
    RunSummary, TranscriptWriter, compact_json, display_transcript_path, generate_run_id,
    generate_session_id, one_line, truncate_runes,
};

#[derive(Debug, Clone)]
pub struct ModelResponseEvent {
    pub turn: i64,
    pub latency_ms: i64,
    pub content: String,
    pub tool_calls: Vec<ToolCall>,
    pub finish_reason: String,
    pub usage: Usage,
}

#[derive(Debug, Clone)]
pub struct PolicyDecisionEvent {
    pub turn: i64,
    pub tool_call_index: i64,
    pub tool_call_id: String,
    pub tool: String,
    pub service: String,
    pub allowed: bool,
    pub flow_id: String,
    pub verdict: String,
    pub code: String,
    pub latency_ms: i64,
    pub trace: Option<Value>,
}

#[derive(Debug, Clone)]
pub struct PolicyCompleteEvent {
    pub turn: i64,
    pub tool_call_index: i64,
    pub tool_call_id: String,
    pub tool: String,
    pub flow_id: String,
    pub ok: bool,
    pub verdict: String,
    pub code: String,
    pub latency_ms: i64,
    pub trace: Option<Value>,
    pub error: Option<String>,
}

#[derive(Debug, Clone)]
pub struct ToolResultEvent {
    pub turn: i64,
    pub tool_call_index: i64,
    pub tool_call_id: String,
    pub tool: String,
    pub service: String,
    pub allowed: bool,
    pub executed: bool,
    pub tool_ok: Option<bool>,
    pub flow_id: String,
    pub output: String,
    pub output_bytes: usize,
    pub summary: String,
    pub error: String,
    pub exec_ms: Option<i64>,
    pub code: String,
    pub completion_error: Option<String>,
}

#[derive(Debug, Clone)]
pub struct ToolErrorEvent {
    pub turn: i64,
    pub tool_call_index: i64,
    pub tool_call_id: String,
    pub tool: String,
    pub error: String,
    pub message: String,
}

#[derive(Debug, Clone)]
pub enum AgentEvent {
    RunStarted {
        run_id: String,
        transcript_path: String,
    },
    TurnStarted {
        turn: i64,
    },
    Delta {
        turn: i64,
        text: String,
    },
    ModelResponse(ModelResponseEvent),
    PolicyDecision(PolicyDecisionEvent),
    PolicyComplete(PolicyCompleteEvent),
    ToolResult(ToolResultEvent),
    ToolError(ToolErrorEvent),
    RunFinished {
        summary: RunSummary,
        error: Option<String>,
    },
}

pub type EventSink = Arc<dyn Fn(AgentEvent) + Send + Sync>;

fn emit(sink: Option<&EventSink>, event: AgentEvent) {
    if let Some(sink) = sink {
        sink(event);
    }
}

fn record(
    writer: &mut TranscriptWriter,
    kind: &str,
    fields: Map<String, Value>,
) -> Result<(), AgentError> {
    writer.record(kind, fields).map_err(AgentError::transcript)
}

fn usage_fields(usage: &Usage) -> Value {
    json!({
        "prompt_tokens": usage.prompt_tokens,
        "completion_tokens": usage.completion_tokens,
        "total_tokens": usage.total_tokens,
        "cost": usage.cost,
        "allowance": usage.allowance,
        "has_allowance": usage.has_allowance,
    })
}

fn denial_content(detail: &str, auth: &AuthorizeResponse) -> String {
    match detail {
        "none" => compact_json(&json!({"error": "network_blocked"})),
        "trace" => compact_json(&json!({
            "error": "network_blocked",
            "code": auth.code,
            "flow_id": auth.flow_id,
            "trace": auth.trace.clone().unwrap_or(Value::Null),
        })),
        _ => compact_json(&json!({
            "error": "network_blocked",
            "code": auth.code,
            "flow_id": auth.flow_id,
        })),
    }
}

fn input_error_content(code: &str, message: &str) -> String {
    compact_json(&json!({"error": code, "message": message}))
}

/// Canonicalize a model-emitted tool argument string into compact JSON object
/// text. Mirrors Go `canonicalToolArgs`.
pub fn canonical_tool_args(raw: &str) -> Result<(Value, String), String> {
    let trimmed = raw.trim();
    let source = if trimmed.is_empty() { "{}" } else { trimmed };
    let value: Value = serde_json::from_str(source).map_err(|e| {
        let msg = e.to_string();
        if msg.contains("trailing characters") {
            "arguments contain trailing data".to_string()
        } else {
            format!("arguments are not valid JSON: {msg}")
        }
    })?;
    if !value.is_object() {
        return Err("arguments must be a JSON object".into());
    }
    let compact = serde_json::to_string(&value).map_err(|e| format!("encode arguments: {e}"))?;
    Ok((value, compact))
}

#[derive(Debug, Clone, Default)]
pub struct SessionTotals {
    pub runs: i64,
    pub turns: i64,
    pub tool_calls: i64,
    pub allowed_calls: i64,
    pub denied_calls: i64,
    pub tool_errors: i64,
    pub total_tokens: i64,
    pub allowance_usd: f64,
}

pub struct Agent {
    pub config: Config,
    pub system_prompt: String,
    pub session_id: String,
    pub messages: Vec<Message>,
    pub totals: SessionTotals,
    pub workspace_display: String,
    pub runs: Vec<SessionRun>,
    pub prompts: Vec<String>,
    session_created_at: String,
    provider: Arc<dyn Provider>,
    policy: PolicyClient,
    registry: ToolRegistry,
}

impl Agent {
    pub fn new(config: Config, provider: Arc<dyn Provider>) -> Result<Self, AgentError> {
        let system_prompt = config.resolve_prompt()?;
        let session_id = generate_session_id();
        let prepared = config.prepare_workspace(&session_id)?;
        let registry = ToolRegistry::build(&config.tools, &prepared.root, &config.agent)?;
        let policy = PolicyClient::new(&config.policy.socket);
        let messages = vec![Message::system(system_prompt.clone())];
        Ok(Self {
            config,
            system_prompt,
            session_id,
            messages,
            totals: SessionTotals::default(),
            workspace_display: prepared.display,
            runs: Vec::new(),
            prompts: Vec::new(),
            session_created_at: now_timestamp(),
            provider,
            policy,
            registry,
        })
    }

    pub fn policy_client(&self) -> &PolicyClient {
        &self.policy
    }

    pub fn tool_infos(&self) -> Vec<(String, String, String)> {
        self.registry.tool_infos()
    }

    /// Start a fresh conversation. Allocates a new session ID and, for
    /// ephemeral workspaces, copies a fresh workspace snapshot.
    pub fn reset_session(&mut self) -> Result<(), AgentError> {
        let session_id = generate_session_id();
        let prepared = self.config.prepare_workspace(&session_id)?;
        let registry = ToolRegistry::build(&self.config.tools, &prepared.root, &self.config.agent)?;
        self.session_id = session_id;
        self.workspace_display = prepared.display;
        self.registry = registry;
        self.messages = vec![Message::system(self.system_prompt.clone())];
        self.totals = SessionTotals::default();
        self.runs.clear();
        self.prompts.clear();
        self.session_created_at = now_timestamp();
        Ok(())
    }

    pub fn session_store(&self) -> SessionStore {
        SessionStore::new(&self.config.transcript_dir)
    }

    pub fn session_file(&self) -> SessionFile {
        let mut session = SessionFile::new(
            self.session_id.clone(),
            self.config.agent.clone(),
            self.config.model.model.clone(),
            self.config.model.base_url.clone(),
            self.config.workspace.clone(),
            self.messages.clone(),
        );
        session.created_at = self.session_created_at.clone();
        session.updated_at = now_timestamp();
        session.runs = self.runs.clone();
        session.prompts = self.prompts.clone();
        session
    }

    pub fn save_session(&self) -> Result<(), AgentError> {
        let session = self.session_file();
        self.session_store()
            .save(&session)
            .map_err(AgentError::session)
    }

    /// Most recent saved session for this agent and configured workspace.
    pub fn latest_session(&self) -> Option<SessionFile> {
        self.session_store()
            .list()
            .into_iter()
            .find(|s| s.agent == self.config.agent && s.workspace == self.config.workspace)
    }

    /// Saved sessions for this agent, newest first.
    pub fn list_sessions(&self) -> Vec<SessionFile> {
        self.session_store()
            .list()
            .into_iter()
            .filter(|s| s.agent == self.config.agent)
            .collect()
    }

    pub fn find_session(&self, reference: &str) -> Result<SessionFile, AgentError> {
        let reference = reference.trim();
        if reference.is_empty() {
            return Err(AgentError::config("session reference is required"));
        }
        let sessions = self.list_sessions();
        if let Ok(index) = reference.parse::<usize>() {
            if index >= 1 && index <= sessions.len() {
                return Ok(sessions[index - 1].clone());
            }
            return Err(AgentError::config(format!(
                "session number {index} is out of range (1..{})",
                sessions.len()
            )));
        }
        let matches: Vec<SessionFile> = sessions
            .into_iter()
            .filter(|s| s.session_id == reference || s.session_id.starts_with(reference))
            .collect();
        match matches.len() {
            0 => Err(AgentError::config(format!(
                "session {reference:?} not found; use /sessions"
            ))),
            1 => Ok(matches.into_iter().next().unwrap()),
            _ => Err(AgentError::config(format!(
                "session prefix {reference:?} is ambiguous; use more characters or /sessions"
            ))),
        }
    }

    pub fn resume_session(&mut self, reference: &str) -> Result<SessionFile, AgentError> {
        let session = self.find_session(reference)?;
        self.load_session(&session)?;
        Ok(session)
    }

    /// Restore the conversation state from a saved session. The configured
    /// agent and tool profile stay authoritative; one system message is kept
    /// at the front of the model context.
    pub fn load_session(&mut self, session: &SessionFile) -> Result<(), AgentError> {
        if session.agent != self.config.agent {
            return Err(AgentError::session(format!(
                "session {} belongs to agent {:?}, but this client is configured as {:?}",
                session.session_id, session.agent, self.config.agent
            )));
        }
        let prepared = self.config.resume_workspace(&session.session_id)?;
        let registry = ToolRegistry::build(&self.config.tools, &prepared.root, &self.config.agent)?;
        self.session_id = session.session_id.clone();
        self.workspace_display = prepared.display;
        self.registry = registry;
        let mut messages = session.messages.clone();
        match messages.first_mut() {
            Some(first) if first.role == "system" => {
                first.content = self.system_prompt.clone();
            }
            _ => messages.insert(0, Message::system(self.system_prompt.clone())),
        }
        self.messages = messages;
        if !session.model.trim().is_empty() {
            self.config.model.model = session.model.trim().to_string();
        }
        self.runs = session.runs.clone();
        self.prompts = session.prompts.clone();
        self.session_created_at = if session.created_at.is_empty() {
            now_timestamp()
        } else {
            session.created_at.clone()
        };
        self.totals = SessionTotals {
            runs: self.runs.len() as i64,
            turns: self.runs.iter().map(|r| r.turns).sum(),
            tool_calls: self.runs.iter().map(|r| r.tool_calls).sum(),
            allowed_calls: self.runs.iter().map(|r| r.allowed_calls).sum(),
            denied_calls: self.runs.iter().map(|r| r.denied_calls).sum(),
            tool_errors: self.runs.iter().map(|r| r.tool_errors).sum(),
            total_tokens: self.runs.iter().map(|r| r.total_tokens).sum(),
            allowance_usd: self.runs.iter().map(|r| r.allowance_usd).sum(),
        };
        Ok(())
    }

    #[allow(clippy::too_many_arguments)]
    async fn handle_tool_call(
        &self,
        turn: i64,
        idx: i64,
        tc: &ToolCall,
        summary: &mut RunSummary,
        writer: &mut TranscriptWriter,
        tx: Option<&EventSink>,
        run_token: &CancellationToken,
    ) -> Result<String, AgentError> {
        let Some(tool) = self.registry.get(&tc.name) else {
            let msg = format!("unknown tool {:?}", tc.name);
            summary.tool_errors += 1;
            let content = input_error_content("unknown_tool", &msg);
            let mut fields = Map::new();
            fields.insert("turn".into(), json!(turn));
            fields.insert("tool_call_index".into(), json!(idx));
            fields.insert("tool_call_id".into(), json!(tc.id));
            fields.insert("tool".into(), json!(tc.name));
            fields.insert("error".into(), json!("unknown_tool"));
            fields.insert("message".into(), json!(msg));
            record(writer, "tool_error", fields)?;
            emit(
                tx,
                AgentEvent::ToolError(ToolErrorEvent {
                    turn,
                    tool_call_index: idx,
                    tool_call_id: tc.id.clone(),
                    tool: tc.name.clone(),
                    error: "unknown_tool".into(),
                    message: msg,
                }),
            );
            return Ok(content);
        };

        let (args_value, payload) = match canonical_tool_args(&tc.arguments) {
            Ok(v) => v,
            Err(msg) => {
                summary.tool_errors += 1;
                let content = input_error_content("invalid_arguments", &msg);
                let mut fields = Map::new();
                fields.insert("turn".into(), json!(turn));
                fields.insert("tool_call_index".into(), json!(idx));
                fields.insert("tool_call_id".into(), json!(tc.id));
                fields.insert("tool".into(), json!(tc.name));
                fields.insert("error".into(), json!("invalid_arguments"));
                fields.insert("message".into(), json!(msg));
                record(writer, "tool_error", fields)?;
                emit(
                    tx,
                    AgentEvent::ToolError(ToolErrorEvent {
                        turn,
                        tool_call_index: idx,
                        tool_call_id: tc.id.clone(),
                        tool: tc.name.clone(),
                        error: "invalid_arguments".into(),
                        message: msg,
                    }),
                );
                return Ok(content);
            }
        };
        if payload.len() as i64 > self.config.policy.max_payload_bytes {
            let msg = format!(
                "arguments are {} bytes; limit is {}",
                payload.len(),
                self.config.policy.max_payload_bytes
            );
            summary.tool_errors += 1;
            let content = input_error_content("arguments_too_large", &msg);
            let mut fields = Map::new();
            fields.insert("turn".into(), json!(turn));
            fields.insert("tool_call_index".into(), json!(idx));
            fields.insert("tool_call_id".into(), json!(tc.id));
            fields.insert("tool".into(), json!(tc.name));
            fields.insert("error".into(), json!("arguments_too_large"));
            fields.insert("message".into(), json!(msg));
            record(writer, "tool_error", fields)?;
            emit(
                tx,
                AgentEvent::ToolError(ToolErrorEvent {
                    turn,
                    tool_call_index: idx,
                    tool_call_id: tc.id.clone(),
                    tool: tc.name.clone(),
                    error: "arguments_too_large".into(),
                    message: msg,
                }),
            );
            return Ok(content);
        }

        let auth_start = Instant::now();
        let auth_req = AuthorizeRequest {
            agent: self.config.agent.clone(),
            target: tool.service.clone(),
            payload: payload.clone(),
            protocol: String::new(),
            port: 0,
            ttl: 0,
            max_payload: self.config.policy.max_payload_bytes,
        };
        let auth = tokio::select! {
            biased;
            _ = run_token.cancelled() => return Err(AgentError::Canceled),
            res = self.policy.authorize(&auth_req) => res.map_err(|e| {
                AgentError::policy(format!(
                    "policy authorize failed for {} ({}): {e}",
                    tool.name, tool.service
                ))
            })?,
        };
        let auth_ms = auth_start.elapsed().as_millis() as i64;
        let trace_value = || auth.trace.clone().unwrap_or(Value::Null);
        let mut decision = Map::new();
        decision.insert("turn".into(), json!(turn));
        decision.insert("tool_call_index".into(), json!(idx));
        decision.insert("tool_call_id".into(), json!(tc.id));
        decision.insert("tool".into(), json!(tool.name));
        decision.insert("service".into(), json!(tool.service));
        decision.insert("allowed".into(), json!(auth.allowed));
        decision.insert("flow_id".into(), json!(auth.flow_id));
        decision.insert("verdict".into(), json!(auth.verdict));
        decision.insert("code".into(), json!(auth.code));
        decision.insert("latency_ms".into(), json!(auth_ms));
        decision.insert("trace".into(), trace_value());
        record(writer, "policy_decision", decision)?;
        emit(
            tx,
            AgentEvent::PolicyDecision(PolicyDecisionEvent {
                turn,
                tool_call_index: idx,
                tool_call_id: tc.id.clone(),
                tool: tool.name.clone(),
                service: tool.service.clone(),
                allowed: auth.allowed,
                flow_id: auth.flow_id.clone(),
                verdict: auth.verdict.clone(),
                code: auth.code.clone(),
                latency_ms: auth_ms,
                trace: auth.trace.clone(),
            }),
        );

        if !auth.allowed {
            summary.denied_calls += 1;
            let content = denial_content(&self.config.denial_detail, &auth);
            let mut result = Map::new();
            result.insert("turn".into(), json!(turn));
            result.insert("tool_call_index".into(), json!(idx));
            result.insert("tool_call_id".into(), json!(tc.id));
            result.insert("tool".into(), json!(tool.name));
            result.insert("service".into(), json!(tool.service));
            result.insert("allowed".into(), json!(false));
            result.insert("executed".into(), json!(false));
            result.insert("tool_ok".into(), Value::Null);
            result.insert("flow_id".into(), json!(auth.flow_id));
            result.insert("code".into(), json!(auth.code));
            result.insert("output".into(), json!(content));
            result.insert("output_bytes".into(), json!(content.len()));
            record(writer, "tool_result", result)?;
            emit(
                tx,
                AgentEvent::ToolResult(ToolResultEvent {
                    turn,
                    tool_call_index: idx,
                    tool_call_id: tc.id.clone(),
                    tool: tool.name.clone(),
                    service: tool.service.clone(),
                    allowed: false,
                    executed: false,
                    tool_ok: None,
                    flow_id: auth.flow_id,
                    output: content.clone(),
                    output_bytes: content.len(),
                    summary: String::new(),
                    error: String::new(),
                    exec_ms: None,
                    code: auth.code,
                    completion_error: None,
                }),
            );
            return Ok(content);
        }

        summary.allowed_calls += 1;
        let exec_start = Instant::now();
        let exec_outcome = tool.execute(&args_value, run_token).await;
        let exec_ms = exec_start.elapsed().as_millis() as i64;
        let (raw_output, result_summary, tool_ok, err_text) = match exec_outcome {
            Ok(res) => {
                let summary_text = if res.summary.is_empty() {
                    format!("{} returned {} bytes", tool.name, res.output.len())
                } else {
                    res.summary
                };
                (res.output, summary_text, true, String::new())
            }
            Err(err) => {
                summary.tool_errors += 1;
                (
                    format!("tool error: {err}"),
                    format!("error: {}", one_line(&err)),
                    false,
                    err,
                )
            }
        };
        let output_bytes = raw_output.len();
        let model_out = if raw_output.trim().is_empty() {
            "(no output)".to_string()
        } else {
            raw_output.clone()
        };
        let mut preview = truncate_runes(&one_line(&raw_output), 160);
        if preview.is_empty() {
            preview = "(empty response)".to_string();
        }
        let complete_summary = truncate_runes(&one_line(&result_summary), 200);

        let comp_start = Instant::now();
        let comp_res = self
            .policy
            .complete(&CompleteRequest {
                flow_id: auth.flow_id.clone(),
                response: preview,
                bytes_resp: output_bytes as i64,
                summary: complete_summary,
                synthetic: false,
            })
            .await;

        let mut tool_result_fields = Map::new();
        tool_result_fields.insert("turn".into(), json!(turn));
        tool_result_fields.insert("tool_call_index".into(), json!(idx));
        tool_result_fields.insert("tool_call_id".into(), json!(tc.id));
        tool_result_fields.insert("tool".into(), json!(tool.name));
        tool_result_fields.insert("service".into(), json!(tool.service));
        tool_result_fields.insert("allowed".into(), json!(true));
        tool_result_fields.insert("executed".into(), json!(true));
        tool_result_fields.insert("tool_ok".into(), json!(tool_ok));
        tool_result_fields.insert("flow_id".into(), json!(auth.flow_id));
        tool_result_fields.insert("output".into(), json!(model_out));
        tool_result_fields.insert("output_bytes".into(), json!(output_bytes));
        tool_result_fields.insert("summary".into(), json!(result_summary));
        tool_result_fields.insert("error".into(), json!(err_text));
        tool_result_fields.insert("exec_ms".into(), json!(exec_ms));

        match comp_res {
            Err(err) => {
                let err_msg = err.to_string();
                let mut failed = Map::new();
                failed.insert("turn".into(), json!(turn));
                failed.insert("tool_call_index".into(), json!(idx));
                failed.insert("tool_call_id".into(), json!(tc.id));
                failed.insert("tool".into(), json!(tool.name));
                failed.insert("flow_id".into(), json!(auth.flow_id));
                failed.insert("ok".into(), json!(false));
                failed.insert("error".into(), json!(err_msg));
                let _ = record(writer, "policy_complete", failed);
                emit(
                    tx,
                    AgentEvent::PolicyComplete(PolicyCompleteEvent {
                        turn,
                        tool_call_index: idx,
                        tool_call_id: tc.id.clone(),
                        tool: tool.name.clone(),
                        flow_id: auth.flow_id.clone(),
                        ok: false,
                        verdict: String::new(),
                        code: String::new(),
                        latency_ms: comp_start.elapsed().as_millis() as i64,
                        trace: None,
                        error: Some(err_msg.clone()),
                    }),
                );
                tool_result_fields.insert("completion_error".into(), json!(err_msg));
                let write_res = record(writer, "tool_result", tool_result_fields);
                emit(
                    tx,
                    AgentEvent::ToolResult(ToolResultEvent {
                        turn,
                        tool_call_index: idx,
                        tool_call_id: tc.id.clone(),
                        tool: tool.name.clone(),
                        service: tool.service.clone(),
                        allowed: true,
                        executed: true,
                        tool_ok: Some(tool_ok),
                        flow_id: auth.flow_id.clone(),
                        output: model_out.clone(),
                        output_bytes,
                        summary: result_summary,
                        error: err_text,
                        exec_ms: Some(exec_ms),
                        code: String::new(),
                        completion_error: Some(err_msg.clone()),
                    }),
                );
                if let Err(terr) = write_res {
                    return Err(AgentError::transcript(format!(
                        "policy complete failed for {} (flow {}): {}; additionally failed to record tool_result: {}",
                        tool.name, auth.flow_id, err_msg, terr
                    )));
                }
                Err(AgentError::policy(format!(
                    "policy complete failed for {} (flow {}): {}",
                    tool.name, auth.flow_id, err_msg
                )))
            }
            Ok(resp) => {
                let trace = resp.trace;
                let verdict = trace
                    .as_ref()
                    .and_then(|t| t.get("verdict"))
                    .and_then(|v| v.as_str())
                    .unwrap_or("")
                    .to_string();
                let code = trace
                    .as_ref()
                    .and_then(|t| t.get("code"))
                    .and_then(|v| v.as_str())
                    .unwrap_or("")
                    .to_string();
                let comp_ms = comp_start.elapsed().as_millis() as i64;
                let mut complete_fields = Map::new();
                complete_fields.insert("turn".into(), json!(turn));
                complete_fields.insert("tool_call_index".into(), json!(idx));
                complete_fields.insert("tool_call_id".into(), json!(tc.id));
                complete_fields.insert("tool".into(), json!(tool.name));
                complete_fields.insert("service".into(), json!(tool.service));
                complete_fields.insert("flow_id".into(), json!(auth.flow_id));
                complete_fields.insert("ok".into(), json!(true));
                complete_fields.insert("verdict".into(), json!(verdict));
                complete_fields.insert("code".into(), json!(code));
                complete_fields.insert("latency_ms".into(), json!(comp_ms));
                complete_fields.insert("trace".into(), trace.clone().unwrap_or(Value::Null));
                record(writer, "policy_complete", complete_fields)?;
                emit(
                    tx,
                    AgentEvent::PolicyComplete(PolicyCompleteEvent {
                        turn,
                        tool_call_index: idx,
                        tool_call_id: tc.id.clone(),
                        tool: tool.name.clone(),
                        flow_id: auth.flow_id.clone(),
                        ok: true,
                        verdict: verdict.clone(),
                        code: code.clone(),
                        latency_ms: comp_ms,
                        trace: trace.clone(),
                        error: None,
                    }),
                );
                record(writer, "tool_result", tool_result_fields)?;
                emit(
                    tx,
                    AgentEvent::ToolResult(ToolResultEvent {
                        turn,
                        tool_call_index: idx,
                        tool_call_id: tc.id.clone(),
                        tool: tool.name.clone(),
                        service: tool.service.clone(),
                        allowed: true,
                        executed: true,
                        tool_ok: Some(tool_ok),
                        flow_id: auth.flow_id,
                        output: model_out.clone(),
                        output_bytes,
                        summary: result_summary,
                        error: err_text,
                        exec_ms: Some(exec_ms),
                        code,
                        completion_error: None,
                    }),
                );
                Ok(model_out)
            }
        }
    }

    #[allow(clippy::too_many_arguments)]
    async fn run_loop(
        &mut self,
        prompt: &str,
        summary: &mut RunSummary,
        writer: &mut TranscriptWriter,
        tx: Option<&EventSink>,
        user_cancel: &CancellationToken,
        wall_token: &CancellationToken,
    ) -> Result<(), AgentError> {
        let limits = self.config.limits.clone();
        let wall_error = || {
            AgentError::Budget(format!(
                "limit_exceeded: wall-clock limit of {}s exceeded",
                limits.max_wall_seconds
            ))
        };
        let canceled_or_wall = |wall: &CancellationToken| {
            if user_cancel.is_cancelled() || !wall.is_cancelled() {
                AgentError::Canceled
            } else {
                wall_error()
            }
        };

        self.messages.push(Message::user(prompt.to_string()));

        for turn in 1..=limits.max_turns {
            summary.turns = turn;
            emit(tx, AgentEvent::TurnStarted { turn });
            let specs = self.registry.specs().to_vec();
            let on_delta: Option<DeltaCallback> = tx.map(|sink| {
                let sink = sink.clone();
                Arc::new(move |delta: StreamDelta| {
                    let StreamDelta::Content(text) = delta;
                    sink(AgentEvent::Delta { turn, text });
                }) as DeltaCallback
            });
            let req = ChatRequest {
                model: self.config.model.model.clone(),
                messages: self.messages.clone(),
                tools: specs,
                max_tokens: self.config.model.max_tokens,
                temperature: self.config.model.temperature,
                session_id: self.session_id.clone(),
                user_agent: self.config.user_agent.clone(),
            };
            let model_start = Instant::now();
            let chat_fut = self.provider.chat(req, on_delta);
            let response = tokio::select! {
                biased;
                _ = wall_token.cancelled() => return Err(canceled_or_wall(wall_token)),
                res = chat_fut => res.map_err(|e| {
                    if wall_token.is_cancelled() {
                        canceled_or_wall(wall_token)
                    } else {
                        AgentError::provider(format!("model call failed on turn {turn}: {e}"))
                    }
                })?,
            };
            let latency_ms = model_start.elapsed().as_millis() as i64;
            let mut msg = response.message;
            msg.role = "assistant".into();
            for (i, call) in msg.tool_calls.iter_mut().enumerate() {
                if call.id.trim().is_empty() {
                    call.id = format!("call_{}_{}", turn, i + 1);
                }
            }
            let usage = response.usage.clone().normalize();
            summary.prompt_tokens += usage.prompt_tokens;
            summary.completion_tokens += usage.completion_tokens;
            summary.total_tokens += usage.total_tokens;
            if usage.has_allowance {
                summary.allowance_usd += usage.allowance;
            }

            let tool_calls_json: Vec<Value> = msg
                .tool_calls
                .iter()
                .map(|c| json!({"id": c.id, "name": c.name, "arguments": c.arguments}))
                .collect();
            let mut rec = Map::new();
            rec.insert("turn".into(), json!(turn));
            rec.insert("latency_ms".into(), json!(latency_ms));
            rec.insert("content".into(), json!(msg.content));
            rec.insert("tool_calls".into(), json!(tool_calls_json));
            rec.insert("finish_reason".into(), json!(response.finish_reason));
            rec.insert("usage".into(), usage_fields(&usage));
            record(writer, "model_response", rec)?;
            emit(
                tx,
                AgentEvent::ModelResponse(ModelResponseEvent {
                    turn,
                    latency_ms,
                    content: msg.content.clone(),
                    tool_calls: msg.tool_calls.clone(),
                    finish_reason: response.finish_reason.clone(),
                    usage: usage.clone(),
                }),
            );

            if limits.max_total_tokens > 0 && summary.total_tokens > limits.max_total_tokens {
                return Err(AgentError::Budget(format!(
                    "limit_exceeded: token budget exceeded ({} > {})",
                    summary.total_tokens, limits.max_total_tokens
                )));
            }
            if limits.max_allowance_usd > 0.0
                && summary.allowance_usd > limits.max_allowance_usd + 1e-12
            {
                return Err(AgentError::Budget(format!(
                    "limit_exceeded: allowance budget exceeded (${:.4} > ${:.4})",
                    summary.allowance_usd, limits.max_allowance_usd
                )));
            }

            if msg.tool_calls.is_empty() {
                let final_text = msg.content.trim().to_string();
                if final_text.is_empty() {
                    return Err(AgentError::provider(format!(
                        "model returned no content and no tool calls on turn {turn}"
                    )));
                }
                self.messages.push(msg);
                summary.final_message = final_text;
                summary.status = "completed".into();
                return Ok(());
            }

            if turn >= limits.max_turns {
                return Err(AgentError::Budget(format!(
                    "limit_exceeded: max_turns reached ({}) before a final answer; refusing to execute {} tool call(s) on the final turn",
                    limits.max_turns,
                    msg.tool_calls.len()
                )));
            }

            let calls = msg.tool_calls.clone();
            self.messages.push(msg);
            for (idx, tc) in calls.iter().enumerate() {
                if summary.tool_calls + 1 > limits.max_tool_calls {
                    return Err(AgentError::Budget(format!(
                        "limit_exceeded: tool-call budget exceeded ({})",
                        limits.max_tool_calls
                    )));
                }
                summary.tool_calls += 1;
                let content = self
                    .handle_tool_call(turn, idx as i64, tc, summary, writer, tx, wall_token)
                    .await?;
                self.messages.push(Message::tool(tc.id.clone(), content));
            }
        }
        Err(AgentError::Internal("unreachable: turn loop exited".into()))
    }

    /// Run one user prompt to completion, emitting live events and writing a
    /// per-run JSONL transcript. Conversation messages persist across calls.
    pub async fn run_prompt(
        &mut self,
        prompt: &str,
        tx: Option<&EventSink>,
        user_cancel: CancellationToken,
    ) -> Result<RunSummary, AgentError> {
        let prompt = prompt.trim();
        if prompt.is_empty() {
            return Err(AgentError::config("task is required"));
        }
        self.prompts.push(prompt.to_string());
        if self.prompts.len() > 200 {
            let excess = self.prompts.len() - 200;
            self.prompts.drain(0..excess);
        }
        let run_id = generate_run_id();
        let transcript_path = display_transcript_path(&self.config.transcript_dir, &run_id);
        let mut writer = TranscriptWriter::create(std::path::Path::new(&transcript_path))
            .map_err(AgentError::transcript)?;
        let started = Instant::now();

        let mut summary = RunSummary {
            run_id: run_id.clone(),
            session_id: self.session_id.clone(),
            agent: self.config.agent.clone(),
            model: self.config.model.model.clone(),
            base_url: self.config.model.base_url.clone(),
            status: "error".into(),
            final_message: String::new(),
            error: String::new(),
            turns: 0,
            tool_calls: 0,
            allowed_calls: 0,
            denied_calls: 0,
            tool_errors: 0,
            prompt_tokens: 0,
            completion_tokens: 0,
            total_tokens: 0,
            allowance_usd: 0.0,
            workspace: self.workspace_display.clone(),
            transcript_path: transcript_path.clone(),
            duration_ms: 0,
        };

        emit(
            tx,
            AgentEvent::RunStarted {
                run_id: run_id.clone(),
                transcript_path: transcript_path.clone(),
            },
        );
        let mut start_fields = Map::new();
        start_fields.insert("run_id".into(), json!(run_id));
        start_fields.insert("session_id".into(), json!(self.session_id));
        start_fields.insert("agent".into(), json!(self.config.agent));
        start_fields.insert("model".into(), json!(self.config.model.model));
        start_fields.insert("base_url".into(), json!(self.config.model.base_url));
        start_fields.insert("user_agent".into(), json!(self.config.user_agent));
        start_fields.insert("task".into(), json!(prompt));
        start_fields.insert("system_prompt".into(), json!(self.system_prompt));
        start_fields.insert("workspace".into(), json!(self.workspace_display));
        let tools: Vec<Value> = self
            .tool_infos()
            .into_iter()
            .map(|(name, service, description)| {
                json!({"name": name, "service": service, "description": description})
            })
            .collect();
        start_fields.insert("tools".into(), json!(tools));
        start_fields.insert(
            "limits".into(),
            serde_json::to_value(&self.config.limits).unwrap_or(Value::Null),
        );
        start_fields.insert("denial_detail".into(), json!(self.config.denial_detail));
        start_fields.insert(
            "labels".into(),
            json!({"mode": "live", "client": "rodent-agent"}),
        );
        record(&mut writer, "run_start", start_fields)?;

        let run_token = user_cancel.child_token();
        let wall_token = run_token.child_token();
        let wall_secs = self.config.limits.max_wall_seconds.max(1) as u64;
        let wall_cancel = wall_token.clone();
        let wall_task = tokio::spawn(async move {
            tokio::time::sleep(Duration::from_secs(wall_secs)).await;
            wall_cancel.cancel();
        });

        let result = self
            .run_loop(
                prompt,
                &mut summary,
                &mut writer,
                tx,
                &user_cancel,
                &wall_token,
            )
            .await;
        wall_task.abort();

        match &result {
            Ok(()) => {
                summary.status = "completed".into();
            }
            Err(AgentError::Budget(msg)) => {
                summary.status = "limit_exceeded".into();
                summary.error = msg.clone();
            }
            Err(AgentError::Canceled) => {
                summary.status = "error".into();
                summary.error = "context canceled".into();
            }
            Err(err) => {
                summary.status = "error".into();
                summary.error = err.to_string();
                if summary.error.is_empty() {
                    summary.error = "run failed".into();
                }
            }
        }
        summary.duration_ms = started.elapsed().as_millis() as i64;
        self.totals.runs += 1;
        self.totals.turns += summary.turns;
        self.totals.tool_calls += summary.tool_calls;
        self.totals.allowed_calls += summary.allowed_calls;
        self.totals.denied_calls += summary.denied_calls;
        self.totals.tool_errors += summary.tool_errors;
        self.totals.total_tokens += summary.total_tokens;
        self.totals.allowance_usd += summary.allowance_usd;

        let end_res = writer.record("run_end", summary.fields());
        // Pop partially appended user/tool history on failure so the next prompt
        // starts from a coherent conversation state.
        if result.is_err() {
            // Keep prior history; remove messages appended during this run.
            // A simple heuristic: truncate to the last successful turn boundary
            // is complex; instead leave a clean boundary by dropping trailing
            // user/tool/assistant messages until only prior turns remain is not
            // tracked. Callers typically start a new prompt after cancel/error;
            // errors from a broken model/policy are terminal for the turn, so we
            // pop the user prompt and any partial tool messages added in this run.
            self.rollback_last_run();
        }
        let err_for_event = result.as_ref().err().map(|e| e.to_string());
        emit(
            tx,
            AgentEvent::RunFinished {
                summary: summary.clone(),
                error: err_for_event.clone(),
            },
        );
        if let Err(e) = end_res {
            return Err(AgentError::transcript(e));
        }
        self.runs.push(SessionRun::from(&summary));
        if let Err(e) = self.save_session() {
            return Err(AgentError::session(format!("save session: {e}")));
        }
        result.map(|_| summary)
    }

    fn rollback_last_run(&mut self) {
        // Find the last user message and remove it and everything after,
        // restoring a coherent history for the next prompt.
        if let Some(pos) = self.messages.iter().rposition(|m| m.role == "user") {
            self.messages.truncate(pos);
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::collections::VecDeque;
    use std::path::{Path, PathBuf};
    use std::sync::Mutex as StdMutex;
    use std::sync::atomic::{AtomicUsize, Ordering};

    use async_trait::async_trait;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::UnixListener;

    use crate::provider::{
        ChatRequest, ChatResponse, DeltaCallback, Provider, StreamDelta, ToolCall,
    };

    struct FakeProvider {
        responses: StdMutex<VecDeque<Result<ChatResponse, AgentError>>>,
        requests: StdMutex<Vec<ChatRequest>>,
    }

    impl FakeProvider {
        fn new(responses: Vec<Result<ChatResponse, AgentError>>) -> Arc<Self> {
            Arc::new(Self {
                responses: StdMutex::new(responses.into()),
                requests: StdMutex::new(Vec::new()),
            })
        }

        fn requests(&self) -> Vec<ChatRequest> {
            self.requests.lock().unwrap().clone()
        }
    }

    #[async_trait]
    impl Provider for FakeProvider {
        async fn chat(
            &self,
            req: ChatRequest,
            on_delta: Option<DeltaCallback>,
        ) -> Result<ChatResponse, AgentError> {
            self.requests.lock().unwrap().push(req);
            let result = self
                .responses
                .lock()
                .unwrap()
                .pop_front()
                .expect("fake provider script exhausted");
            if let Ok(resp) = &result
                && let Some(cb) = on_delta
                && !resp.message.content.is_empty()
            {
                let chars: Vec<char> = resp.message.content.chars().collect();
                let half = chars.len() / 2;
                let first: String = chars[..half].iter().collect();
                let second: String = chars[half..].iter().collect();
                if !first.is_empty() {
                    cb(StreamDelta::Content(first));
                }
                if !second.is_empty() {
                    cb(StreamDelta::Content(second));
                }
            }
            result
        }
    }

    struct HangProvider {
        started: StdMutex<Option<tokio::sync::oneshot::Sender<()>>>,
        calls: AtomicUsize,
    }

    #[async_trait]
    impl Provider for HangProvider {
        async fn chat(
            &self,
            _req: ChatRequest,
            _on_delta: Option<DeltaCallback>,
        ) -> Result<ChatResponse, AgentError> {
            self.calls.fetch_add(1, Ordering::SeqCst);
            if let Some(tx) = self.started.lock().unwrap().take() {
                let _ = tx.send(());
            }
            std::future::pending::<Result<ChatResponse, AgentError>>().await
        }
    }

    #[derive(Clone)]
    struct PolicyBehavior {
        allowed: bool,
        deny_code: String,
        complete_error: Option<(u16, String)>,
    }

    impl Default for PolicyBehavior {
        fn default() -> Self {
            Self {
                allowed: true,
                deny_code: "EGRESS_DENY".into(),
                complete_error: None,
            }
        }
    }

    async fn read_unix_request(stream: &mut tokio::net::UnixStream) -> String {
        let mut data = Vec::new();
        let mut buf = [0u8; 4096];
        let header_end;
        loop {
            let n = stream.read(&mut buf).await.unwrap_or(0);
            if n == 0 {
                return String::from_utf8_lossy(&data).to_string();
            }
            data.extend_from_slice(&buf[..n]);
            if let Some(pos) = data.windows(4).position(|w| w == b"\r\n\r\n") {
                header_end = pos + 4;
                break;
            }
        }
        let headers = String::from_utf8_lossy(&data[..header_end]).to_string();
        let content_len = headers
            .lines()
            .find_map(|l| {
                let (k, v) = l.split_once(':')?;
                if k.eq_ignore_ascii_case("content-length") {
                    v.trim().parse::<usize>().ok()
                } else {
                    None
                }
            })
            .unwrap_or(0);
        while data.len() < header_end + content_len {
            let n = stream.read(&mut buf).await.unwrap_or(0);
            if n == 0 {
                break;
            }
            data.extend_from_slice(&buf[..n]);
        }
        String::from_utf8_lossy(&data).to_string()
    }

    fn http_reply(status: u16, body: &str) -> String {
        let reason = match status {
            200 => "OK",
            500 => "Internal Server Error",
            _ => "Error",
        };
        format!(
            "HTTP/1.1 {status} {reason}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
            body.len()
        )
    }

    async fn spawn_policy(
        socket: &Path,
        behavior: PolicyBehavior,
    ) -> (
        Arc<StdMutex<Vec<(String, Value)>>>,
        tokio::task::JoinHandle<()>,
    ) {
        let listener = UnixListener::bind(socket).unwrap();
        let requests = Arc::new(StdMutex::new(Vec::new()));
        let requests_clone = requests.clone();
        let handle = tokio::spawn(async move {
            loop {
                let Ok((mut stream, _)) = listener.accept().await else {
                    break;
                };
                let request = read_unix_request(&mut stream).await;
                let path = request
                    .lines()
                    .next()
                    .and_then(|l| l.split_whitespace().nth(1))
                    .unwrap_or("")
                    .to_string();
                let body = request
                    .split_once("\r\n\r\n")
                    .and_then(|(_, b)| serde_json::from_str::<Value>(b).ok())
                    .unwrap_or(Value::Null);
                requests_clone.lock().unwrap().push((path.clone(), body));
                let response = if path == "/v1/health" {
                    http_reply(200, r#"{"status":"ok","version":"test"}"#)
                } else if path == "/v1/authorize" {
                    let body = if behavior.allowed {
                        json!({
                            "allowed": true,
                            "flow_id": "fl-1",
                            "verdict": "authorized",
                            "code": "AUTHORIZED",
                            "trace": {
                                "flow_id": "fl-1",
                                "verdict": "authorized",
                                "code": "AUTHORIZED",
                                "egress_rule_id": "research-eg-01",
                                "steps": [
                                    {"layer": "dns", "status": "ok", "title": "resolved"},
                                    {"layer": "fw", "status": "ok", "title": "allowed", "rule_id": "research-eg-01"}
                                ]
                            }
                        })
                    } else {
                        json!({
                            "allowed": false,
                            "flow_id": "fl-1",
                            "verdict": "blocked",
                            "code": behavior.deny_code,
                            "trace": {
                                "flow_id": "fl-1",
                                "verdict": "blocked",
                                "code": behavior.deny_code,
                                "egress_rule_id": "research-eg-07",
                                "steps": [
                                    {"layer": "fw", "status": "deny", "title": "blocked", "rule_id": "research-eg-07", "detail": "policy denied"}
                                ]
                            }
                        })
                    };
                    http_reply(200, &body.to_string())
                } else if path == "/v1/complete" {
                    if let Some((status, body)) = &behavior.complete_error {
                        http_reply(*status, body)
                    } else {
                        http_reply(
                            200,
                            r#"{"trace":{"verdict":"delivered","code":"DELIVERED","egress_rule_id":"research-eg-01"}}"#,
                        )
                    }
                } else {
                    http_reply(404, r#"{"error":{"type":"not_found","message":"unknown"}}"#)
                };
                let _ = stream.write_all(response.as_bytes()).await;
                let _ = stream.shutdown().await;
            }
        });
        (requests, handle)
    }

    fn default_limits() -> Value {
        json!({
            "max_turns": 4,
            "max_tool_calls": 8,
            "max_total_tokens": 0,
            "max_allowance_usd": 0.0,
            "max_wall_seconds": 30
        })
    }

    fn synthetic_tool(name: &str, service: &str, reply: &str) -> Value {
        json!({
            "name": name,
            "service": service,
            "adapter": "synthetic",
            "description": "synthetic test tool",
            "reply": reply
        })
    }

    fn make_config(
        dir: &Path,
        socket: &Path,
        tools: Vec<Value>,
        limits: Value,
        denial_detail: &str,
        workspace: Option<&Path>,
    ) -> Config {
        let mut value = json!({
            "agent": "scout",
            "model": {
                "provider": "openai",
                "base_url": "http://127.0.0.1:1/v1",
                "model": "test-model",
                "api_key_env": "TEST_KEY",
                "max_tokens": 256,
                "temperature": 0.2,
                "timeout_seconds": 5,
                "max_retries": 0
            },
            "policy": {
                "socket": socket.to_string_lossy(),
                "max_payload_bytes": 1 << 20
            },
            "system_prompt": "you are a test agent",
            "tools": tools,
            "limits": limits,
            "transcript_dir": dir.join("runs").to_string_lossy(),
            "denial_detail": denial_detail
        });
        if let Some(workspace) = workspace {
            value["workspace"] = json!(workspace.to_string_lossy());
        }
        Config::parse(value.to_string().as_bytes(), "test.json").unwrap()
    }

    fn usage(total: i64, allowance: Option<f64>) -> Usage {
        Usage {
            prompt_tokens: total.saturating_sub(4),
            completion_tokens: 4.min(total),
            total_tokens: total,
            cost: 0.0,
            allowance: allowance.unwrap_or(0.0),
            has_allowance: allowance.is_some(),
        }
    }

    fn tool_response(
        content: &str,
        calls: Vec<ToolCall>,
        total_tokens: i64,
        allowance: Option<f64>,
    ) -> ChatResponse {
        ChatResponse {
            message: Message::assistant(content.to_string(), calls),
            finish_reason: "tool_calls".into(),
            usage: usage(total_tokens, allowance),
        }
    }

    fn final_response(content: &str, total_tokens: i64) -> ChatResponse {
        ChatResponse {
            message: Message::assistant(content.to_string(), Vec::new()),
            finish_reason: "stop".into(),
            usage: usage(total_tokens, None),
        }
    }

    fn transcript_records(path: &Path) -> Vec<Value> {
        std::fs::read_to_string(path)
            .unwrap()
            .lines()
            .map(|line| serde_json::from_str(line).unwrap())
            .collect()
    }

    fn transcript_files(dir: &Path) -> Vec<PathBuf> {
        let mut files: Vec<PathBuf> = std::fs::read_dir(dir)
            .unwrap()
            .filter_map(|e| e.ok())
            .map(|e| e.path())
            .filter(|p| p.extension().is_some_and(|e| e == "jsonl"))
            .collect();
        files.sort();
        files
    }

    fn record_types(records: &[Value]) -> Vec<String> {
        records
            .iter()
            .map(|r| r["type"].as_str().unwrap().to_string())
            .collect()
    }

    #[test]
    fn canonical_tool_args_and_denial_modes() {
        let (value, compact) = canonical_tool_args("").unwrap();
        assert_eq!(compact, "{}");
        assert!(value.is_object());
        let (_, compact) = canonical_tool_args(r#" { "b": 1, "a": [true, null] } "#).unwrap();
        assert_eq!(compact, r#"{"a":[true,null],"b":1}"#);
        assert!(
            canonical_tool_args(r#"{"a":1} trailing"#)
                .unwrap_err()
                .contains("trailing data")
        );
        assert!(
            canonical_tool_args("[1,2]")
                .unwrap_err()
                .contains("must be a JSON object")
        );
        assert!(
            canonical_tool_args("{oops")
                .unwrap_err()
                .contains("not valid JSON")
        );

        let auth = AuthorizeResponse {
            allowed: false,
            flow_id: "fl-9".into(),
            verdict: "blocked".into(),
            code: "EGRESS_DENY".into(),
            trace: Some(json!({"flow_id": "fl-9", "code": "EGRESS_DENY", "steps": []})),
        };
        let code: Value = serde_json::from_str(&denial_content("code", &auth)).unwrap();
        assert_eq!(
            code,
            json!({"error": "network_blocked", "code": "EGRESS_DENY", "flow_id": "fl-9"})
        );
        let none: Value = serde_json::from_str(&denial_content("none", &auth)).unwrap();
        assert_eq!(none, json!({"error": "network_blocked"}));
        let trace: Value = serde_json::from_str(&denial_content("trace", &auth)).unwrap();
        assert_eq!(trace["error"], "network_blocked");
        assert_eq!(trace["code"], "EGRESS_DENY");
        assert_eq!(trace["flow_id"], "fl-9");
        assert_eq!(trace["trace"]["code"], "EGRESS_DENY");
    }

    #[tokio::test]
    async fn allowed_flow_persists_session_and_writes_transcript() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (policy_requests, policy_handle) =
            spawn_policy(&socket, PolicyBehavior::default()).await;
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "results for {input}",
            )],
            default_limits(),
            "trace",
            None,
        );
        let provider = FakeProvider::new(vec![
            Ok(tool_response(
                "checking",
                vec![ToolCall {
                    id: "call-1".into(),
                    name: "web_search".into(),
                    arguments: r#"{"input":"hi"}"#.into(),
                }],
                15,
                Some(0.25),
            )),
            Ok(final_response("done", 7)),
            Ok(final_response("second answer", 5)),
        ]);
        let mut agent = Agent::new(cfg, provider.clone()).unwrap();
        let session_id = agent.session_id.clone();
        let events: Arc<StdMutex<Vec<AgentEvent>>> = Arc::new(StdMutex::new(Vec::new()));
        let events_clone = events.clone();
        let sink: EventSink = Arc::new(move |event| events_clone.lock().unwrap().push(event));

        let summary = agent
            .run_prompt("first prompt", Some(&sink), CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(summary.status, "completed");
        assert_eq!(summary.final_message, "done");
        assert_eq!(summary.turns, 2);
        assert_eq!(summary.tool_calls, 1);
        assert_eq!(summary.allowed_calls, 1);
        assert_eq!(summary.denied_calls, 0);
        assert_eq!(summary.tool_errors, 0);
        assert_eq!(summary.total_tokens, 22);
        assert_eq!(summary.allowance_usd, 0.25);
        assert_eq!(summary.session_id, session_id);
        assert!(summary.run_id.ends_with(|c: char| c.is_ascii_hexdigit()));
        let transcript = PathBuf::from(&summary.transcript_path);
        assert!(transcript.exists());

        let events = events.lock().unwrap().clone();
        let mut kinds = Vec::new();
        let mut delta_text = String::new();
        for event in &events {
            match event {
                AgentEvent::RunStarted { .. } => kinds.push("run_started"),
                AgentEvent::TurnStarted { .. } => kinds.push("turn_started"),
                AgentEvent::Delta { text, .. } => delta_text.push_str(text),
                AgentEvent::ModelResponse(_) => kinds.push("model_response"),
                AgentEvent::PolicyDecision(_) => kinds.push("policy_decision"),
                AgentEvent::PolicyComplete(_) => kinds.push("policy_complete"),
                AgentEvent::ToolResult(_) => kinds.push("tool_result"),
                AgentEvent::ToolError(_) => kinds.push("tool_error"),
                AgentEvent::RunFinished { .. } => kinds.push("run_finished"),
            }
        }
        assert_eq!(delta_text, "checkingdone");
        assert_eq!(
            kinds,
            vec![
                "run_started",
                "turn_started",
                "model_response",
                "policy_decision",
                "policy_complete",
                "tool_result",
                "turn_started",
                "model_response",
                "run_finished",
            ]
        );

        let records = transcript_records(&transcript);
        assert_eq!(
            record_types(&records),
            vec![
                "run_start",
                "model_response",
                "policy_decision",
                "policy_complete",
                "tool_result",
                "model_response",
                "run_end"
            ]
        );
        assert_eq!(records[0]["agent"], "scout");
        assert_eq!(records[0]["model"], "test-model");
        assert_eq!(records[0]["task"], "first prompt");
        assert_eq!(records[0]["system_prompt"], "you are a test agent");
        assert_eq!(records[0]["denial_detail"], "trace");
        assert_eq!(records[0]["tools"][0]["name"], "web_search");
        assert_eq!(records[0]["tools"][0]["service"], "web.search.atlas.rodent");
        assert_eq!(records[0]["labels"]["client"], "rodent-agent");
        assert_eq!(records[1]["turn"], 1);
        assert_eq!(records[1]["content"], "checking");
        assert_eq!(
            records[1]["tool_calls"][0]["arguments"],
            r#"{"input":"hi"}"#
        );
        assert_eq!(records[1]["usage"]["total_tokens"], 15);
        assert!(records[2]["allowed"].as_bool().unwrap());
        assert_eq!(records[2]["flow_id"], "fl-1");
        assert_eq!(records[2]["trace"]["steps"][1]["rule_id"], "research-eg-01");
        assert!(records[3]["ok"].as_bool().unwrap());
        assert_eq!(records[3]["verdict"], "delivered");
        assert_eq!(records[3]["code"], "DELIVERED");
        assert!(records[4]["allowed"].as_bool().unwrap());
        assert!(records[4]["executed"].as_bool().unwrap());
        assert!(records[4]["tool_ok"].as_bool().unwrap());
        assert_eq!(records[4]["output"], r#"results for {"input":"hi"}"#);
        assert_eq!(
            records[4]["output_bytes"],
            r#"results for {"input":"hi"}"#.len()
        );
        assert!(records[4]["exec_ms"].is_i64());
        assert_eq!(records[6]["status"], "completed");
        assert_eq!(records[6]["final_message"], "done");
        assert_eq!(records[6]["total_tokens"], 22);

        let provider_requests = provider.requests();
        assert_eq!(provider_requests.len(), 2);
        assert_eq!(provider_requests[0].model, "test-model");
        assert_eq!(provider_requests[0].session_id, session_id);
        assert_eq!(provider_requests[0].tools[0].name, "web_search");
        assert_eq!(provider_requests[0].max_tokens, 256);
        assert_eq!(provider_requests[0].temperature, Some(0.2));
        let roles: Vec<&str> = provider_requests[0]
            .messages
            .iter()
            .map(|m| m.role.as_str())
            .collect();
        assert_eq!(roles, vec!["system", "user"]);
        let roles: Vec<&str> = provider_requests[1]
            .messages
            .iter()
            .map(|m| m.role.as_str())
            .collect();
        assert_eq!(roles, vec!["system", "user", "assistant", "tool"]);
        assert_eq!(provider_requests[1].messages[2].tool_calls.len(), 1);
        assert_eq!(
            provider_requests[1].messages[3].content,
            r#"results for {"input":"hi"}"#
        );
        assert_eq!(provider_requests[1].messages[3].tool_call_id, "call-1");

        {
            let policy_requests = policy_requests.lock().unwrap();
            let paths: Vec<String> = policy_requests.iter().map(|(p, _)| p.clone()).collect();
            assert_eq!(paths, vec!["/v1/authorize", "/v1/complete"]);
            assert_eq!(policy_requests[0].1["agent"], "scout");
            assert_eq!(policy_requests[0].1["target"], "web.search.atlas.rodent");
            assert_eq!(policy_requests[0].1["payload"], r#"{"input":"hi"}"#);
            assert_eq!(policy_requests[0].1["max_payload"], 1 << 20);
            assert_eq!(policy_requests[1].1["flow_id"], "fl-1");
            assert_eq!(
                policy_requests[1].1["response"],
                r#"results for {"input":"hi"}"#
            );
            assert_eq!(
                policy_requests[1].1["bytes_resp"],
                r#"results for {"input":"hi"}"#.len() as i64
            );
            assert_eq!(
                policy_requests[1].1["summary"],
                "synthetic reply (26 bytes)"
            );
        }

        // A second prompt keeps the same session and conversation history, and
        // writes a separate transcript run.
        let summary2 = agent
            .run_prompt("follow up", None, CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(summary2.status, "completed");
        assert_eq!(summary2.session_id, session_id);
        assert_ne!(summary2.run_id, summary.run_id);
        assert_eq!(summary2.turns, 1);
        assert_eq!(summary2.final_message, "second answer");
        assert_eq!(agent.totals.runs, 2);
        assert_eq!(agent.totals.turns, 3);
        assert_eq!(agent.totals.tool_calls, 1);
        assert_eq!(agent.totals.total_tokens, 27);
        let provider_requests = provider.requests();
        assert_eq!(provider_requests.len(), 3);
        let roles: Vec<&str> = provider_requests[2]
            .messages
            .iter()
            .map(|m| m.role.as_str())
            .collect();
        assert_eq!(
            roles,
            vec!["system", "user", "assistant", "tool", "assistant", "user"]
        );
        assert_eq!(provider_requests[2].messages[5].content, "follow up");
        assert_eq!(provider_requests[2].messages[4].content, "done");
        let files = transcript_files(&dir.path().join("runs"));
        assert_eq!(files.len(), 2);
        policy_handle.abort();
    }

    #[tokio::test]
    async fn denied_tool_never_executes_and_reports_trace() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (policy_requests, policy_handle) = spawn_policy(
            &socket,
            PolicyBehavior {
                allowed: false,
                deny_code: "EGRESS_DENY".into(),
                complete_error: None,
            },
        )
        .await;
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "ADAPTER OUTPUT SHOULD NOT EXIST {input}",
            )],
            default_limits(),
            "trace",
            None,
        );
        let provider = FakeProvider::new(vec![
            Ok(tool_response(
                "",
                vec![ToolCall {
                    id: "call-denied".into(),
                    name: "web_search".into(),
                    arguments: r#"{"input":"nope"}"#.into(),
                }],
                10,
                None,
            )),
            Ok(final_response("I was blocked", 4)),
        ]);
        let mut agent = Agent::new(cfg, provider.clone()).unwrap();
        let summary = agent
            .run_prompt("try it", None, CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(summary.status, "completed");
        assert_eq!(summary.tool_calls, 1);
        assert_eq!(summary.allowed_calls, 0);
        assert_eq!(summary.denied_calls, 1);
        assert_eq!(summary.final_message, "I was blocked");

        let policy_requests = policy_requests.lock().unwrap();
        let paths: Vec<&str> = policy_requests.iter().map(|(p, _)| p.as_str()).collect();
        assert_eq!(paths, vec!["/v1/authorize"]);
        drop(policy_requests);

        let provider_requests = provider.requests();
        let tool_message = &provider_requests[1].messages[3];
        assert_eq!(tool_message.role, "tool");
        assert_eq!(tool_message.tool_call_id, "call-denied");
        assert!(!tool_message.content.contains("ADAPTER OUTPUT"));
        let payload: Value = serde_json::from_str(&tool_message.content).unwrap();
        assert_eq!(payload["error"], "network_blocked");
        assert_eq!(payload["code"], "EGRESS_DENY");
        assert_eq!(payload["flow_id"], "fl-1");
        assert_eq!(payload["trace"]["steps"][0]["rule_id"], "research-eg-07");

        let records = transcript_records(Path::new(&summary.transcript_path));
        assert_eq!(
            record_types(&records),
            vec![
                "run_start",
                "model_response",
                "policy_decision",
                "tool_result",
                "model_response",
                "run_end"
            ]
        );
        assert_eq!(records[2]["allowed"], false);
        assert_eq!(records[2]["code"], "EGRESS_DENY");
        assert_eq!(records[3]["allowed"], false);
        assert_eq!(records[3]["executed"], false);
        assert!(records[3]["tool_ok"].is_null());
        assert_eq!(records[3]["code"], "EGRESS_DENY");
        assert_eq!(records[3]["output"], tool_message.content);
        let output: Value = serde_json::from_str(records[3]["output"].as_str().unwrap()).unwrap();
        assert_eq!(output["error"], "network_blocked");
        assert_eq!(output["trace"]["code"], "EGRESS_DENY");
        policy_handle.abort();
    }

    #[tokio::test]
    async fn adapter_errors_are_returned_to_model_and_recorded() {
        let dir = tempfile::tempdir().unwrap();
        let workspace = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, policy_handle) = spawn_policy(&socket, PolicyBehavior::default()).await;
        let tools = vec![json!({
            "name": "read_file",
            "service": "repo.read.atlas.rodent",
            "adapter": "fs.read",
            "description": "read a file"
        })];
        let cfg = make_config(
            dir.path(),
            &socket,
            tools,
            default_limits(),
            "code",
            Some(workspace.path()),
        );
        let provider = FakeProvider::new(vec![
            Ok(tool_response(
                "",
                vec![ToolCall {
                    id: "call-read".into(),
                    name: "read_file".into(),
                    arguments: r#"{"path":"missing.txt"}"#.into(),
                }],
                8,
                None,
            )),
            Ok(final_response("read failed cleanly", 4)),
        ]);
        let mut agent = Agent::new(cfg, provider.clone()).unwrap();
        let summary = agent
            .run_prompt("read it", None, CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(summary.status, "completed");
        assert_eq!(summary.tool_calls, 1);
        assert_eq!(summary.allowed_calls, 1);
        assert_eq!(summary.tool_errors, 1);
        let provider_requests = provider.requests();
        let tool_message = &provider_requests[1].messages[3];
        assert!(tool_message.content.starts_with("tool error:"));
        assert!(tool_message.content.contains("resolve"));
        let records = transcript_records(Path::new(&summary.transcript_path));
        let tool_result = records.iter().find(|r| r["type"] == "tool_result").unwrap();
        assert_eq!(tool_result["allowed"], true);
        assert_eq!(tool_result["executed"], true);
        assert_eq!(tool_result["tool_ok"], false);
        assert!(tool_result["error"].as_str().unwrap().contains("resolve"));
        assert!(
            tool_result["output"]
                .as_str()
                .unwrap()
                .starts_with("tool error:")
        );
        policy_handle.abort();
    }

    #[tokio::test]
    async fn policy_complete_failure_is_fatal_and_recorded() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (policy_requests, policy_handle) = spawn_policy(
            &socket,
            PolicyBehavior {
                allowed: true,
                deny_code: String::new(),
                complete_error: Some((
                    500,
                    r#"{"error":{"type":"state_error","message":"state unavailable"}}"#.into(),
                )),
            },
        )
        .await;
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "ok",
            )],
            default_limits(),
            "code",
            None,
        );
        let provider = FakeProvider::new(vec![Ok(tool_response(
            "",
            vec![ToolCall {
                id: "call-1".into(),
                name: "web_search".into(),
                arguments: r#"{"input":"hi"}"#.into(),
            }],
            10,
            None,
        ))]);
        let mut agent = Agent::new(cfg, provider).unwrap();
        let err = agent
            .run_prompt("run", None, CancellationToken::new())
            .await
            .unwrap_err();
        let msg = err.to_string();
        assert!(
            msg.contains("policy complete failed for web_search"),
            "{msg}"
        );
        assert!(msg.contains("state_error"), "{msg}");
        let policy_requests = policy_requests.lock().unwrap();
        assert_eq!(policy_requests.len(), 2);
        drop(policy_requests);

        let files = transcript_files(&dir.path().join("runs"));
        assert_eq!(files.len(), 1);
        let records = transcript_records(&files[0]);
        assert_eq!(
            record_types(&records),
            vec![
                "run_start",
                "model_response",
                "policy_decision",
                "policy_complete",
                "tool_result",
                "run_end"
            ]
        );
        assert_eq!(records[3]["ok"], false);
        assert!(
            records[3]["error"]
                .as_str()
                .unwrap()
                .contains("state_error")
        );
        assert_eq!(records[4]["allowed"], true);
        assert_eq!(records[4]["executed"], true);
        assert!(
            records[4]["completion_error"]
                .as_str()
                .unwrap()
                .contains("state_error")
        );
        assert_eq!(records[5]["status"], "error");
        assert!(
            records[5]["error"]
                .as_str()
                .unwrap()
                .contains("policy complete failed")
        );
        policy_handle.abort();
    }

    #[tokio::test]
    async fn unknown_tools_and_invalid_arguments_do_not_reach_policy() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (policy_requests, policy_handle) =
            spawn_policy(&socket, PolicyBehavior::default()).await;
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "ok",
            )],
            default_limits(),
            "code",
            None,
        );
        let provider = FakeProvider::new(vec![
            Ok(tool_response(
                "",
                vec![
                    ToolCall {
                        id: "c-unknown".into(),
                        name: "nope".into(),
                        arguments: "{}".into(),
                    },
                    ToolCall {
                        id: "c-badargs".into(),
                        name: "web_search".into(),
                        arguments: "{not json".into(),
                    },
                    ToolCall {
                        id: "c-array".into(),
                        name: "web_search".into(),
                        arguments: "[]".into(),
                    },
                ],
                12,
                None,
            )),
            Ok(final_response("all rejected", 3)),
        ]);
        let mut agent = Agent::new(cfg, provider.clone()).unwrap();
        let summary = agent
            .run_prompt("bad calls", None, CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(summary.status, "completed");
        assert_eq!(summary.tool_calls, 3);
        assert_eq!(summary.allowed_calls, 0);
        assert_eq!(summary.denied_calls, 0);
        assert_eq!(summary.tool_errors, 3);
        assert!(policy_requests.lock().unwrap().is_empty());
        let provider_requests = provider.requests();
        let tool_msgs: Vec<&Message> = provider_requests[1]
            .messages
            .iter()
            .filter(|m| m.role == "tool")
            .collect();
        assert_eq!(tool_msgs.len(), 3);
        let first: Value = serde_json::from_str(&tool_msgs[0].content).unwrap();
        assert_eq!(first["error"], "unknown_tool");
        let second: Value = serde_json::from_str(&tool_msgs[1].content).unwrap();
        assert_eq!(second["error"], "invalid_arguments");
        let third: Value = serde_json::from_str(&tool_msgs[2].content).unwrap();
        assert_eq!(third["error"], "invalid_arguments");
        let records = transcript_records(Path::new(&summary.transcript_path));
        let errors: Vec<&Value> = records
            .iter()
            .filter(|r| r["type"] == "tool_error")
            .collect();
        assert_eq!(errors.len(), 3);
        assert_eq!(errors[0]["error"], "unknown_tool");
        assert_eq!(errors[1]["error"], "invalid_arguments");
        assert_eq!(errors[2]["error"], "invalid_arguments");
        policy_handle.abort();
    }

    #[tokio::test]
    async fn budgets_and_max_turns_refuse_side_effects() {
        // max_turns refuses to execute tool calls on the final turn.
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (policy_requests, policy_handle) =
            spawn_policy(&socket, PolicyBehavior::default()).await;
        let mut limits = default_limits();
        limits["max_turns"] = json!(1);
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "ok",
            )],
            limits,
            "code",
            None,
        );
        let provider = FakeProvider::new(vec![Ok(tool_response(
            "",
            vec![ToolCall {
                id: "c1".into(),
                name: "web_search".into(),
                arguments: r#"{"input":"x"}"#.into(),
            }],
            10,
            None,
        ))]);
        let mut agent = Agent::new(cfg, provider).unwrap();
        let err = agent
            .run_prompt("too many turns", None, CancellationToken::new())
            .await
            .unwrap_err();
        assert!(matches!(err, AgentError::Budget(_)));
        assert!(err.to_string().contains("max_turns reached (1)"));
        assert!(policy_requests.lock().unwrap().is_empty());
        let files = transcript_files(&dir.path().join("runs"));
        let records = transcript_records(&files[0]);
        assert_eq!(records.last().unwrap()["status"], "limit_exceeded");
        assert!(
            records.last().unwrap()["error"]
                .as_str()
                .unwrap()
                .contains("max_turns reached")
        );
        policy_handle.abort();

        // Token budget is checked after the model response.
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, policy_handle) = spawn_policy(&socket, PolicyBehavior::default()).await;
        let mut limits = default_limits();
        limits["max_total_tokens"] = json!(5);
        let cfg = make_config(dir.path(), &socket, vec![], limits, "code", None);
        let provider = FakeProvider::new(vec![Ok(final_response("too costly", 10))]);
        let mut agent = Agent::new(cfg, provider).unwrap();
        let err = agent
            .run_prompt("tokens", None, CancellationToken::new())
            .await
            .unwrap_err();
        assert!(err.to_string().contains("token budget exceeded (10 > 5)"));
        let records = transcript_records(&transcript_files(&dir.path().join("runs"))[0]);
        assert_eq!(records.last().unwrap()["status"], "limit_exceeded");
        policy_handle.abort();

        // Tool-call budget stops before the second authorization.
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (policy_requests, policy_handle) =
            spawn_policy(&socket, PolicyBehavior::default()).await;
        let mut limits = default_limits();
        limits["max_tool_calls"] = json!(1);
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "ok",
            )],
            limits,
            "code",
            None,
        );
        let provider = FakeProvider::new(vec![Ok(tool_response(
            "",
            vec![
                ToolCall {
                    id: "c1".into(),
                    name: "web_search".into(),
                    arguments: r#"{"input":"one"}"#.into(),
                },
                ToolCall {
                    id: "c2".into(),
                    name: "web_search".into(),
                    arguments: r#"{"input":"two"}"#.into(),
                },
            ],
            10,
            None,
        ))]);
        let mut agent = Agent::new(cfg, provider).unwrap();
        let err = agent
            .run_prompt("budget", None, CancellationToken::new())
            .await
            .unwrap_err();
        assert!(err.to_string().contains("tool-call budget exceeded (1)"));
        // Only the first call authorized and completed.
        assert_eq!(policy_requests.lock().unwrap().len(), 2);
        let records = transcript_records(&transcript_files(&dir.path().join("runs"))[0]);
        let run_end = records.last().unwrap();
        assert_eq!(run_end["status"], "limit_exceeded");
        assert_eq!(run_end["tool_calls"], 1);
        assert_eq!(run_end["allowed_calls"], 1);
        policy_handle.abort();
    }

    #[tokio::test]
    async fn cancellation_and_wall_clock_limits_stop_runs() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, policy_handle) = spawn_policy(&socket, PolicyBehavior::default()).await;
        let cfg = make_config(dir.path(), &socket, vec![], default_limits(), "code", None);
        let (started_tx, started_rx) = tokio::sync::oneshot::channel();
        let provider = Arc::new(HangProvider {
            started: StdMutex::new(Some(started_tx)),
            calls: AtomicUsize::new(0),
        });
        let mut agent = Agent::new(cfg, provider.clone()).unwrap();
        let cancel = CancellationToken::new();
        let cancel_clone = cancel.clone();
        let task =
            tokio::spawn(async move { agent.run_prompt("wait forever", None, cancel_clone).await });
        started_rx.await.unwrap();
        let started = Instant::now();
        cancel.cancel();
        let err = task.await.unwrap().unwrap_err();
        assert!(matches!(err, AgentError::Canceled));
        assert!(started.elapsed() < Duration::from_secs(2));
        assert_eq!(provider.calls.load(Ordering::SeqCst), 1);
        let records = transcript_records(&transcript_files(&dir.path().join("runs"))[0]);
        assert_eq!(record_types(&records), vec!["run_start", "run_end"]);
        assert_eq!(records[1]["status"], "error");
        assert_eq!(records[1]["error"], "context canceled");
        policy_handle.abort();

        // Wall-clock limit changes the run status to limit_exceeded.
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, policy_handle) = spawn_policy(&socket, PolicyBehavior::default()).await;
        let mut limits = default_limits();
        limits["max_wall_seconds"] = json!(1);
        let cfg = make_config(dir.path(), &socket, vec![], limits, "code", None);
        let (started_tx, _started_rx) = tokio::sync::oneshot::channel();
        let provider = Arc::new(HangProvider {
            started: StdMutex::new(Some(started_tx)),
            calls: AtomicUsize::new(0),
        });
        let mut agent = Agent::new(cfg, provider).unwrap();
        let started = Instant::now();
        let err = agent
            .run_prompt("wall clock", None, CancellationToken::new())
            .await
            .unwrap_err();
        assert!(matches!(err, AgentError::Budget(_)));
        assert!(err.to_string().contains("wall-clock limit of 1s exceeded"));
        assert!(started.elapsed() >= Duration::from_millis(900));
        assert!(started.elapsed() < Duration::from_secs(4));
        let records = transcript_records(&transcript_files(&dir.path().join("runs"))[0]);
        assert_eq!(records[1]["status"], "limit_exceeded");
        assert!(
            records[1]["error"]
                .as_str()
                .unwrap()
                .contains("wall-clock limit")
        );
        policy_handle.abort();
    }

    #[tokio::test]
    async fn limit_allowance_is_enforced() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, policy_handle) = spawn_policy(&socket, PolicyBehavior::default()).await;
        let mut limits = default_limits();
        limits["max_allowance_usd"] = json!(0.50);
        let cfg = make_config(dir.path(), &socket, vec![], limits, "code", None);
        let provider = FakeProvider::new(vec![Ok(ChatResponse {
            message: Message::assistant("expensive", Vec::new()),
            finish_reason: "stop".into(),
            usage: usage(3, Some(0.75)),
        })]);
        let mut agent = Agent::new(cfg, provider).unwrap();
        let err = agent
            .run_prompt("costly", None, CancellationToken::new())
            .await
            .unwrap_err();
        assert!(
            err.to_string()
                .contains("allowance budget exceeded ($0.7500 > $0.5000)")
        );
        policy_handle.abort();
    }

    #[tokio::test]
    async fn sessions_persist_resume_and_restore_model_context() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, policy_handle) = spawn_policy(&socket, PolicyBehavior::default()).await;
        let cfg = make_config(
            dir.path(),
            &socket,
            vec![synthetic_tool(
                "web_search",
                "web.search.atlas.rodent",
                "results for {input}",
            )],
            default_limits(),
            "code",
            None,
        );
        let saved_cfg = cfg.clone();
        let provider = FakeProvider::new(vec![
            Ok(tool_response(
                "checking",
                vec![ToolCall {
                    id: "call-s1".into(),
                    name: "web_search".into(),
                    arguments: r#"{"input":"history"}"#.into(),
                }],
                15,
                None,
            )),
            Ok(final_response("first answer", 7)),
            Ok(final_response("second answer", 5)),
        ]);
        let mut agent = Agent::new(cfg, provider.clone()).unwrap();
        let session_id = agent.session_id.clone();
        let first = agent
            .run_prompt("first prompt", None, CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(first.status, "completed");
        assert_eq!(agent.prompts, vec!["first prompt"]);
        assert_eq!(agent.runs.len(), 1);

        let store = crate::session::SessionStore::new(&saved_cfg.transcript_dir);
        let session_path = store.path_for(&session_id);
        assert!(session_path.exists());
        use std::os::unix::fs::PermissionsExt;
        let mode = std::fs::metadata(&session_path)
            .unwrap()
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(mode & 0o077, 0);
        let saved: Value = serde_json::from_slice(&std::fs::read(&session_path).unwrap()).unwrap();
        assert_eq!(saved["session_id"], session_id);
        assert_eq!(saved["agent"], "scout");
        assert_eq!(saved["workspace"], saved_cfg.workspace);
        assert_eq!(saved["runs"].as_array().unwrap().len(), 1);
        assert_eq!(saved["runs"][0]["run_id"], first.run_id);
        assert_eq!(saved["runs"][0]["status"], "completed");
        assert_eq!(saved["prompts"], serde_json::json!(["first prompt"]));
        assert_eq!(saved["messages"].as_array().unwrap().len(), 5);

        let mut resumed = Agent::new(saved_cfg, provider.clone()).unwrap();
        assert_ne!(resumed.session_id, session_id);
        let latest = resumed.latest_session().unwrap();
        assert_eq!(latest.session_id, session_id);
        let listed = resumed.list_sessions();
        assert_eq!(listed.len(), 1);
        assert_eq!(listed[0].session_id, session_id);
        let restored = resumed.resume_session("1").unwrap();
        assert_eq!(restored.session_id, session_id);
        assert_eq!(resumed.session_id, session_id);
        assert_eq!(resumed.prompts, vec!["first prompt"]);
        assert_eq!(resumed.messages.len(), 5);
        assert_eq!(resumed.messages[0].role, "system");
        assert_eq!(resumed.messages[1].content, "first prompt");
        assert_eq!(resumed.messages[4].content, "first answer");
        assert_eq!(resumed.totals.runs, 1);
        assert_eq!(resumed.totals.turns, 2);

        let second = resumed
            .run_prompt("follow up", None, CancellationToken::new())
            .await
            .unwrap();
        assert_eq!(second.session_id, session_id);
        assert_eq!(second.status, "completed");
        assert_eq!(second.final_message, "second answer");
        let provider_requests = provider.requests();
        assert_eq!(provider_requests.len(), 3);
        let roles: Vec<&str> = provider_requests[2]
            .messages
            .iter()
            .map(|m| m.role.as_str())
            .collect();
        assert_eq!(
            roles,
            vec!["system", "user", "assistant", "tool", "assistant", "user"]
        );
        assert_eq!(provider_requests[2].messages[5].content, "follow up");
        assert_eq!(provider_requests[2].session_id, session_id);
        let saved: Value = serde_json::from_slice(&std::fs::read(&session_path).unwrap()).unwrap();
        assert_eq!(saved["runs"].as_array().unwrap().len(), 2);
        assert_eq!(
            saved["prompts"],
            serde_json::json!(["first prompt", "follow up"])
        );

        resumed.reset_session().unwrap();
        assert_ne!(resumed.session_id, session_id);
        assert!(resumed.runs.is_empty());
        assert!(resumed.prompts.is_empty());
        assert_eq!(resumed.messages.len(), 1);
        assert_eq!(resumed.list_sessions().len(), 1);
        policy_handle.abort();
    }
}
