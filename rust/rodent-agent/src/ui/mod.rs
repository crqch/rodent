use std::collections::{HashMap, HashSet};
use std::fs;
use std::io::{self, Stdout};
use std::path::Path;
use std::sync::Arc;
use std::time::{Duration, Instant};

use crossterm::cursor;
use crossterm::event::{
    DisableBracketedPaste, DisableMouseCapture, EnableBracketedPaste, EnableMouseCapture, Event,
    EventStream, KeyCode, KeyEvent, KeyEventKind, KeyModifiers, MouseButton, MouseEvent,
    MouseEventKind,
};
use crossterm::execute;
use crossterm::terminal::{
    EnterAlternateScreen, LeaveAlternateScreen, disable_raw_mode, enable_raw_mode,
};
use futures_util::StreamExt;
use ratatui::backend::CrosstermBackend;
use ratatui::layout::{Constraint, Direction, Layout, Rect};
use ratatui::style::{Color, Modifier, Style};
use ratatui::text::{Line, Span};
use ratatui::widgets::{Block, Borders, Clear, Paragraph};
use ratatui::{Frame, Terminal};
use tokio::sync::Mutex;
use tokio::sync::mpsc::{UnboundedReceiver, UnboundedSender, unbounded_channel};
use tokio::task::JoinHandle;
use tokio_util::sync::CancellationToken;
use unicode_width::{UnicodeWidthChar, UnicodeWidthStr};

use crate::agent::{
    Agent, AgentEvent, EventSink, ModelResponseEvent, PolicyCompleteEvent, PolicyDecisionEvent,
    ToolErrorEvent, ToolResultEvent,
};
use crate::error::AgentError;
use crate::provider::{ToolCall, Usage};
use crate::session::SessionFile;
use crate::transcript::RunSummary;

#[allow(clippy::large_enum_variant)]
pub enum UiEvent {
    Agent(AgentEvent),
    Finished(Option<String>),
}

pub struct UiOptions {
    pub key_source: String,
    pub daemon_label: String,
    pub color: bool,
    pub initial_input: String,
}

#[allow(clippy::large_enum_variant)]
#[derive(Debug, Clone)]
enum DisplayItem {
    User {
        text: String,
    },
    Assistant {
        turn: i64,
        text: String,
        streaming: bool,
    },
    ToolCall {
        turn: i64,
        index: i64,
        id: String,
        tool: String,
        service: String,
        args: String,
        decision: Option<PolicyDecisionEvent>,
        complete: Option<PolicyCompleteEvent>,
        result: Option<ToolResultEvent>,
        input_error: Option<ToolErrorEvent>,
    },
    RunEnd {
        summary: RunSummary,
        error: Option<String>,
    },
    Notice {
        text: String,
        is_error: bool,
    },
}

pub struct App {
    agent: Arc<Mutex<Agent>>,
    tx: UnboundedSender<UiEvent>,
    rx: Option<UnboundedReceiver<UiEvent>>,
    key_source: String,
    daemon_label: String,
    session_id: String,
    agent_name: String,
    model_name: String,
    base_url: String,
    socket_path: String,
    workspace_display: String,
    tool_services: HashMap<String, String>,
    tool_infos: Vec<(String, String, String)>,
    items: Vec<DisplayItem>,
    input: Vec<char>,
    cursor: usize,
    history: Vec<String>,
    history_pos: Option<usize>,
    draft_before_history: String,
    running: bool,
    run_finished_seen: bool,
    cancel_token: Option<CancellationToken>,
    cancel_requested: bool,
    run_started: Option<Instant>,
    current_turn: i64,
    transcript_path: Option<String>,
    last_summary: Option<RunSummary>,
    focus_tool: Option<usize>,
    expanded_items: HashSet<usize>,
    line_owners: Vec<Option<usize>>,
    transcript_area: Rect,
    show_help: bool,
    scroll: usize,
    max_scroll: usize,
    auto_scroll: bool,
    should_quit: bool,
    color: bool,
    task: Option<JoinHandle<()>>,
}

impl App {
    pub fn new(agent: Agent, opts: UiOptions) -> Self {
        let (tx, rx) = unbounded_channel();
        let initial_session = agent.session_file();
        let agent_name = agent.config.agent.clone();
        let model_name = agent.config.model.model.clone();
        let base_url = agent.config.model.base_url.clone();
        let socket_path = agent.config.policy.socket.clone();
        let workspace_display = agent.workspace_display.clone();
        let session_id = agent.session_id.clone();
        let tool_infos = agent.tool_infos();
        let tool_services = tool_infos
            .iter()
            .map(|(name, service, _)| (name.clone(), service.clone()))
            .collect();
        let starting_input = sanitize_text(&opts.initial_input);
        let input: Vec<char> = starting_input.chars().collect();
        let cursor = input.len();
        let mut app = Self {
            agent: Arc::new(Mutex::new(agent)),
            tx,
            rx: Some(rx),
            key_source: opts.key_source,
            daemon_label: opts.daemon_label,
            session_id,
            agent_name,
            model_name,
            base_url,
            socket_path,
            workspace_display,
            tool_services,
            tool_infos,
            items: Vec::new(),
            input,
            cursor,
            history: Vec::new(),
            history_pos: None,
            draft_before_history: String::new(),
            running: false,
            run_finished_seen: true,
            cancel_token: None,
            cancel_requested: false,
            run_started: None,
            current_turn: 0,
            transcript_path: None,
            last_summary: None,
            focus_tool: None,
            expanded_items: HashSet::new(),
            line_owners: Vec::new(),
            transcript_area: Rect::new(0, 0, 0, 0),
            show_help: false,
            scroll: 0,
            max_scroll: 0,
            auto_scroll: true,
            should_quit: false,
            color: opts.color,
            task: None,
        };
        if !initial_session.runs.is_empty() {
            let run_count = initial_session.runs.len();
            let short = initial_session.short_id();
            app.load_session_history(&initial_session);
            app.push_notice(
                format!(
                    "Resumed session {short} ({run_count} saved run(s)). /new starts a fresh session; /sessions lists history."
                ),
                false,
            );
        }
        app
    }

    fn load_session_history(&mut self, session: &SessionFile) {
        self.items.clear();
        self.focus_tool = None;
        self.expanded_items.clear();
        self.line_owners.clear();
        self.last_summary = None;
        self.transcript_path = None;
        self.scroll = usize::MAX;
        self.max_scroll = 0;
        self.auto_scroll = true;
        self.history = session.prompts.clone();
        self.history_pos = None;
        self.draft_before_history.clear();
        self.session_id = session.session_id.clone();
        let prompts: Vec<String> = if session.prompts.len() >= session.runs.len() {
            session.prompts.clone()
        } else {
            session
                .messages
                .iter()
                .filter(|m| m.role == "user")
                .map(|m| m.content.clone())
                .collect()
        };
        for (run_idx, run) in session.runs.iter().enumerate() {
            if let Some(prompt) = prompts.get(run_idx)
                && !prompt.is_empty()
            {
                self.items.push(DisplayItem::User {
                    text: prompt.clone(),
                });
            }
            let path = Path::new(&run.transcript_path);
            match fs::read_to_string(path) {
                Ok(data) => {
                    for line in data.lines() {
                        if line.trim().is_empty() {
                            continue;
                        }
                        if let Ok(record) = serde_json::from_str::<serde_json::Value>(line) {
                            self.replay_record(&record);
                        }
                    }
                }
                Err(err) => {
                    self.push_notice(
                        format!(
                            "History transcript unavailable: {} ({err})",
                            run.transcript_path
                        ),
                        true,
                    );
                }
            }
            self.transcript_path = Some(run.transcript_path.clone());
        }
        self.scroll = usize::MAX;
    }

    fn replay_record(&mut self, record: &serde_json::Value) {
        let Some(kind) = record.get("type").and_then(|v| v.as_str()) else {
            return;
        };
        let text = |key: &str| {
            record
                .get(key)
                .and_then(|v| v.as_str())
                .unwrap_or("")
                .to_string()
        };
        let num = |key: &str| record.get(key).and_then(|v| v.as_i64()).unwrap_or(0);
        let boolean = |key: &str| record.get(key).and_then(|v| v.as_bool()).unwrap_or(false);
        let optional_text = |key: &str| {
            record
                .get(key)
                .and_then(|v| v.as_str())
                .map(ToString::to_string)
        };
        let optional_trace = |key: &str| record.get(key).filter(|v| !v.is_null()).cloned();
        match kind {
            "model_response" => {
                let tool_calls = record
                    .get("tool_calls")
                    .and_then(|v| v.as_array())
                    .map(|arr| {
                        arr.iter()
                            .map(|call| ToolCall {
                                id: call
                                    .get("id")
                                    .and_then(|v| v.as_str())
                                    .unwrap_or("")
                                    .to_string(),
                                name: call
                                    .get("name")
                                    .and_then(|v| v.as_str())
                                    .unwrap_or("")
                                    .to_string(),
                                arguments: call
                                    .get("arguments")
                                    .and_then(|v| v.as_str())
                                    .unwrap_or("")
                                    .to_string(),
                            })
                            .collect()
                    })
                    .unwrap_or_default();
                let usage = record
                    .get("usage")
                    .cloned()
                    .and_then(|v| serde_json::from_value::<Usage>(v).ok())
                    .unwrap_or_default()
                    .normalize();
                self.on_model_response(ModelResponseEvent {
                    turn: num("turn"),
                    latency_ms: num("latency_ms"),
                    content: text("content"),
                    tool_calls,
                    finish_reason: text("finish_reason"),
                    usage,
                });
            }
            "policy_decision" => {
                self.on_agent_event(AgentEvent::PolicyDecision(PolicyDecisionEvent {
                    turn: num("turn"),
                    tool_call_index: num("tool_call_index"),
                    tool_call_id: text("tool_call_id"),
                    tool: text("tool"),
                    service: text("service"),
                    allowed: boolean("allowed"),
                    flow_id: text("flow_id"),
                    verdict: text("verdict"),
                    code: text("code"),
                    latency_ms: num("latency_ms"),
                    trace: optional_trace("trace"),
                }));
            }
            "policy_complete" => {
                self.on_agent_event(AgentEvent::PolicyComplete(PolicyCompleteEvent {
                    turn: num("turn"),
                    tool_call_index: num("tool_call_index"),
                    tool_call_id: text("tool_call_id"),
                    tool: text("tool"),
                    flow_id: text("flow_id"),
                    ok: boolean("ok"),
                    verdict: text("verdict"),
                    code: text("code"),
                    latency_ms: num("latency_ms"),
                    trace: optional_trace("trace"),
                    error: optional_text("error"),
                }));
            }
            "tool_result" => {
                self.on_agent_event(AgentEvent::ToolResult(ToolResultEvent {
                    turn: num("turn"),
                    tool_call_index: num("tool_call_index"),
                    tool_call_id: text("tool_call_id"),
                    tool: text("tool"),
                    service: text("service"),
                    allowed: boolean("allowed"),
                    executed: boolean("executed"),
                    tool_ok: record.get("tool_ok").and_then(|v| v.as_bool()),
                    flow_id: text("flow_id"),
                    output: text("output"),
                    output_bytes: num("output_bytes").max(0) as usize,
                    summary: text("summary"),
                    error: text("error"),
                    exec_ms: record.get("exec_ms").and_then(|v| v.as_i64()),
                    code: text("code"),
                    completion_error: optional_text("completion_error"),
                }));
            }
            "tool_error" => {
                self.on_agent_event(AgentEvent::ToolError(ToolErrorEvent {
                    turn: num("turn"),
                    tool_call_index: num("tool_call_index"),
                    tool_call_id: text("tool_call_id"),
                    tool: text("tool"),
                    error: text("error"),
                    message: text("message"),
                }));
            }
            "run_end" => {
                if let Ok(summary) = serde_json::from_value::<RunSummary>(record.clone()) {
                    let error = if summary.error.is_empty() {
                        None
                    } else {
                        Some(summary.error.clone())
                    };
                    self.on_agent_event(AgentEvent::RunFinished { summary, error });
                }
            }
            _ => {}
        }
    }

    pub fn take_receiver(&mut self) -> Option<UnboundedReceiver<UiEvent>> {
        self.rx.take()
    }

    pub fn should_quit(&self) -> bool {
        self.should_quit
    }

    pub fn input_text(&self) -> String {
        self.input.iter().collect()
    }

    #[cfg(test)]
    fn is_running(&self) -> bool {
        self.running
    }

    fn style(&self, color: Color, bold: bool) -> Style {
        let mut style = Style::default();
        if self.color {
            style = style.fg(color);
        }
        if bold {
            style = style.add_modifier(Modifier::BOLD);
        }
        style
    }

    fn dim_style(&self) -> Style {
        if self.color {
            Style::default().fg(Color::DarkGray)
        } else {
            Style::default().add_modifier(Modifier::DIM)
        }
    }

    fn follow(&mut self) {
        if self.auto_scroll {
            self.scroll = usize::MAX;
        }
    }

    pub fn push_notice(&mut self, text: impl Into<String>, is_error: bool) {
        self.items.push(DisplayItem::Notice {
            text: text.into(),
            is_error,
        });
        self.follow();
    }

    fn insert_text(&mut self, text: &str) {
        let cleaned = sanitize_text(text);
        for (offset, ch) in cleaned.chars().enumerate() {
            self.input.insert(self.cursor + offset, ch);
        }
        self.cursor += cleaned.chars().count();
    }

    fn insert_newline(&mut self) {
        self.input.insert(self.cursor, '\n');
        self.cursor += 1;
    }

    fn find_assistant_for_turn(&self, turn: i64) -> Option<usize> {
        self.items.iter().rposition(|item| {
            matches!(
                item,
                DisplayItem::Assistant {
                    turn: t,
                    streaming: true,
                    ..
                } if *t == turn
            )
        })
    }

    fn find_tool_call(&self, turn: i64, index: i64, tool_call_id: &str) -> Option<usize> {
        self.items.iter().rposition(|item| match item {
            DisplayItem::ToolCall {
                turn: t,
                index: i,
                id,
                ..
            } => *t == turn && (*i == index || (!tool_call_id.is_empty() && id == tool_call_id)),
            _ => false,
        })
    }

    fn on_agent_event(&mut self, event: AgentEvent) {
        match event {
            AgentEvent::RunStarted {
                run_id: _,
                transcript_path,
            } => {
                self.transcript_path = Some(transcript_path);
                self.run_finished_seen = false;
            }
            AgentEvent::TurnStarted { turn } => {
                self.current_turn = turn;
            }
            AgentEvent::Delta { turn, text } => {
                if let Some(idx) = self.find_assistant_for_turn(turn) {
                    if let DisplayItem::Assistant { text: body, .. } = &mut self.items[idx] {
                        body.push_str(&text);
                    }
                } else {
                    self.items.push(DisplayItem::Assistant {
                        turn,
                        text,
                        streaming: true,
                    });
                }
                self.follow();
            }
            AgentEvent::ModelResponse(ev) => self.on_model_response(ev),
            AgentEvent::PolicyDecision(ev) => {
                if let Some(idx) =
                    self.find_tool_call(ev.turn, ev.tool_call_index, &ev.tool_call_id)
                    && let DisplayItem::ToolCall {
                        service, decision, ..
                    } = &mut self.items[idx]
                {
                    if service.is_empty() {
                        *service = ev.service.clone();
                    }
                    *decision = Some(ev);
                }
                self.follow();
            }
            AgentEvent::PolicyComplete(ev) => {
                if let Some(idx) =
                    self.find_tool_call(ev.turn, ev.tool_call_index, &ev.tool_call_id)
                    && let DisplayItem::ToolCall { complete, .. } = &mut self.items[idx]
                {
                    *complete = Some(ev);
                }
                self.follow();
            }
            AgentEvent::ToolResult(ev) => {
                if let Some(idx) =
                    self.find_tool_call(ev.turn, ev.tool_call_index, &ev.tool_call_id)
                    && let DisplayItem::ToolCall {
                        service, result, ..
                    } = &mut self.items[idx]
                {
                    if service.is_empty() {
                        *service = ev.service.clone();
                    }
                    *result = Some(ev);
                }
                self.follow();
            }
            AgentEvent::ToolError(ev) => {
                if let Some(idx) =
                    self.find_tool_call(ev.turn, ev.tool_call_index, &ev.tool_call_id)
                {
                    if let DisplayItem::ToolCall { input_error, .. } = &mut self.items[idx] {
                        *input_error = Some(ev);
                    }
                } else {
                    self.items.push(DisplayItem::ToolCall {
                        turn: ev.turn,
                        index: ev.tool_call_index,
                        id: ev.tool_call_id.clone(),
                        tool: ev.tool.clone(),
                        service: String::new(),
                        args: String::new(),
                        decision: None,
                        complete: None,
                        result: None,
                        input_error: Some(ev),
                    });
                }
                self.follow();
            }
            AgentEvent::RunFinished { summary, error } => {
                self.run_finished_seen = true;
                self.last_summary = Some(summary.clone());
                self.items.push(DisplayItem::RunEnd { summary, error });
                self.follow();
            }
        }
    }

    fn on_model_response(&mut self, ev: ModelResponseEvent) {
        if let Some(idx) = self.find_assistant_for_turn(ev.turn) {
            if let DisplayItem::Assistant {
                text, streaming, ..
            } = &mut self.items[idx]
            {
                if !ev.content.is_empty() || text.is_empty() {
                    *text = ev.content.clone();
                }
                *streaming = false;
            }
        } else {
            self.items.push(DisplayItem::Assistant {
                turn: ev.turn,
                text: ev.content.clone(),
                streaming: false,
            });
        }
        for (i, call) in ev.tool_calls.iter().enumerate() {
            let service = self
                .tool_services
                .get(&call.name)
                .cloned()
                .unwrap_or_default();
            self.items.push(DisplayItem::ToolCall {
                turn: ev.turn,
                index: i as i64,
                id: call.id.clone(),
                tool: call.name.clone(),
                service,
                args: call.arguments.clone(),
                decision: None,
                complete: None,
                result: None,
                input_error: None,
            });
        }
        self.follow();
    }

    pub fn on_ui_event(&mut self, event: UiEvent) {
        match event {
            UiEvent::Agent(ev) => self.on_agent_event(ev),
            UiEvent::Finished(err) => {
                self.running = false;
                self.task = None;
                self.cancel_token = None;
                self.cancel_requested = false;
                self.run_started = None;
                if !self.run_finished_seen {
                    let msg =
                        err.unwrap_or_else(|| "run failed before writing a transcript".into());
                    self.push_notice(format!("run failed: {msg}"), true);
                    self.run_finished_seen = true;
                } else if let Some(msg) = err
                    && self
                        .last_summary
                        .as_ref()
                        .is_some_and(|s| s.status == "completed")
                {
                    self.push_notice(format!("post-run error: {msg}"), true);
                }
                self.follow();
            }
        }
    }

    fn start_cancel(&mut self) {
        if !self.running || self.cancel_requested {
            return;
        }
        self.cancel_requested = true;
        if let Some(token) = &self.cancel_token {
            token.cancel();
        }
    }

    async fn handle_command(&mut self, command_line: &str) {
        let trimmed = command_line.trim();
        let (cmd, rest) = match trimmed.split_once(char::is_whitespace) {
            Some((c, r)) => (c, r.trim()),
            None => (trimmed, ""),
        };
        match cmd {
            "/help" => {
                self.show_help = true;
            }
            "/quit" | "/exit" => {
                if self.running {
                    self.push_notice(
                        "Cannot quit while a run is active. Press Esc to cancel first.",
                        true,
                    );
                } else {
                    self.should_quit = true;
                }
            }
            "/new" => {
                if self.running {
                    self.push_notice("Cancel the active run before starting a new session.", true);
                } else {
                    let mut guard = self.agent.lock().await;
                    match guard.reset_session() {
                        Ok(()) => {
                            self.workspace_display = guard.workspace_display.clone();
                            self.session_id = guard.session_id.clone();
                            drop(guard);
                            self.items.clear();
                            self.focus_tool = None;
                            self.last_summary = None;
                            self.transcript_path = None;
                            self.scroll = 0;
                            self.max_scroll = 0;
                            self.auto_scroll = true;
                            self.push_notice("Started a new session.", false);
                        }
                        Err(e) => {
                            drop(guard);
                            self.push_notice(format!("new session failed: {e}"), true);
                        }
                    }
                }
            }
            "/transcript" => {
                let msg = match &self.transcript_path {
                    Some(p) => format!("Transcript: {p}"),
                    None => "No transcript yet; submit a prompt first.".to_string(),
                };
                self.push_notice(msg, false);
            }
            "/status" => {
                self.push_notice(
                    format!(
                        "session {} · agent {} · model {} @ {} · rodentd {} (socket {}) · key {} · workspace {}",
                        self.session_id,
                        self.agent_name,
                        self.model_name,
                        self.base_url,
                        self.daemon_label,
                        self.socket_path,
                        self.key_source,
                        if self.workspace_display.is_empty() {
                            "(none)"
                        } else {
                            &self.workspace_display
                        }
                    ),
                    false,
                );
            }
            "/sessions" => {
                if self.running {
                    self.push_notice(
                        "Cancel the active run before listing or resuming sessions.",
                        true,
                    );
                } else {
                    let guard = self.agent.lock().await;
                    let sessions = guard.list_sessions();
                    let current = guard.session_id.clone();
                    drop(guard);
                    if sessions.is_empty() {
                        self.push_notice("No saved sessions yet.", false);
                    } else {
                        let mut msg =
                            String::from("Saved sessions (newest first; /resume <number|id>):");
                        for (i, session) in sessions.iter().enumerate() {
                            let marker = if session.session_id == current {
                                "*"
                            } else {
                                " "
                            };
                            let when = session
                                .updated_at
                                .get(..19)
                                .unwrap_or(&session.updated_at)
                                .replace('T', " ");
                            let last = session
                                .prompts
                                .last()
                                .map(|p| {
                                    let preview =
                                        truncate_display(&sanitize_text(p).replace('\n', " "), 56);
                                    format!(" · last: \"{preview}\"")
                                })
                                .unwrap_or_default();
                            msg.push_str(&format!(
                                "\n {marker}{}. {} · {} · {} run(s){}",
                                i + 1,
                                session.session_id,
                                when,
                                session.runs.len(),
                                last
                            ));
                        }
                        self.push_notice(msg, false);
                    }
                }
            }
            "/resume" => {
                if rest.is_empty() {
                    self.push_notice("usage: /resume <number|session-id>", true);
                } else if self.running {
                    self.push_notice(
                        "Cancel the active run before resuming another session.",
                        true,
                    );
                } else {
                    let mut guard = self.agent.lock().await;
                    match guard.resume_session(rest) {
                        Ok(session) => {
                            let model_name = guard.config.model.model.clone();
                            let workspace_display = guard.workspace_display.clone();
                            let snapshot = guard.session_file();
                            drop(guard);
                            self.model_name = model_name;
                            self.workspace_display = workspace_display;
                            self.load_session_history(&snapshot);
                            self.push_notice(
                                format!(
                                    "Resumed session {} ({} run(s)).",
                                    session.short_id(),
                                    session.runs.len()
                                ),
                                false,
                            );
                        }
                        Err(e) => {
                            drop(guard);
                            self.push_notice(format!("resume failed: {e}"), true);
                        }
                    }
                }
            }
            "/model" => {
                if rest.is_empty() {
                    self.push_notice(
                        format!("model: {} @ {}", self.model_name, self.base_url),
                        false,
                    );
                } else if rest.chars().any(|c| c.is_whitespace()) {
                    self.push_notice("usage: /model [model-id]", true);
                } else if self.running {
                    self.push_notice("Cancel the active run before changing the model.", true);
                } else {
                    let mut guard = self.agent.lock().await;
                    guard.config.model.model = rest.to_string();
                    drop(guard);
                    self.model_name = rest.to_string();
                    self.push_notice(format!("model set to {}", self.model_name), false);
                }
            }
            "/tools" => {
                if self.tool_infos.is_empty() {
                    self.push_notice("No tools configured.", false);
                } else {
                    let names: Vec<String> = self
                        .tool_infos
                        .iter()
                        .map(|(name, service, _)| format!("{name} -> {service}"))
                        .collect();
                    self.push_notice(format!("tools: {}", names.join(" | ")), false);
                }
            }
            _ => {
                self.push_notice(
                    format!("Unknown command {cmd}. Type /help for commands."),
                    true,
                );
            }
        }
    }

    async fn handle_submit(&mut self) {
        let text = self.input_text();
        let trimmed = text.trim().to_string();
        if trimmed.is_empty() {
            return;
        }
        if trimmed.starts_with('/') && !trimmed.contains('\n') {
            self.input.clear();
            self.cursor = 0;
            self.history_pos = None;
            self.handle_command(&trimmed).await;
            return;
        }
        if self.running {
            self.push_notice(
                "A run is active. Press Esc to cancel or wait for it to finish.",
                false,
            );
            return;
        }
        self.input.clear();
        self.cursor = 0;
        self.history_pos = None;
        self.draft_before_history.clear();
        self.history.push(trimmed.clone());
        self.items.push(DisplayItem::User {
            text: trimmed.clone(),
        });
        self.running = true;
        self.run_finished_seen = false;
        self.cancel_requested = false;
        self.run_started = Some(Instant::now());
        self.current_turn = 0;
        self.focus_tool = None;
        self.auto_scroll = true;
        self.scroll = usize::MAX;
        let cancel = CancellationToken::new();
        self.cancel_token = Some(cancel.clone());
        let agent = self.agent.clone();
        let ui_tx = self.tx.clone();
        let event_tx = self.tx.clone();
        let sink: EventSink = Arc::new(move |event: AgentEvent| {
            let _ = event_tx.send(UiEvent::Agent(event));
        });
        self.task = Some(tokio::spawn(async move {
            let mut guard = agent.lock().await;
            let result = guard.run_prompt(&trimmed, Some(&sink), cancel).await;
            let err = result.err().map(|e| e.to_string());
            let _ = ui_tx.send(UiEvent::Finished(err));
        }));
    }

    fn cycle_tool(&mut self, forward: bool) {
        let tool_indices: Vec<usize> = self
            .items
            .iter()
            .enumerate()
            .filter_map(|(i, item)| matches!(item, DisplayItem::ToolCall { .. }).then_some(i))
            .collect();
        if tool_indices.is_empty() {
            self.focus_tool = None;
            return;
        }
        let current_pos = self
            .focus_tool
            .and_then(|f| tool_indices.iter().position(|i| *i == f));
        let next_pos = match current_pos {
            Some(pos) if forward => (pos + 1) % tool_indices.len(),
            Some(pos) => (pos + tool_indices.len() - 1) % tool_indices.len(),
            None if forward => 0,
            None => tool_indices.len() - 1,
        };
        self.focus_tool = Some(tool_indices[next_pos]);
    }

    fn history_up(&mut self) {
        if self.history.is_empty() {
            return;
        }
        if self.history_pos.is_none() {
            self.draft_before_history = self.input_text();
            self.history_pos = Some(self.history.len() - 1);
        } else if let Some(pos) = self.history_pos
            && pos > 0
        {
            self.history_pos = Some(pos - 1);
        }
        if let Some(pos) = self.history_pos {
            self.input = self.history[pos].chars().collect();
            self.cursor = self.input.len();
        }
    }

    fn history_down(&mut self) {
        let Some(pos) = self.history_pos else {
            return;
        };
        if pos + 1 < self.history.len() {
            self.history_pos = Some(pos + 1);
            self.input = self.history[pos + 1].chars().collect();
        } else {
            self.history_pos = None;
            self.input = self.draft_before_history.chars().collect();
        }
        self.cursor = self.input.len();
    }

    pub async fn handle_key(&mut self, key: KeyEvent) {
        if key.kind == KeyEventKind::Release {
            return;
        }
        if self.show_help {
            if matches!(
                key.code,
                KeyCode::Esc | KeyCode::Enter | KeyCode::Char('q') | KeyCode::Char('?')
            ) {
                self.show_help = false;
            }
            return;
        }
        let ctrl = key.modifiers.contains(KeyModifiers::CONTROL);
        let alt = key.modifiers.contains(KeyModifiers::ALT);
        let shift = key.modifiers.contains(KeyModifiers::SHIFT);
        if ctrl && matches!(key.code, KeyCode::Char('c') | KeyCode::Char('C')) {
            if self.running {
                self.start_cancel();
            } else {
                self.should_quit = true;
            }
            return;
        }
        match key.code {
            KeyCode::Esc => {
                if self.running {
                    self.start_cancel();
                } else if self.focus_tool.is_some() {
                    self.focus_tool = None;
                }
            }
            KeyCode::Tab => self.cycle_tool(true),
            KeyCode::BackTab => self.cycle_tool(false),
            KeyCode::Char('j') | KeyCode::Char('J') if ctrl => self.insert_newline(),
            KeyCode::Enter if alt || shift => self.insert_newline(),
            KeyCode::Enter => {
                if self.input.is_empty()
                    && !self.running
                    && let Some(idx) = self.focus_tool
                    && matches!(self.items.get(idx), Some(DisplayItem::ToolCall { .. }))
                {
                    self.toggle_expanded(idx);
                } else {
                    self.handle_submit().await;
                }
            }
            KeyCode::Char('u') | KeyCode::Char('U') if ctrl => {
                self.input.clear();
                self.cursor = 0;
            }
            KeyCode::Char('a') if ctrl => {
                self.cursor = self
                    .input
                    .iter()
                    .rposition(|c| *c == '\n')
                    .map(|p| p + 1)
                    .unwrap_or(0);
            }
            KeyCode::Char('e') if ctrl => {
                let end = self
                    .input
                    .iter()
                    .enumerate()
                    .skip(self.cursor)
                    .find(|(_, c)| **c == '\n')
                    .map(|(i, _)| i)
                    .unwrap_or(self.input.len());
                self.cursor = end;
            }
            KeyCode::Char(c) if !ctrl && !alt => {
                self.input.insert(self.cursor, c);
                self.cursor += 1;
            }
            KeyCode::Backspace => {
                if self.cursor > 0 {
                    self.cursor -= 1;
                    self.input.remove(self.cursor);
                }
            }
            KeyCode::Delete => {
                if self.cursor < self.input.len() {
                    self.input.remove(self.cursor);
                }
            }
            KeyCode::Left => {
                self.cursor = self.cursor.saturating_sub(1);
            }
            KeyCode::Right => {
                if self.cursor < self.input.len() {
                    self.cursor += 1;
                }
            }
            KeyCode::Home => {
                self.scroll = 0;
                self.auto_scroll = false;
            }
            KeyCode::End => {
                self.auto_scroll = true;
                self.scroll = self.max_scroll;
            }
            KeyCode::Up => self.history_up(),
            KeyCode::Down => self.history_down(),
            KeyCode::PageUp => {
                self.auto_scroll = false;
                self.scroll = self.scroll.saturating_sub(10);
            }
            KeyCode::PageDown => {
                let next = self.scroll.saturating_add(10);
                if next >= self.max_scroll {
                    self.auto_scroll = true;
                    self.scroll = self.max_scroll;
                } else {
                    self.scroll = next;
                }
            }
            _ => {}
        }
    }

    pub async fn handle_paste(&mut self, text: &str) {
        if self.show_help {
            return;
        }
        self.insert_text(text);
    }

    fn toggle_expanded(&mut self, idx: usize) {
        if !self.expanded_items.insert(idx) {
            self.expanded_items.remove(&idx);
        }
        // Keep the clicked row anchored instead of jumping to the bottom.
        self.auto_scroll = false;
    }

    pub fn handle_mouse(&mut self, mouse: MouseEvent) {
        if self.show_help {
            if matches!(mouse.kind, MouseEventKind::Down(MouseButton::Left)) {
                self.show_help = false;
            }
            return;
        }
        match mouse.kind {
            MouseEventKind::Down(MouseButton::Left) => {
                let area = self.transcript_area;
                if area.width == 0 || area.height == 0 {
                    return;
                }
                if mouse.column < area.x
                    || mouse.column >= area.x.saturating_add(area.width)
                    || mouse.row < area.y
                    || mouse.row >= area.y.saturating_add(area.height)
                {
                    return;
                }
                let row = (mouse.row - area.y) as usize;
                let line_idx = self.scroll.saturating_add(row);
                let Some(owner) = self.line_owners.get(line_idx).copied().flatten() else {
                    return;
                };
                let is_tool = matches!(self.items.get(owner), Some(DisplayItem::ToolCall { .. }));
                let is_run_end = matches!(self.items.get(owner), Some(DisplayItem::RunEnd { .. }));
                if !is_tool && !is_run_end {
                    return;
                }
                self.toggle_expanded(owner);
                if is_tool && self.expanded_items.contains(&owner) {
                    self.focus_tool = Some(owner);
                } else {
                    self.focus_tool = None;
                }
            }
            MouseEventKind::ScrollUp => {
                self.auto_scroll = false;
                self.scroll = self.scroll.saturating_sub(3);
            }
            MouseEventKind::ScrollDown => {
                let next = self.scroll.saturating_add(3);
                if next >= self.max_scroll {
                    self.auto_scroll = true;
                    self.scroll = self.max_scroll;
                } else {
                    self.scroll = next;
                }
            }
            _ => {}
        }
    }

    pub fn draw(&mut self, frame: &mut Frame) {
        let area = frame.area();
        if area.width < 12 || area.height < 7 {
            frame.render_widget(
                Paragraph::new("rodent-agent: terminal too small (need at least 12x7)"),
                area,
            );
            return;
        }
        let composer_inner_width = area.width.saturating_sub(2).max(1) as usize;
        let layout = layout_input(&self.input, self.cursor, composer_inner_width);
        let composer_lines = layout.lines.len().clamp(1, 7);
        let max_composer = (area.height.saturating_sub(6)).max(3);
        let composer_height = (composer_lines as u16 + 2).clamp(3, 9).min(max_composer);
        let chunks = Layout::default()
            .direction(Direction::Vertical)
            .constraints([
                Constraint::Length(1),
                Constraint::Min(3),
                Constraint::Length(1),
                Constraint::Length(composer_height),
                Constraint::Length(1),
            ])
            .split(area);

        self.draw_header(frame, chunks[0]);
        self.draw_main(frame, chunks[1]);
        self.draw_status(frame, chunks[2]);
        let cursor_pos = self.draw_composer(frame, chunks[3]);
        self.draw_hints(frame, chunks[4]);
        if !self.show_help
            && let Some(pos) = cursor_pos
        {
            frame.set_cursor_position(pos);
        }
    }

    fn draw_header(&self, frame: &mut Frame, area: Rect) {
        let status_text = if self.running {
            if self.cancel_requested {
                "stopping"
            } else {
                "running"
            }
        } else {
            "ready"
        };
        let status_style = if self.running {
            self.style(Color::Yellow, true)
        } else {
            self.style(Color::Green, true)
        };
        let line = Line::from(vec![
            Span::styled(" rodent-agent ", self.style(Color::Cyan, true)),
            Span::raw(format!(
                "· {} · {} · rodentd {} · ",
                self.agent_name, self.model_name, self.daemon_label
            )),
            Span::styled(status_text, status_style),
        ]);
        frame.render_widget(Paragraph::new(line), area);
    }

    fn draw_main(&mut self, frame: &mut Frame, area: Rect) {
        if self.show_help {
            self.draw_help(frame, area);
            return;
        }
        let width = area.width.saturating_sub(2).max(1) as usize;
        let height = area.height.max(1) as usize;
        let (lines, owners) = self.build_transcript_lines(width);
        self.max_scroll = lines.len().saturating_sub(height);
        if self.auto_scroll {
            self.scroll = self.max_scroll;
        } else {
            self.scroll = self.scroll.min(self.max_scroll);
        }
        let inner = Rect {
            x: area.x + u16::from(area.width > 2),
            y: area.y,
            width: area.width.saturating_sub(2),
            height: area.height,
        };
        self.line_owners = owners;
        self.transcript_area = inner;
        if inner.width == 0 || inner.height == 0 {
            return;
        }
        let paragraph =
            Paragraph::new(lines).scroll((self.scroll.min(u16::MAX as usize) as u16, 0));
        frame.render_widget(paragraph, inner);
    }

    fn draw_help(&self, frame: &mut Frame, area: Rect) {
        let width = area.width.saturating_sub(4).max(1) as usize;
        let mut lines: Vec<Line<'static>> = Vec::new();
        lines.push(Line::from(Span::styled(
            "rodent-agent keyboard & commands",
            self.style(Color::Cyan, true),
        )));
        lines.push(Line::from(""));
        for (key, desc) in [
            (
                "Enter",
                "send prompt (or expand selected tool when prompt is empty)",
            ),
            ("Alt+Enter / Shift+Enter / Ctrl+J", "insert newline"),
            ("Click", "expand/collapse a tool call or run summary"),
            ("Esc", "cancel active run / clear tool selection"),
            ("Tab / Shift+Tab", "select a tool call"),
            ("PgUp / PgDn / Home / End", "scroll transcript"),
            ("Up / Down", "prompt history"),
            ("Ctrl+U", "clear prompt"),
            ("Ctrl+C", "cancel active run, or quit when idle"),
        ] {
            lines.extend(wrap_styled(
                &format!("  {key:<34} {desc}"),
                width,
                Style::default(),
            ));
        }
        lines.push(Line::from(""));
        lines.push(Line::from(Span::styled(
            "Slash commands",
            self.style(Color::Cyan, true),
        )));
        for (cmd, desc) in [
            ("/help", "show this help"),
            ("/new", "start a fresh conversation/session"),
            ("/sessions", "list saved session history"),
            ("/resume <n|id>", "resume a saved session by number or id"),
            ("/model [id]", "show or change the model for this session"),
            ("/tools", "list configured tools and mapped services"),
            ("/status", "show session, socket, daemon, and key source"),
            ("/transcript", "show current transcript path"),
            ("/quit", "leave the terminal client when idle"),
        ] {
            lines.extend(wrap_styled(
                &format!("  {cmd:<34} {desc}"),
                width,
                Style::default(),
            ));
        }
        lines.push(Line::from(""));
        lines.push(Line::from(Span::styled(
            "Live model runs only: there is no demo mode, scenario gallery, or browser dashboard. Every tool call is authorized by rodentd before an adapter can run; fs.* and cmd.run execute as your OS user (cmd.run is not a kernel sandbox).",
            self.dim_style(),
        )));
        let block = Block::default()
            .borders(Borders::ALL)
            .border_style(self.dim_style())
            .title(" Help ");
        let paragraph = Paragraph::new(
            lines
                .into_iter()
                .flat_map(|l| {
                    let text: String = l.spans.iter().map(|s| s.content.as_ref()).collect();
                    let style = l.spans.first().map(|s| s.style).unwrap_or_default();
                    wrap_styled(&text, width, style)
                })
                .collect::<Vec<_>>(),
        )
        .block(block);
        frame.render_widget(Clear, area);
        frame.render_widget(paragraph, area);
    }

    fn draw_status(&self, frame: &mut Frame, area: Rect) {
        let line = if self.running {
            let elapsed = self.run_started.map(|t| t.elapsed().as_secs()).unwrap_or(0);
            if self.cancel_requested {
                Line::from(Span::styled(
                    format!(" stopping · waiting for harness · {elapsed}s"),
                    self.style(Color::Yellow, true),
                ))
            } else {
                Line::from(Span::styled(
                    format!(
                        " running · turn {} · {elapsed}s · Esc cancels",
                        self.current_turn.max(1)
                    ),
                    self.style(Color::Yellow, true),
                ))
            }
        } else if let Some(summary) = &self.last_summary {
            if summary.status == "completed" {
                Line::from(Span::styled(
                    format!(
                        " completed · {} turns · {} tok · {}",
                        summary.turns,
                        summary.total_tokens,
                        format_duration(summary.duration_ms)
                    ),
                    self.style(Color::Green, false),
                ))
            } else {
                Line::from(Span::styled(
                    format!(
                        " {} · {}",
                        summary.status,
                        truncate_chars(
                            &sanitize_text(&summary.error),
                            area.width.saturating_sub(24) as usize
                        )
                    ),
                    self.style(Color::Red, true),
                ))
            }
        } else {
            Line::from(Span::styled(
                " ready · /help for commands",
                self.dim_style(),
            ))
        };
        frame.render_widget(Paragraph::new(line), area);
    }

    fn draw_composer(&self, frame: &mut Frame, area: Rect) -> Option<(u16, u16)> {
        let block = Block::default()
            .borders(Borders::ALL)
            .border_style(self.dim_style())
            .title(" Prompt ");
        let inner = block.inner(area);
        let width = inner.width.max(1) as usize;
        let layout = layout_input(&self.input, self.cursor, width);
        let inner_height = inner.height as usize;
        let start = if inner_height == 0 {
            0
        } else if layout.cursor_row >= inner_height {
            layout.cursor_row + 1 - inner_height
        } else {
            0
        };
        let lines: Vec<Line<'static>> = if self.input.is_empty() {
            let placeholder = if self.running {
                "Draft next prompt... (Esc cancels)"
            } else {
                "Type a prompt... (Enter sends, Alt+Enter newline)"
            };
            vec![Line::from(Span::styled(placeholder, self.dim_style()))]
        } else {
            layout
                .lines
                .iter()
                .skip(start)
                .take(inner_height.max(1))
                .map(|line| Line::from(Span::styled(sanitize_text(line), Style::default())))
                .collect()
        };
        frame.render_widget(Paragraph::new(lines).block(block), area);
        if inner.width == 0 || inner.height == 0 {
            return None;
        }
        let row = layout
            .cursor_row
            .saturating_sub(start)
            .min(inner_height - 1);
        let col = layout
            .cursor_col
            .min(inner.width.saturating_sub(1) as usize);
        Some((inner.x + col as u16, inner.y + row as u16))
    }

    fn draw_hints(&self, frame: &mut Frame, area: Rect) {
        let hints = " Enter send · Alt+Enter newline · click expand · PgUp/PgDn scroll · Esc cancel · /help";
        frame.render_widget(
            Paragraph::new(Line::from(Span::styled(hints, self.dim_style()))),
            area,
        );
    }

    fn push_tool_detail_lines(&self, idx: usize, width: usize, lines: &mut Vec<Line<'static>>) {
        let Some(DisplayItem::ToolCall {
            args,
            decision,
            complete,
            result,
            input_error,
            ..
        }) = self.items.get(idx)
        else {
            return;
        };
        let dim = self.dim_style();
        if !args.trim().is_empty() {
            let pretty = serde_json::from_str::<serde_json::Value>(args)
                .ok()
                .and_then(|v| serde_json::to_string_pretty(&v).ok())
                .unwrap_or_else(|| args.clone());
            lines.push(Line::from(Span::styled("    args", dim)));
            let clipped = clip_text(&sanitize_text(&pretty), 4096);
            lines.extend(prefix_wrap(
                "      ",
                &clipped,
                width,
                Style::default(),
                Style::default(),
            ));
        }
        if let Some(err) = input_error {
            lines.extend(prefix_wrap(
                "    ",
                &format!("input rejected · {} · no network request", err.error),
                width,
                Style::default(),
                self.style(Color::Red, true),
            ));
            lines.extend(prefix_wrap(
                "      ",
                &clip_text(&sanitize_text(&err.message), 2048),
                width,
                Style::default(),
                self.style(Color::Red, false),
            ));
            return;
        }
        if let Some(d) = decision {
            let (label, color) = if d.allowed {
                ("ALLOW", Color::Green)
            } else {
                ("DENY", Color::Red)
            };
            let mut meta = format!("policy {label} · {} · {}", d.verdict, d.code);
            let rules = trace_rule_strings(d.trace.as_ref());
            if !rules.is_empty() {
                meta.push_str(&format!(" · rule {}", rules.join(" / ")));
            }
            meta.push_str(&format!(" · flow {} · {} ms", d.flow_id, d.latency_ms));
            lines.extend(prefix_wrap(
                "    ",
                &meta,
                width,
                Style::default(),
                self.style(color, false),
            ));
            if let Some(trace_line) = trace_layers_line(d.trace.as_ref(), width.saturating_sub(14))
            {
                lines.extend(prefix_wrap(
                    "      ",
                    &format!("trace {trace_line}"),
                    width,
                    Style::default(),
                    dim,
                ));
            }
            if !d.allowed {
                lines.extend(prefix_wrap(
                    "      ",
                    "blocked before adapter · not executed",
                    width,
                    Style::default(),
                    self.style(Color::Red, false),
                ));
            }
            self.push_trace_details(lines, d.trace.as_ref(), width);
            if let Some(c) = complete {
                let (text, ccolor) = if c.ok {
                    (
                        format!(
                            "complete ok · {} · {} · {} ms",
                            c.verdict, c.code, c.latency_ms
                        ),
                        Color::Green,
                    )
                } else {
                    (
                        format!(
                            "complete failed · {}",
                            c.error.as_deref().unwrap_or("unknown error")
                        ),
                        Color::Red,
                    )
                };
                lines.extend(prefix_wrap(
                    "      ",
                    &sanitize_text(&text),
                    width,
                    Style::default(),
                    self.style(ccolor, false),
                ));
            }
        } else {
            lines.extend(prefix_wrap(
                "    ",
                "waiting for policy decision...",
                width,
                Style::default(),
                dim,
            ));
        }
        if let Some(r) = result {
            if !r.allowed {
                let out = clip_text(&sanitize_text(&r.output), 2048);
                if !out.is_empty() {
                    lines.extend(prefix_wrap(
                        "      ",
                        &format!("model received {out}"),
                        width,
                        Style::default(),
                        dim,
                    ));
                }
            } else if r.tool_ok == Some(false) {
                lines.extend(prefix_wrap(
                    "    ",
                    &format!("adapter error · {}", sanitize_text(&r.error)),
                    width,
                    Style::default(),
                    self.style(Color::Red, false),
                ));
                let out = clip_text(&sanitize_text(&r.output), 4096);
                if !out.is_empty() {
                    lines.extend(prefix_wrap(
                        "      ",
                        &out,
                        width,
                        Style::default(),
                        Style::default(),
                    ));
                }
            } else {
                let mut meta = format!(
                    "executed ok · {} B · {} ms",
                    r.output_bytes,
                    r.exec_ms.unwrap_or(0)
                );
                if let Some(ce) = &r.completion_error {
                    meta.push_str(&format!(" · completion error: {}", sanitize_text(ce)));
                }
                lines.extend(prefix_wrap(
                    "    ",
                    &meta,
                    width,
                    Style::default(),
                    self.style(Color::Green, false),
                ));
                if !r.summary.is_empty() {
                    lines.extend(prefix_wrap(
                        "      ",
                        &format!("summary: {}", sanitize_text(&r.summary)),
                        width,
                        Style::default(),
                        dim,
                    ));
                }
                let clipped = clip_text(&sanitize_text(&r.output), 8192);
                if !clipped.is_empty() {
                    lines.push(Line::from(Span::styled("      output", dim)));
                    lines.extend(prefix_wrap(
                        "        ",
                        &clipped,
                        width,
                        Style::default(),
                        Style::default(),
                    ));
                    if r.output.chars().count() > 8192 {
                        lines.extend(prefix_wrap(
                            "        ",
                            "... truncated for display",
                            width,
                            Style::default(),
                            dim,
                        ));
                    }
                }
            }
        } else if decision.as_ref().is_some_and(|d| d.allowed) {
            lines.extend(prefix_wrap(
                "    ",
                "adapter running...",
                width,
                Style::default(),
                self.style(Color::Yellow, false),
            ));
        }
    }

    fn push_trace_details(
        &self,
        lines: &mut Vec<Line<'static>>,
        trace: Option<&serde_json::Value>,
        width: usize,
    ) {
        let Some(trace) = trace else {
            return;
        };
        if trace.is_null() {
            return;
        }
        let dim = self.dim_style();
        let rules = trace_rule_strings(Some(trace));
        if !rules.is_empty() {
            lines.extend(prefix_wrap(
                "      ",
                &format!("matched rules: {}", rules.join(" · ")),
                width,
                Style::default(),
                self.style(Color::Green, false),
            ));
        }
        let summary = trace.get("summary").and_then(|v| v.as_str()).unwrap_or("");
        if !summary.is_empty() {
            lines.extend(prefix_wrap(
                "      ",
                &format!("summary: {}", sanitize_text(summary)),
                width,
                Style::default(),
                dim,
            ));
        }
        let Some(steps) = trace.get("steps").and_then(|v| v.as_array()) else {
            return;
        };
        if steps.is_empty() {
            return;
        }
        lines.extend(prefix_wrap(
            "      ",
            &format!("steps · {}", steps.len()),
            width,
            Style::default(),
            dim,
        ));
        for step in steps.iter().take(40) {
            let layer = step.get("layer").and_then(|v| v.as_str()).unwrap_or("?");
            let status = step.get("status").and_then(|v| v.as_str()).unwrap_or("?");
            let title = step.get("title").and_then(|v| v.as_str()).unwrap_or("");
            let color = match status {
                "ok" => Color::Green,
                "deny" => Color::Red,
                _ => Color::Cyan,
            };
            lines.push(Line::from(vec![
                Span::styled(
                    format!("        {layer} {status} "),
                    self.style(color, true),
                ),
                Span::raw(truncate_display(
                    &sanitize_text(title),
                    width.saturating_sub(18).max(8),
                )),
            ]));
            if let Some(detail) = step.get("detail").and_then(|v| v.as_str())
                && !detail.is_empty()
            {
                lines.extend(prefix_wrap(
                    "          ",
                    &sanitize_text(detail),
                    width,
                    Style::default(),
                    dim,
                ));
            }
            if let Some(evals) = step.get("eval").and_then(|v| v.as_array()) {
                for e in evals {
                    let rid = e.get("rule_id").and_then(|v| v.as_str()).unwrap_or("?");
                    let action = e.get("action").and_then(|v| v.as_str()).unwrap_or("?");
                    let result = e.get("result").and_then(|v| v.as_str()).unwrap_or("");
                    let reason = e.get("reason").and_then(|v| v.as_str()).unwrap_or("");
                    let text = if reason.is_empty() {
                        format!("eval {rid} {action} -> {result}")
                    } else {
                        format!("eval {rid} {action} -> {result}: {reason}")
                    };
                    lines.extend(prefix_wrap(
                        "          ",
                        &sanitize_text(&text),
                        width,
                        Style::default(),
                        dim,
                    ));
                }
            }
        }
        if steps.len() > 40 {
            lines.extend(prefix_wrap(
                "      ",
                &format!("... {} more steps", steps.len() - 40),
                width,
                Style::default(),
                dim,
            ));
        }
    }

    fn build_transcript_lines(&self, width: usize) -> (Vec<Line<'static>>, Vec<Option<usize>>) {
        let mut lines: Vec<Line<'static>> = Vec::new();
        let mut owners: Vec<Option<usize>> = Vec::new();
        if self.items.is_empty() {
            lines.push(Line::from(Span::styled(
                "rodent-agent",
                self.style(Color::Cyan, true),
            )));
            if !self.workspace_display.is_empty() {
                lines.push(Line::from(Span::styled(
                    format!(
                        "session {} · workspace {}",
                        short_session_id(&self.session_id),
                        self.workspace_display
                    ),
                    self.dim_style(),
                )));
            }
            lines.push(Line::from(""));
            lines.push(Line::from(Span::styled(
                "Type a prompt below. /help for keys and commands.",
                self.dim_style(),
            )));
            return (lines, owners);
        }
        for (idx, item) in self.items.iter().enumerate() {
            let start = lines.len();
            match item {
                DisplayItem::User { text } => {
                    ensure_blank(&mut lines);
                    lines.extend(prefix_wrap(
                        "› ",
                        &sanitize_text(text),
                        width,
                        self.style(Color::Cyan, true),
                        Style::default().add_modifier(Modifier::BOLD),
                    ));
                    lines.push(Line::from(""));
                }
                DisplayItem::Assistant {
                    text, streaming, ..
                } => {
                    if !text.is_empty() {
                        ensure_blank(&mut lines);
                        lines.extend(wrap_styled(&sanitize_text(text), width, Style::default()));
                        lines.push(Line::from(""));
                    } else if *streaming {
                        ensure_blank(&mut lines);
                        lines.push(Line::from(Span::styled("…", self.dim_style())));
                    }
                }
                DisplayItem::ToolCall {
                    tool,
                    args,
                    decision,
                    result,
                    input_error,
                    ..
                } => {
                    let focused = self.focus_tool == Some(idx);
                    let expanded = self.expanded_items.contains(&idx);
                    let arrow = if expanded {
                        "▾ "
                    } else if focused {
                        "› "
                    } else {
                        "▸ "
                    };
                    let arrow_style = if focused {
                        self.style(Color::Cyan, true)
                    } else {
                        self.dim_style()
                    };
                    let (icon, icon_color, suffix) =
                        tool_call_status(input_error.as_ref(), decision.as_ref(), result.as_ref());
                    let summary = summarize_tool_call(args);
                    let suffix = if suffix.is_empty() {
                        String::new()
                    } else {
                        format!(" · {suffix}")
                    };
                    let fixed = 4usize + display_width(tool) + display_width(&suffix);
                    let summary_budget = width
                        .saturating_sub(fixed + usize::from(!summary.is_empty()))
                        .max(4);
                    let summary = if summary.is_empty() {
                        String::new()
                    } else {
                        truncate_display(&summary, summary_budget)
                    };
                    let mut spans = vec![
                        Span::styled(arrow, arrow_style),
                        Span::styled(format!("{icon} "), self.style(icon_color, true)),
                        Span::styled(tool.clone(), self.style(Color::White, true)),
                    ];
                    if !summary.is_empty() {
                        spans.push(Span::raw(format!(" {summary}")));
                    }
                    if !suffix.is_empty() {
                        spans.push(Span::styled(suffix, self.style(icon_color, false)));
                    }
                    lines.push(Line::from(spans));
                    if expanded {
                        self.push_tool_detail_lines(idx, width, &mut lines);
                        lines.push(Line::from(""));
                    }
                }
                DisplayItem::RunEnd { summary, error } => {
                    ensure_blank(&mut lines);
                    let expanded = self.expanded_items.contains(&idx);
                    let marker = if expanded { "▾ " } else { "▸ " };
                    let ok = summary.status == "completed";
                    let (icon, color) = if ok {
                        ("✓", Color::Green)
                    } else {
                        ("✗", Color::Red)
                    };
                    let label_line = if ok {
                        let mut parts = vec![
                            format!(
                                "{} turn{}",
                                summary.turns,
                                if summary.turns == 1 { "" } else { "s" }
                            ),
                            format!(
                                "{} tool{}",
                                summary.tool_calls,
                                if summary.tool_calls == 1 { "" } else { "s" }
                            ),
                            format!("{} tok", summary.total_tokens),
                            format_duration(summary.duration_ms),
                        ];
                        if summary.denied_calls > 0 {
                            parts.push(format!("{} denied", summary.denied_calls));
                        }
                        if summary.tool_errors > 0 {
                            parts.push(format!(
                                "{} error{}",
                                summary.tool_errors,
                                if summary.tool_errors == 1 { "" } else { "s" }
                            ));
                        }
                        format!("run completed · {}", parts.join(" · "))
                    } else {
                        let label = if error.as_deref().is_some_and(|e| e.contains("canceled")) {
                            "run stopped"
                        } else if summary.status == "limit_exceeded" {
                            "run limit exceeded"
                        } else {
                            "run error"
                        };
                        let err_text = if summary.error.is_empty() {
                            error.as_deref().unwrap_or("")
                        } else {
                            summary.error.as_str()
                        };
                        format!("{label} · {}", sanitize_text(err_text))
                    };
                    let budget = width.saturating_sub(4).max(8);
                    lines.push(Line::from(vec![
                        Span::styled(marker, self.dim_style()),
                        Span::styled(format!("{icon} "), self.style(color, true)),
                        Span::styled(
                            truncate_display(&label_line, budget),
                            if ok {
                                self.style(Color::Green, false)
                            } else {
                                self.style(Color::Red, true)
                            },
                        ),
                    ]));
                    if expanded {
                        if !summary.error.is_empty() {
                            lines.extend(prefix_wrap(
                                "    ",
                                &format!("error: {}", sanitize_text(&summary.error)),
                                width,
                                Style::default(),
                                self.style(Color::Red, false),
                            ));
                        }
                        let dim = self.dim_style();
                        let details = format!(
                            "tokens: prompt {} + completion {} = {} · allowance ${:.4}",
                            summary.prompt_tokens,
                            summary.completion_tokens,
                            summary.total_tokens,
                            summary.allowance_usd
                        );
                        lines.extend(prefix_wrap("    ", &details, width, Style::default(), dim));
                        let calls = format!(
                            "calls: {} total · {} allowed · {} denied · {} tool errors",
                            summary.tool_calls,
                            summary.allowed_calls,
                            summary.denied_calls,
                            summary.tool_errors
                        );
                        lines.extend(prefix_wrap("    ", &calls, width, Style::default(), dim));
                        let meta = format!(
                            "run {} · {} · workspace {}",
                            summary.run_id,
                            format_duration(summary.duration_ms),
                            if summary.workspace.is_empty() {
                                "(none)"
                            } else {
                                &summary.workspace
                            }
                        );
                        lines.extend(prefix_wrap("    ", &meta, width, Style::default(), dim));
                        lines.extend(prefix_wrap(
                            "    ",
                            &format!("transcript {}", summary.transcript_path),
                            width,
                            Style::default(),
                            dim,
                        ));
                    }
                    lines.push(Line::from(""));
                }
                DisplayItem::Notice { text, is_error } => {
                    let style = if *is_error {
                        self.style(Color::Red, true)
                    } else {
                        self.dim_style()
                    };
                    lines.extend(prefix_wrap(
                        "  · ",
                        &sanitize_text(text),
                        width,
                        Style::default(),
                        style,
                    ));
                    lines.push(Line::from(""));
                }
            }
            let owner = match item {
                DisplayItem::ToolCall { .. } | DisplayItem::RunEnd { .. } => Some(idx),
                _ => None,
            };
            owners.extend((0..lines.len().saturating_sub(start)).map(|_| owner));
        }
        (lines, owners)
    }
}

fn line_is_blank(line: &Line<'_>) -> bool {
    line.spans.iter().all(|span| span.content.trim().is_empty())
}

fn ensure_blank(lines: &mut Vec<Line<'static>>) {
    if !lines.is_empty() && !lines.last().is_some_and(line_is_blank) {
        lines.push(Line::from(""));
    }
}

fn format_duration(ms: i64) -> String {
    if ms < 1000 {
        format!("{ms} ms")
    } else {
        format!("{:.1}s", ms as f64 / 1000.0)
    }
}

fn short_session_id(id: &str) -> String {
    if id.chars().count() > 16 {
        format!("{}…", id.chars().take(16).collect::<String>())
    } else {
        id.to_string()
    }
}

fn tool_call_status(
    input_error: Option<&ToolErrorEvent>,
    decision: Option<&PolicyDecisionEvent>,
    result: Option<&ToolResultEvent>,
) -> (char, Color, String) {
    if let Some(err) = input_error {
        return ('!', Color::Red, err.error.clone());
    }
    if let Some(d) = decision {
        if !d.allowed {
            return ('✗', Color::Red, d.code.clone());
        }
        return match result {
            None => ('●', Color::Yellow, String::new()),
            Some(r) if !r.allowed => ('✗', Color::Red, r.code.clone()),
            Some(r) if r.tool_ok == Some(false) => {
                let detail = if r.error.is_empty() {
                    "error".to_string()
                } else {
                    truncate_display(&sanitize_text(&r.error).replace('\n', " "), 32)
                };
                ('✗', Color::Red, detail)
            }
            Some(r) if r.completion_error.is_some() => ('✗', Color::Red, "completion error".into()),
            Some(_) => ('✓', Color::Green, String::new()),
        };
    }
    if let Some(r) = result {
        if !r.allowed {
            return ('✗', Color::Red, r.code.clone());
        }
        return if r.tool_ok == Some(false) {
            ('✗', Color::Red, "error".into())
        } else {
            ('✓', Color::Green, String::new())
        };
    }
    ('●', Color::Yellow, String::new())
}

fn summarize_tool_call(args: &str) -> String {
    if args.trim().is_empty() {
        return String::new();
    }
    let Ok(serde_json::Value::Object(obj)) = serde_json::from_str::<serde_json::Value>(args) else {
        let raw = sanitize_text(args).replace('\n', " ");
        return truncate_display(raw.trim(), 80);
    };
    if obj.is_empty() {
        return String::new();
    }
    let pick = |key: &str| {
        obj.get(key)
            .and_then(|value| value.as_str())
            .map(|value| sanitize_text(value).replace('\n', " ").trim().to_string())
    };
    if let Some(program) = pick("program") {
        let mut parts = vec![program];
        if let Some(serde_json::Value::Array(items)) = obj.get("args") {
            for item in items {
                if let Some(arg) = item.as_str() {
                    parts.push(sanitize_text(arg).replace('\n', " "));
                }
            }
        }
        return truncate_display(&parts.join(" "), 80);
    }
    if let Some(path) = pick("path") {
        if let Some(content) = obj.get("content").and_then(|value| value.as_str()) {
            return format!("{} ({} B)", truncate_display(&path, 60), content.len());
        }
        return truncate_display(&path, 80);
    }
    if let Some(url) = pick("url") {
        let method = pick("method").unwrap_or_else(|| "GET".to_string());
        return truncate_display(&format!("{method} {url}"), 80);
    }
    if let Some(input) = pick("input") {
        return truncate_display(&input, 80);
    }
    let compact = serde_json::to_string(&obj).unwrap_or_else(|_| args.to_string());
    truncate_display(&sanitize_text(&compact).replace('\n', " "), 80)
}

struct InputLayout {
    lines: Vec<String>,
    cursor_row: usize,
    cursor_col: usize,
}

fn layout_input(chars: &[char], cursor: usize, width: usize) -> InputLayout {
    let lines = layout_chars(chars, width);
    let prefix = &chars[..cursor.min(chars.len())];
    let prefix_lines = layout_chars(prefix, width);
    let cursor_row = prefix_lines.len().saturating_sub(1);
    let cursor_col = display_width(prefix_lines.last().map(String::as_str).unwrap_or(""));
    InputLayout {
        lines,
        cursor_row,
        cursor_col,
    }
}

fn layout_chars(chars: &[char], width: usize) -> Vec<String> {
    let width = width.max(1);
    let mut lines = vec![String::new()];
    let mut col = 0usize;
    for &ch in chars {
        if ch == '\n' {
            lines.push(String::new());
            col = 0;
            continue;
        }
        let w = ch.width().unwrap_or(0);
        if col > 0 && col + w > width {
            lines.push(String::new());
            col = 0;
        }
        if let Some(last) = lines.last_mut() {
            last.push(ch);
        }
        col += w;
    }
    lines
}

pub fn sanitize_text(raw: &str) -> String {
    let mut out = String::with_capacity(raw.len());
    let mut chars = raw.chars().peekable();
    while let Some(c) = chars.next() {
        match c {
            '\r' => {
                if chars.peek() != Some(&'\n') {
                    out.push('\n');
                }
            }
            '\n' => out.push('\n'),
            '\t' => out.push_str("    "),
            c if (c as u32) < 0x20 || c == '\u{7f}' => {}
            c if ('\u{80}'..='\u{9f}').contains(&c) => {}
            c => out.push(c),
        }
    }
    out
}

pub fn display_width(s: &str) -> usize {
    UnicodeWidthStr::width(s)
}

fn wrap_plain(text: &str, width: usize) -> Vec<String> {
    let width = width.max(1);
    let mut lines = Vec::new();
    for raw_line in text.split('\n') {
        if raw_line.is_empty() {
            lines.push(String::new());
            continue;
        }
        let mut current = String::new();
        let mut current_width = 0usize;
        for ch in raw_line.chars() {
            let w = ch.width().unwrap_or(0);
            if current_width > 0 && current_width + w > width {
                lines.push(std::mem::take(&mut current));
                current_width = 0;
            }
            current.push(ch);
            current_width += w;
        }
        lines.push(current);
    }
    if lines.is_empty() {
        lines.push(String::new());
    }
    lines
}

fn wrap_styled(text: &str, width: usize, style: Style) -> Vec<Line<'static>> {
    let sanitized = sanitize_text(text);
    wrap_plain(&sanitized, width)
        .into_iter()
        .map(|line| Line::from(Span::styled(line, style)))
        .collect()
}

fn prefix_wrap(
    prefix: &str,
    text: &str,
    width: usize,
    prefix_style: Style,
    text_style: Style,
) -> Vec<Line<'static>> {
    let prefix_width = display_width(prefix);
    let available = width.saturating_sub(prefix_width).max(1);
    let sanitized = sanitize_text(text);
    let wrapped = wrap_plain(&sanitized, available);
    let pad = " ".repeat(prefix_width);
    wrapped
        .into_iter()
        .enumerate()
        .map(|(i, line)| {
            let lead = if i == 0 {
                prefix.to_string()
            } else {
                pad.clone()
            };
            Line::from(vec![
                Span::styled(lead, prefix_style),
                Span::styled(line, text_style),
            ])
        })
        .collect()
}

fn truncate_display(s: &str, max_width: usize) -> String {
    if max_width == 0 {
        return String::new();
    }
    if display_width(s) <= max_width {
        return s.to_string();
    }
    if max_width == 1 {
        return "…".to_string();
    }
    let limit = max_width - 1;
    let mut out = String::new();
    let mut used = 0usize;
    for ch in s.chars() {
        let w = ch.width().unwrap_or(0);
        if used + w > limit {
            break;
        }
        out.push(ch);
        used += w;
    }
    out.push('…');
    out
}

fn truncate_chars(s: &str, max: usize) -> String {
    if max == 0 {
        return String::new();
    }
    let mut out: String = s.chars().take(max.saturating_sub(1)).collect();
    if s.chars().count() > max {
        out.push('…');
    }
    out
}

fn clip_text(s: &str, max_chars: usize) -> String {
    let count = s.chars().count();
    if count <= max_chars {
        return s.to_string();
    }
    let mut out: String = s.chars().take(max_chars).collect();
    out.push('…');
    out
}

fn trace_rule_strings(trace: Option<&serde_json::Value>) -> Vec<String> {
    let Some(trace) = trace else {
        return Vec::new();
    };
    if trace.is_null() {
        return Vec::new();
    }
    let mut rules = Vec::new();
    for (key, label) in [("egress_rule_id", "egress"), ("ingress_rule_id", "ingress")] {
        if let Some(v) = trace.get(key).and_then(|v| v.as_str())
            && !v.is_empty()
        {
            rules.push(format!("{label} {v}"));
        }
    }
    if let Some(link) = trace.get("link_id").and_then(|v| v.as_str())
        && !link.is_empty()
    {
        rules.push(format!("link {link}"));
    }
    if rules.is_empty()
        && let Some(steps) = trace.get("steps").and_then(|v| v.as_array())
    {
        for step in steps {
            if step.get("status").and_then(|v| v.as_str()) == Some("deny")
                && let Some(rid) = step.get("rule_id").and_then(|v| v.as_str())
                && !rid.is_empty()
            {
                rules.push(rid.to_string());
            }
        }
    }
    rules
}

fn trace_layers_line(trace: Option<&serde_json::Value>, max_width: usize) -> Option<String> {
    let trace = trace?;
    if trace.is_null() {
        return None;
    }
    let steps = trace.get("steps").and_then(|v| v.as_array())?;
    if steps.is_empty() {
        return None;
    }
    let mut parts = Vec::new();
    for step in steps.iter().take(8) {
        let layer = step.get("layer").and_then(|v| v.as_str()).unwrap_or("?");
        let status = step.get("status").and_then(|v| v.as_str()).unwrap_or("?");
        parts.push(format!("{layer}:{status}"));
    }
    if steps.len() > 8 {
        parts.push(format!("+{}", steps.len() - 8));
    }
    Some(truncate_display(&parts.join(" → "), max_width.max(8)))
}

fn restore_terminal(terminal: &mut Terminal<CrosstermBackend<Stdout>>) {
    let _ = disable_raw_mode();
    let _ = terminal.show_cursor();
    let _ = execute!(
        terminal.backend_mut(),
        DisableBracketedPaste,
        DisableMouseCapture,
        LeaveAlternateScreen,
        cursor::Show
    );
}

struct RawGuard;

impl Drop for RawGuard {
    fn drop(&mut self) {
        let _ = disable_raw_mode();
        let mut out = io::stdout();
        let _ = execute!(
            out,
            DisableBracketedPaste,
            DisableMouseCapture,
            LeaveAlternateScreen,
            cursor::Show
        );
    }
}

pub async fn run_tui(mut app: App) -> Result<(), AgentError> {
    let Some(mut rx) = app.take_receiver() else {
        return Err(AgentError::Internal(
            "UI event receiver already taken".into(),
        ));
    };
    enable_raw_mode().map_err(|e| AgentError::Internal(format!("enable raw mode: {e}")))?;
    let _guard = RawGuard;
    let mut stdout = io::stdout();
    execute!(
        stdout,
        EnterAlternateScreen,
        EnableBracketedPaste,
        EnableMouseCapture
    )
    .map_err(|e| AgentError::Internal(format!("enter alternate screen: {e}")))?;
    let backend = CrosstermBackend::new(stdout);
    let mut terminal = Terminal::new(backend)
        .map_err(|e| AgentError::Internal(format!("create terminal: {e}")))?;
    terminal
        .clear()
        .map_err(|e| AgentError::Internal(format!("clear terminal: {e}")))?;

    let mut events = EventStream::new();
    let mut tick = tokio::time::interval(Duration::from_millis(200));
    tick.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Skip);

    let result: Result<(), AgentError> = async {
        loop {
            terminal
                .draw(|frame| app.draw(frame))
                .map_err(|e| AgentError::Internal(format!("draw terminal: {e}")))?;
            if app.should_quit() {
                break Ok(());
            }
            tokio::select! {
                biased;
                ev = rx.recv() => {
                    if let Some(ev) = ev {
                        app.on_ui_event(ev);
                    }
                }
                maybe_event = events.next() => {
                    match maybe_event {
                        Some(Ok(Event::Key(key))) => app.handle_key(key).await,
                        Some(Ok(Event::Paste(text))) => app.handle_paste(&text).await,
                        Some(Ok(Event::Mouse(mouse))) => app.handle_mouse(mouse),
                        Some(Ok(Event::Resize(_, _))) => {}
                        Some(Ok(_)) => {}
                        Some(Err(_)) | None => {
                            break Err(AgentError::Internal("terminal event stream closed".into()));
                        }
                    }
                }
                _ = tick.tick() => {}
            }
        }
    }
    .await;

    if let Some(task) = &app.task {
        task.abort();
    }
    if let Some(token) = &app.cancel_token {
        token.cancel();
    }
    restore_terminal(&mut terminal);
    result
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::path::Path;
    use std::sync::Mutex as StdMutex;

    use async_trait::async_trait;
    use ratatui::Terminal;
    use ratatui::backend::TestBackend;

    use crate::config::Config;
    use crate::provider::{
        ChatRequest, ChatResponse, DeltaCallback, Message, Provider, StreamDelta,
    };

    struct DummyProvider;

    #[async_trait]
    impl Provider for DummyProvider {
        async fn chat(
            &self,
            _req: ChatRequest,
            _on_delta: Option<DeltaCallback>,
        ) -> Result<ChatResponse, AgentError> {
            Err(AgentError::provider("dummy provider"))
        }
    }

    struct OneShotProvider {
        response: StdMutex<Option<ChatResponse>>,
    }

    #[async_trait]
    impl Provider for OneShotProvider {
        async fn chat(
            &self,
            _req: ChatRequest,
            on_delta: Option<DeltaCallback>,
        ) -> Result<ChatResponse, AgentError> {
            let resp = self
                .response
                .lock()
                .unwrap()
                .take()
                .expect("response already consumed");
            if let Some(cb) = on_delta {
                let text = resp.message.content.clone();
                for piece in text.split_inclusive(' ') {
                    cb(StreamDelta::Content(piece.to_string()));
                }
            }
            Ok(resp)
        }
    }

    fn make_config(dir: &Path, tools: Vec<serde_json::Value>) -> Config {
        let value = serde_json::json!({
            "agent": "scout",
            "model": {
                "provider": "openai",
                "base_url": "http://127.0.0.1:1/v1",
                "model": "test-model",
                "api_key_env": "TEST_KEY",
                "max_tokens": 100,
                "timeout_seconds": 5,
                "max_retries": 0
            },
            "policy": {"socket": dir.join("rodentd.sock").to_string_lossy(), "max_payload_bytes": 4096},
            "system_prompt": "test prompt",
            "tools": tools,
            "limits": {"max_turns": 4, "max_tool_calls": 4, "max_total_tokens": 0, "max_allowance_usd": 0.0, "max_wall_seconds": 30},
            "transcript_dir": dir.join("runs").to_string_lossy(),
            "denial_detail": "trace"
        });
        Config::parse(value.to_string().as_bytes(), "test.json").unwrap()
    }

    fn make_app(
        initial: &str,
        dir: &Path,
        provider: Arc<dyn Provider>,
        tools: Vec<serde_json::Value>,
    ) -> App {
        let config = make_config(dir, tools);
        let agent = Agent::new(config, provider).unwrap();
        App::new(
            agent,
            UiOptions {
                key_source: "env TEST_KEY".into(),
                daemon_label: "ok test-version".into(),
                color: false,
                initial_input: initial.into(),
            },
        )
    }

    fn render(app: &mut App, width: u16, height: u16) -> String {
        let backend = TestBackend::new(width, height);
        let mut terminal = Terminal::new(backend).unwrap();
        terminal.draw(|frame| app.draw(frame)).unwrap();
        let buffer = terminal.backend().buffer();
        let mut out = String::new();
        for y in 0..height {
            let mut line = String::new();
            for x in 0..width {
                line.push_str(buffer[(x, y)].symbol());
            }
            out.push_str(line.trim_end());
            out.push('\n');
        }
        out
    }

    fn click_owner(app: &mut App, owner: usize) {
        let area = app.transcript_area;
        let scroll = app.scroll;
        let mut target = None;
        for row in 0..area.height {
            let line_idx = scroll + row as usize;
            if app.line_owners.get(line_idx).copied().flatten() == Some(owner) {
                target = Some((area.x + 1, area.y + row));
                break;
            }
        }
        let (column, row) = target.expect("clickable owner is not visible");
        app.handle_mouse(MouseEvent {
            kind: MouseEventKind::Down(MouseButton::Left),
            column,
            row,
            modifiers: KeyModifiers::NONE,
        });
    }

    fn synthetic_tool() -> serde_json::Value {
        serde_json::json!({
            "name": "web_search",
            "service": "web.search.atlas.rodent",
            "adapter": "synthetic",
            "description": "search"
        })
    }

    fn summary_completed() -> RunSummary {
        RunSummary {
            run_id: "20260101-000000-abc".into(),
            session_id: "ses_test".into(),
            agent: "scout".into(),
            model: "test-model".into(),
            base_url: "http://127.0.0.1:1/v1".into(),
            status: "completed".into(),
            final_message: "Final answer".into(),
            error: String::new(),
            turns: 2,
            tool_calls: 1,
            allowed_calls: 1,
            denied_calls: 0,
            tool_errors: 0,
            prompt_tokens: 10,
            completion_tokens: 5,
            total_tokens: 15,
            allowance_usd: 0.0025,
            workspace: String::new(),
            transcript_path: ".rodent/runs/test.jsonl".into(),
            duration_ms: 1234,
        }
    }

    #[test]
    fn renders_empty_state_header_composer_and_small_terminal() {
        let dir = tempfile::tempdir().unwrap();
        let mut app = make_app(
            "",
            dir.path(),
            Arc::new(DummyProvider),
            vec![synthetic_tool()],
        );
        let text = render(&mut app, 100, 30);
        assert!(text.contains("rodent-agent · scout · test-model"), "{text}");
        assert!(text.contains("rodentd ok test-version"), "{text}");
        assert!(text.contains("Type a prompt below"), "{text}");
        assert!(text.contains("Type a prompt..."), "{text}");
        assert!(text.contains("Enter send"), "{text}");
        assert!(!text.contains("agent scout · model"), "{text}");

        let narrow = render(&mut app, 40, 12);
        assert!(narrow.contains("rodent-agent"), "{narrow}");

        let tiny = render(&mut app, 40, 5);
        assert!(tiny.contains("terminal too small"), "{tiny}");
    }

    #[tokio::test]
    async fn edits_prompt_and_handles_history_and_slash_commands() {
        let dir = tempfile::tempdir().unwrap();
        let mut app = make_app(
            "ab",
            dir.path(),
            Arc::new(DummyProvider),
            vec![synthetic_tool()],
        );
        assert_eq!(app.input_text(), "ab");
        app.handle_key(KeyEvent::new(KeyCode::Backspace, KeyModifiers::NONE))
            .await;
        assert_eq!(app.input_text(), "a");
        app.handle_key(KeyEvent::new(KeyCode::Char('c'), KeyModifiers::NONE))
            .await;
        assert_eq!(app.input_text(), "ac");
        app.handle_key(KeyEvent::new(KeyCode::Left, KeyModifiers::NONE))
            .await;
        app.handle_key(KeyEvent::new(KeyCode::Char('b'), KeyModifiers::NONE))
            .await;
        assert_eq!(app.input_text(), "abc");
        app.handle_key(KeyEvent::new(KeyCode::Delete, KeyModifiers::NONE))
            .await;
        assert_eq!(app.input_text(), "ab");
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::ALT))
            .await;
        assert_eq!(app.input_text(), "ab\n");
        app.handle_key(KeyEvent::new(KeyCode::Char('u'), KeyModifiers::CONTROL))
            .await;
        assert_eq!(app.input_text(), "");

        app.handle_paste("/help").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert!(app.show_help);
        let text = render(&mut app, 100, 45);
        assert!(text.contains("keyboard & commands"), "{text}");
        assert!(text.contains("/sessions"), "{text}");
        assert!(text.contains("Live model runs only"), "{text}");
        app.handle_key(KeyEvent::new(KeyCode::Esc, KeyModifiers::NONE))
            .await;
        assert!(!app.show_help);

        app.handle_paste("/model next-model").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert_eq!(app.model_name, "next-model");
        let text = render(&mut app, 100, 30);
        assert!(text.contains("rodent-agent · scout · next-model"), "{text}");
        assert!(text.contains("model set to next-model"), "{text}");

        app.handle_paste("/tools").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        app.handle_paste("/transcript").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        app.handle_paste("/status").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        app.handle_paste("/unknown").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        let text = render(&mut app, 120, 40);
        assert!(
            text.contains("web_search -> web.search.atlas.rodent"),
            "{text}"
        );
        assert!(text.contains("No transcript yet"), "{text}");
        assert!(text.contains("rodentd ok test-version"), "{text}");
        assert!(text.contains("Unknown command /unknown"), "{text}");

        app.handle_paste("/model bad model").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert_eq!(app.model_name, "next-model");

        app.handle_paste("/quit").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert!(app.should_quit());
    }

    #[tokio::test]
    async fn renders_streaming_events_tool_detail_and_run_summary() {
        let dir = tempfile::tempdir().unwrap();
        let mut app = make_app(
            "",
            dir.path(),
            Arc::new(DummyProvider),
            vec![synthetic_tool()],
        );
        let usage = Usage {
            prompt_tokens: 8,
            completion_tokens: 2,
            total_tokens: 10,
            cost: 0.0,
            allowance: 0.0012,
            has_allowance: true,
        };
        let trace = serde_json::json!({
            "flow_id": "fl-1",
            "verdict": "authorized",
            "code": "AUTHORIZED",
            "summary": "scout -> web.search delivered",
            "egress_rule_id": "research-eg-01",
            "steps": [
                {"layer": "dns", "status": "ok", "title": "web.search.atlas.rodent = 10.10.10.101", "detail": "ttl 60s"},
                {"layer": "fw", "status": "ok", "title": "research-eg-01", "eval": [{"rule_id": "research-eg-01", "action": "allow", "result": "match", "reason": ""}]},
                {"layer": "svc", "status": "ok", "title": "web.search executed"}
            ]
        });
        let events = vec![
            AgentEvent::RunStarted {
                run_id: "run-1".into(),
                transcript_path: ".rodent/runs/run-1.jsonl".into(),
            },
            AgentEvent::TurnStarted { turn: 1 },
            AgentEvent::Delta {
                turn: 1,
                text: "Looking ".into(),
            },
            AgentEvent::Delta {
                turn: 1,
                text: "it up".into(),
            },
            AgentEvent::ModelResponse(ModelResponseEvent {
                turn: 1,
                latency_ms: 120,
                content: "Looking it up".into(),
                tool_calls: vec![ToolCall {
                    id: "call-1".into(),
                    name: "web_search".into(),
                    arguments: r#"{"input":"rust"}"#.into(),
                }],
                finish_reason: "tool_calls".into(),
                usage: usage.clone(),
            }),
            AgentEvent::PolicyDecision(PolicyDecisionEvent {
                turn: 1,
                tool_call_index: 0,
                tool_call_id: "call-1".into(),
                tool: "web_search".into(),
                service: "web.search.atlas.rodent".into(),
                allowed: true,
                flow_id: "fl-1".into(),
                verdict: "authorized".into(),
                code: "AUTHORIZED".into(),
                latency_ms: 4,
                trace: Some(trace.clone()),
            }),
            AgentEvent::PolicyComplete(PolicyCompleteEvent {
                turn: 1,
                tool_call_index: 0,
                tool_call_id: "call-1".into(),
                tool: "web_search".into(),
                flow_id: "fl-1".into(),
                ok: true,
                verdict: "delivered".into(),
                code: "DELIVERED".into(),
                latency_ms: 3,
                trace: Some(serde_json::json!({"verdict": "delivered", "code": "DELIVERED"})),
                error: None,
            }),
            AgentEvent::ToolResult(ToolResultEvent {
                turn: 1,
                tool_call_index: 0,
                tool_call_id: "call-1".into(),
                tool: "web_search".into(),
                service: "web.search.atlas.rodent".into(),
                allowed: true,
                executed: true,
                tool_ok: Some(true),
                flow_id: "fl-1".into(),
                output: "results line1\nresults line2".into(),
                output_bytes: 27,
                summary: "synthetic reply (27 bytes)".into(),
                error: String::new(),
                exec_ms: Some(7),
                code: "DELIVERED".into(),
                completion_error: None,
            }),
            AgentEvent::TurnStarted { turn: 2 },
            AgentEvent::ModelResponse(ModelResponseEvent {
                turn: 2,
                latency_ms: 80,
                content: "Final answer".into(),
                tool_calls: vec![],
                finish_reason: "stop".into(),
                usage,
            }),
            AgentEvent::RunFinished {
                summary: summary_completed(),
                error: None,
            },
        ];
        for event in events {
            app.on_ui_event(UiEvent::Agent(event));
        }
        assert!(!app.is_running());
        let text = render(&mut app, 120, 40);
        assert!(text.contains("Looking it up"), "{text}");
        assert!(text.contains("▸ ✓ web_search rust"), "{text}");
        assert!(text.contains("Final answer"), "{text}");
        assert!(
            text.contains("▸ ✓ run completed · 2 turns · 1 tool · 15 tok · 1.2s"),
            "{text}"
        );
        assert!(!text.contains("authorized · AUTHORIZED"), "{text}");
        assert!(!text.contains("executed ok"), "{text}");
        assert!(!text.contains("results line1"), "{text}");
        assert!(!text.contains("assistant · turn"), "{text}");
        let tool_idx = app
            .items
            .iter()
            .position(|item| matches!(item, DisplayItem::ToolCall { .. }))
            .unwrap();
        let run_idx = app
            .items
            .iter()
            .position(|item| matches!(item, DisplayItem::RunEnd { .. }))
            .unwrap();

        // Clicking the compact tool row expands policy/trace/output details.
        click_owner(&mut app, tool_idx);
        assert!(app.expanded_items.contains(&tool_idx));
        let detail = render(&mut app, 120, 40);
        assert!(detail.contains("▾ ✓ web_search rust"), "{detail}");
        assert!(detail.contains("args"), "{detail}");
        assert!(detail.contains("\"input\": \"rust\""), "{detail}");
        assert!(
            detail.contains("policy ALLOW · authorized · AUTHORIZED"),
            "{detail}"
        );
        assert!(
            detail.contains("matched rules: egress research-eg-01"),
            "{detail}"
        );
        assert!(detail.contains("steps · 3"), "{detail}");
        assert!(
            detail.contains("eval research-eg-01 allow -> match"),
            "{detail}"
        );
        assert!(
            detail.contains("complete ok · delivered · DELIVERED"),
            "{detail}"
        );
        assert!(detail.contains("executed ok · 27 B · 7 ms"), "{detail}");
        assert!(detail.contains("results line1"), "{detail}");
        assert!(detail.contains("results line2"), "{detail}");

        // Clicking again collapses it.
        click_owner(&mut app, tool_idx);
        assert!(!app.expanded_items.contains(&tool_idx));
        let collapsed = render(&mut app, 120, 40);
        assert!(collapsed.contains("▸ ✓ web_search rust"), "{collapsed}");
        assert!(!collapsed.contains("policy ALLOW"), "{collapsed}");
        assert!(!collapsed.contains("results line1"), "{collapsed}");

        // Clicking the run summary expands its stats and transcript path.
        click_owner(&mut app, run_idx);
        let run_detail = render(&mut app, 120, 40);
        assert!(run_detail.contains("▾ ✓ run completed"), "{run_detail}");
        assert!(
            run_detail.contains("tokens: prompt 10 + completion 5 = 15"),
            "{run_detail}"
        );
        assert!(
            run_detail.contains("transcript .rodent/runs/test.jsonl"),
            "{run_detail}"
        );
        assert!(
            run_detail.contains("calls: 1 total · 1 allowed"),
            "{run_detail}"
        );
        click_owner(&mut app, run_idx);

        // Keyboard flow: Tab selects a tool, Enter toggles its expansion.
        app.handle_key(KeyEvent::new(KeyCode::Tab, KeyModifiers::NONE))
            .await;
        assert_eq!(app.focus_tool, Some(tool_idx));
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert!(app.expanded_items.contains(&tool_idx));
        let keyboard = render(&mut app, 120, 40);
        assert!(keyboard.contains("policy ALLOW"), "{keyboard}");
        app.handle_key(KeyEvent::new(KeyCode::Esc, KeyModifiers::NONE))
            .await;
        assert!(app.focus_tool.is_none());
    }

    #[tokio::test]
    async fn renders_denials_input_errors_cancel_and_scroll() {
        let dir = tempfile::tempdir().unwrap();
        let mut app = make_app(
            "",
            dir.path(),
            Arc::new(DummyProvider),
            vec![synthetic_tool()],
        );
        app.on_ui_event(UiEvent::Agent(AgentEvent::TurnStarted { turn: 1 }));
        app.on_ui_event(UiEvent::Agent(AgentEvent::ModelResponse(
            ModelResponseEvent {
                turn: 1,
                latency_ms: 10,
                content: String::new(),
                tool_calls: vec![
                    ToolCall {
                        id: "c-deny".into(),
                        name: "web_search".into(),
                        arguments: r#"{"input":"x"}"#.into(),
                    },
                    ToolCall {
                        id: "c-bad".into(),
                        name: "bad_tool".into(),
                        arguments: "{}".into(),
                    },
                ],
                finish_reason: "tool_calls".into(),
                usage: Usage::default(),
            },
        )));
        app.on_ui_event(UiEvent::Agent(AgentEvent::PolicyDecision(PolicyDecisionEvent {
            turn: 1,
            tool_call_index: 0,
            tool_call_id: "c-deny".into(),
            tool: "web_search".into(),
            service: "web.search.atlas.rodent".into(),
            allowed: false,
            flow_id: "fl-2".into(),
            verdict: "blocked".into(),
            code: "EGRESS_DENY".into(),
            latency_ms: 2,
            trace: Some(serde_json::json!({
                "egress_rule_id": "research-eg-07",
                "steps": [{"layer": "fw", "status": "deny", "title": "blocked", "rule_id": "research-eg-07"}]
            })),
        })));
        app.on_ui_event(UiEvent::Agent(AgentEvent::ToolResult(ToolResultEvent {
            turn: 1,
            tool_call_index: 0,
            tool_call_id: "c-deny".into(),
            tool: "web_search".into(),
            service: "web.search.atlas.rodent".into(),
            allowed: false,
            executed: false,
            tool_ok: None,
            flow_id: "fl-2".into(),
            output: r#"{"code":"EGRESS_DENY","error":"network_blocked","flow_id":"fl-2"}"#.into(),
            output_bytes: 61,
            summary: String::new(),
            error: String::new(),
            exec_ms: None,
            code: "EGRESS_DENY".into(),
            completion_error: None,
        })));
        app.on_ui_event(UiEvent::Agent(AgentEvent::ToolError(ToolErrorEvent {
            turn: 1,
            tool_call_index: 1,
            tool_call_id: "c-bad".into(),
            tool: "bad_tool".into(),
            error: "unknown_tool".into(),
            message: "unknown tool \"bad_tool\"".into(),
        })));
        let text = render(&mut app, 110, 36);
        assert!(text.contains("▸ ✗ web_search x · EGRESS_DENY"), "{text}");
        assert!(text.contains("▸ ! bad_tool · unknown_tool"), "{text}");
        assert!(!text.contains("blocked before adapter"), "{text}");
        assert!(!text.contains("no network request"), "{text}");

        // Tab selects the denied tool; Enter expands policy details inline.
        let denied_idx = app
            .items
            .iter()
            .position(|item| matches!(item, DisplayItem::ToolCall { id, .. } if id == "c-deny"))
            .unwrap();
        let bad_idx = app
            .items
            .iter()
            .position(|item| matches!(item, DisplayItem::ToolCall { id, .. } if id == "c-bad"))
            .unwrap();
        app.handle_key(KeyEvent::new(KeyCode::Tab, KeyModifiers::NONE))
            .await;
        assert_eq!(app.focus_tool, Some(denied_idx));
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        let detail = render(&mut app, 120, 40);
        assert!(
            detail.contains("policy DENY · blocked · EGRESS_DENY"),
            "{detail}"
        );
        assert!(
            detail.contains("blocked before adapter · not executed"),
            "{detail}"
        );
        assert!(detail.contains("trace fw:deny"), "{detail}");
        assert!(detail.contains("model received"), "{detail}");
        click_owner(&mut app, bad_idx);
        let bad_detail = render(&mut app, 120, 40);
        assert!(
            bad_detail.contains("input rejected · unknown_tool · no network request"),
            "{bad_detail}"
        );
        assert!(
            bad_detail.contains("unknown tool \"bad_tool\""),
            "{bad_detail}"
        );
        app.handle_key(KeyEvent::new(KeyCode::Esc, KeyModifiers::NONE))
            .await;
        app.expanded_items.clear();

        // Scrolling disables auto-follow until End re-enables it.
        app.auto_scroll = true;
        app.handle_key(KeyEvent::new(KeyCode::PageUp, KeyModifiers::NONE))
            .await;
        assert!(!app.auto_scroll);
        app.handle_key(KeyEvent::new(KeyCode::End, KeyModifiers::NONE))
            .await;
        assert!(app.auto_scroll);
        app.handle_key(KeyEvent::new(KeyCode::Home, KeyModifiers::NONE))
            .await;
        assert!(!app.auto_scroll);

        // Canceling shows stopping state and a canceled run summary.
        app.running = true;
        app.cancel_token = Some(CancellationToken::new());
        app.run_started = Some(Instant::now());
        app.current_turn = 1;
        app.handle_key(KeyEvent::new(KeyCode::Esc, KeyModifiers::NONE))
            .await;
        assert!(app.cancel_requested);
        assert!(app.cancel_token.as_ref().unwrap().is_cancelled());
        app.on_ui_event(UiEvent::Finished(Some("run canceled".into())));
        assert!(!app.is_running());
        assert!(!app.cancel_requested);
        app.push_notice("pre-run failure test", true);
        app.running = true;
        app.run_finished_seen = false;
        app.on_ui_event(UiEvent::Finished(Some("boom".into())));
        assert!(!app.is_running());
        let text = render(&mut app, 120, 45);
        assert!(text.contains("run failed: boom"), "{text}");
    }

    #[tokio::test]
    async fn submit_runs_live_loop_pumps_events_and_updates_summary() {
        let dir = tempfile::tempdir().unwrap();
        let provider = Arc::new(OneShotProvider {
            response: StdMutex::new(Some(ChatResponse {
                message: Message::assistant("hello back", Vec::new()),
                finish_reason: "stop".into(),
                usage: Usage {
                    prompt_tokens: 6,
                    completion_tokens: 4,
                    total_tokens: 10,
                    cost: 0.0,
                    allowance: 0.0,
                    has_allowance: false,
                },
            })),
        });
        let mut app = make_app("say hi", dir.path(), provider, vec![]);
        let mut rx = app.take_receiver().unwrap();
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert!(app.is_running());
        assert_eq!(app.input_text(), "");
        let pump = async {
            loop {
                let ev = rx.recv().await.expect("ui channel closed early");
                app.on_ui_event(ev);
                if !app.is_running() {
                    break;
                }
            }
        };
        tokio::time::timeout(Duration::from_secs(5), pump)
            .await
            .expect("run did not finish");
        assert!(!app.is_running());
        assert!(app.last_summary.as_ref().unwrap().status == "completed");
        assert!(app.last_summary.as_ref().unwrap().final_message == "hello back");
        assert!(app.transcript_path.is_some());
        assert!(Path::new(app.transcript_path.as_ref().unwrap()).exists());
        let text = render(&mut app, 110, 36);
        assert!(text.contains("› say hi"), "{text}");
        assert!(text.contains("hello back"), "{text}");
        assert!(text.contains("run completed"), "{text}");
        assert!(text.contains("completed · 1 turns · 10 tok"), "{text}");
        assert!(!text.contains("assistant · turn"), "{text}");

        app.handle_paste("/transcript").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        let text = render(&mut app, 110, 40);
        assert!(text.contains("Transcript: "), "{text}");
        assert!(text.contains(".jsonl"), "{text}");
        let old_session = app.session_id.clone();

        // Saved session history is listed and can be resumed after /new.
        app.handle_paste("/sessions").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        let text = render(&mut app, 120, 45);
        assert!(text.contains("Saved sessions"), "{text}");
        assert!(text.contains(&old_session), "{text}");
        assert!(text.contains("last: \"say hi\""), "{text}");

        app.handle_paste("/new").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert_ne!(app.session_id, old_session);
        assert!(app.last_summary.is_none());
        let text = render(&mut app, 110, 36);
        assert!(!text.contains("hello back"), "{text}");
        assert!(text.contains("Started a new session."), "{text}");

        app.handle_paste("/resume 1").await;
        app.handle_key(KeyEvent::new(KeyCode::Enter, KeyModifiers::NONE))
            .await;
        assert_eq!(app.session_id, old_session);
        assert_eq!(app.history, vec!["say hi".to_string()]);
        assert_eq!(
            app.last_summary.as_ref().map(|s| s.status.as_str()),
            Some("completed")
        );
        let text = render(&mut app, 110, 40);
        assert!(text.contains("› say hi"), "{text}");
        assert!(text.contains("hello back"), "{text}");
        assert!(text.contains("Resumed session"), "{text}");
        assert!(text.contains("run completed"), "{text}");

        // A fresh App for a resumed Agent reconstructs transcript history too.
        let mut resumed_agent =
            Agent::new(make_config(dir.path(), vec![]), Arc::new(DummyProvider)).unwrap();
        let session = resumed_agent.latest_session().unwrap();
        resumed_agent.load_session(&session).unwrap();
        let mut resumed_app = App::new(
            resumed_agent,
            UiOptions {
                key_source: "env TEST_KEY".into(),
                daemon_label: "ok test-version".into(),
                color: false,
                initial_input: String::new(),
            },
        );
        let text = render(&mut resumed_app, 120, 45);
        assert!(text.contains("Resumed session"), "{text}");
        assert!(text.contains("› say hi"), "{text}");
        assert!(text.contains("hello back"), "{text}");
        assert_eq!(resumed_app.history, vec!["say hi".to_string()]);
    }

    #[test]
    fn sanitizes_wraps_and_truncates_text_helpers() {
        let cleaned = sanitize_text("a\tb\r\nc\x1b[31mred\x07\rnext");
        assert_eq!(cleaned, "a    b\nc[31mred\nnext");
        assert_eq!(truncate_display("héllo", 4), "hél…");
        assert_eq!(truncate_display("abc", 10), "abc");
        assert_eq!(clip_text("abcdef", 3), "abc…");
        let wrapped = wrap_plain("abcd efgh", 4);
        assert_eq!(wrapped, vec!["abcd", " efg", "h"]);
        assert_eq!(wrap_plain("", 5), vec![""]);
        let pref = prefix_wrap("› ", "hello world", 8, Style::default(), Style::default());
        assert_eq!(pref.len(), 2);
        let plain: Vec<String> = pref
            .iter()
            .map(|l| l.spans.iter().map(|s| s.content.as_ref()).collect())
            .collect();
        assert_eq!(plain, vec!["› hello ", "  world"]);
        let rules = trace_rule_strings(Some(&serde_json::json!({
            "egress_rule_id": "eg-1",
            "ingress_rule_id": "in-2",
            "steps": []
        })));
        assert_eq!(rules, vec!["egress eg-1", "ingress in-2"]);
        let layers = trace_layers_line(
            Some(
                &serde_json::json!({"steps": [{"layer": "dns", "status": "ok"}, {"layer": "fw", "status": "deny"}]}),
            ),
            80,
        );
        assert_eq!(layers.as_deref(), Some("dns:ok → fw:deny"));
        assert_eq!(display_width("café"), 4);
    }
}
