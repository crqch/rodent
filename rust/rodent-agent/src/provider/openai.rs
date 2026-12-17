use std::collections::BTreeMap;
use std::time::Duration;

use async_trait::async_trait;
use futures_util::StreamExt;
use reqwest::header::{ACCEPT, AUTHORIZATION, CONTENT_TYPE, RETRY_AFTER, USER_AGENT};
use reqwest::{Client, Method, StatusCode};
use serde::Serialize;
use serde_json::Value;

use crate::error::AgentError;
use crate::provider::{
    ChatRequest, ChatResponse, DeltaCallback, Message, Provider, StreamDelta, ToolCall, Usage,
};
use crate::secrets::ResolvedKey;

const MAX_RESPONSE_BYTES: usize = 8 << 20;
const DEFAULT_RETRY_DELAY: Duration = Duration::from_millis(200);

#[derive(Clone)]
pub struct OpenAIClient {
    client: Client,
    endpoint: String,
    key: ResolvedKey,
    timeout: Duration,
    max_retries: u32,
    default_user_agent: String,
    retry_delay: Duration,
}

struct AttemptError {
    error: AgentError,
    retryable: bool,
    retry_after: Option<Duration>,
}

async fn read_limited_body(response: reqwest::Response) -> Result<Vec<u8>, (AgentError, bool)> {
    let mut stream = response.bytes_stream();
    let mut out: Vec<u8> = Vec::new();
    while let Some(item) = stream.next().await {
        let chunk = item.map_err(|e| {
            (
                AgentError::provider(format!("provider: read response: {e}")),
                true,
            )
        })?;
        if out.len().saturating_add(chunk.len()) > MAX_RESPONSE_BYTES {
            return Err((
                AgentError::provider(format!(
                    "provider: response body exceeds {MAX_RESPONSE_BYTES} byte limit"
                )),
                false,
            ));
        }
        out.extend_from_slice(&chunk);
    }
    Ok(out)
}

fn parse_retry_after(value: &str) -> Option<Duration> {
    let value = value.trim();
    if value.is_empty() {
        return None;
    }
    if let Ok(seconds) = value.parse::<i64>() {
        if seconds < 0 {
            return None;
        }
        return Some(Duration::from_secs((seconds as u64).min(30)));
    }
    if let Ok(when) = chrono::DateTime::parse_from_rfc2822(value) {
        let now = chrono::Utc::now();
        let delta = when.with_timezone(&chrono::Utc) - now;
        if delta.num_seconds() < 0 {
            return Some(Duration::ZERO);
        }
        let ms = delta.num_milliseconds().max(0) as u64;
        return Some(Duration::from_millis(ms.min(30_000)));
    }
    None
}

#[derive(Serialize)]
struct WireRequest {
    model: String,
    messages: Vec<WireMessage>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    tools: Vec<WireTool>,
    #[serde(skip_serializing_if = "Option::is_none")]
    max_tokens: Option<i64>,
    #[serde(skip_serializing_if = "Option::is_none")]
    temperature: Option<f64>,
    stream: bool,
}

#[derive(Serialize)]
struct WireMessage {
    role: String,
    #[serde(skip_serializing_if = "Option::is_none")]
    content: Option<String>,
    #[serde(skip_serializing_if = "Vec::is_empty")]
    tool_calls: Vec<WireToolCall>,
    #[serde(skip_serializing_if = "String::is_empty")]
    tool_call_id: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    name: String,
}

#[derive(Serialize)]
struct WireToolCall {
    id: String,
    #[serde(rename = "type")]
    kind: &'static str,
    function: WireFunction,
}

#[derive(Serialize)]
struct WireFunction {
    name: String,
    arguments: String,
}

#[derive(Serialize)]
struct WireTool {
    #[serde(rename = "type")]
    kind: &'static str,
    function: WireToolSpec,
}

#[derive(Serialize)]
struct WireToolSpec {
    name: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    description: String,
    parameters: Value,
}

impl OpenAIClient {
    pub fn new(
        base_url: &str,
        key: ResolvedKey,
        timeout_seconds: i64,
        max_retries: u32,
        default_user_agent: &str,
    ) -> Result<Self, AgentError> {
        let client = Client::builder()
            .connect_timeout(Duration::from_secs(15))
            .build()
            .map_err(|e| AgentError::provider(format!("provider: build HTTP client: {e}")))?;
        let base = base_url.trim().trim_end_matches('/');
        let base = if base.is_empty() {
            crate::config::DEFAULT_BASE_URL
        } else {
            base
        };
        let endpoint = if base.ends_with("/chat/completions") {
            base.to_string()
        } else {
            format!("{base}/chat/completions")
        };
        Ok(Self {
            client,
            endpoint,
            key,
            timeout: Duration::from_secs(timeout_seconds.max(1) as u64),
            max_retries,
            default_user_agent: if default_user_agent.trim().is_empty() {
                crate::config::DEFAULT_USER_AGENT.to_string()
            } else {
                default_user_agent.trim().to_string()
            },
            retry_delay: DEFAULT_RETRY_DELAY,
        })
    }

    /// Tests use a short retry delay; production uses the default 200ms base.
    pub fn with_retry_delay(mut self, delay: Duration) -> Self {
        self.retry_delay = delay;
        self
    }

    pub fn endpoint(&self) -> &str {
        &self.endpoint
    }

    fn build_request(&self, req: &ChatRequest, stream: bool) -> WireRequest {
        let mut messages = Vec::with_capacity(req.messages.len());
        for msg in &req.messages {
            let content = if msg.role == "assistant"
                && !msg.tool_calls.is_empty()
                && msg.content.is_empty()
            {
                None
            } else {
                Some(msg.content.clone())
            };
            messages.push(WireMessage {
                role: msg.role.clone(),
                content,
                tool_calls: msg
                    .tool_calls
                    .iter()
                    .map(|c| WireToolCall {
                        id: c.id.clone(),
                        kind: "function",
                        function: WireFunction {
                            name: c.name.clone(),
                            arguments: c.arguments.clone(),
                        },
                    })
                    .collect(),
                tool_call_id: msg.tool_call_id.clone(),
                name: msg.name.clone(),
            });
        }
        WireRequest {
            model: req.model.clone(),
            messages,
            tools: req
                .tools
                .iter()
                .map(|t| WireTool {
                    kind: "function",
                    function: WireToolSpec {
                        name: t.name.clone(),
                        description: t.description.clone(),
                        parameters: t.parameters.clone(),
                    },
                })
                .collect(),
            max_tokens: if req.max_tokens > 0 {
                Some(req.max_tokens)
            } else {
                None
            },
            temperature: req.temperature,
            stream,
        }
    }

    async fn attempt(
        &self,
        body: &WireRequest,
        req: &ChatRequest,
        on_delta: Option<DeltaCallback>,
    ) -> Result<ChatResponse, AttemptError> {
        let user_agent = if req.user_agent.trim().is_empty() {
            self.default_user_agent.clone()
        } else {
            req.user_agent.trim().to_string()
        };
        let mut builder = self
            .client
            .request(Method::POST, &self.endpoint)
            .header(AUTHORIZATION, format!("Bearer {}", self.key.expose()))
            .header(CONTENT_TYPE, "application/json")
            .header(ACCEPT, "application/json")
            .header(USER_AGENT, user_agent)
            .timeout(self.timeout);
        if !req.session_id.is_empty() {
            builder = builder.header("x-opencode-session", &req.session_id);
        }
        let builder = builder.json(body);
        let response = builder.send().await.map_err(|e| {
            let canceled = e.is_timeout() || e.is_connect() || e.is_request();
            AttemptError {
                error: AgentError::provider(format!("provider: request failed: {e}")),
                retryable: canceled,
                retry_after: None,
            }
        })?;
        let status = response.status();
        if !status.is_success() {
            let retry_after = response
                .headers()
                .get(RETRY_AFTER)
                .and_then(|v| v.to_str().ok())
                .and_then(parse_retry_after);
            let bytes = match read_limited_body(response).await {
                Ok(bytes) => bytes,
                Err((error, retryable)) => {
                    return Err(AttemptError {
                        error,
                        retryable,
                        retry_after: None,
                    });
                }
            };
            let message = parse_api_error(status, &bytes);
            let retryable = matches!(
                status,
                StatusCode::TOO_MANY_REQUESTS
                    | StatusCode::INTERNAL_SERVER_ERROR
                    | StatusCode::BAD_GATEWAY
                    | StatusCode::SERVICE_UNAVAILABLE
                    | StatusCode::GATEWAY_TIMEOUT
            );
            return Err(AttemptError {
                error: AgentError::provider(message),
                retryable,
                retry_after,
            });
        }
        let content_type = response
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .to_ascii_lowercase();
        if content_type.contains("text/event-stream") {
            return self
                .read_stream(response, on_delta)
                .await
                .map_err(|error| AttemptError {
                    error,
                    retryable: false,
                    retry_after: None,
                });
        }
        let bytes = match read_limited_body(response).await {
            Ok(bytes) => bytes,
            Err((error, retryable)) => {
                return Err(AttemptError {
                    error,
                    retryable,
                    retry_after: None,
                });
            }
        };
        parse_chat_response(&bytes).map_err(|error| AttemptError {
            error,
            retryable: false,
            retry_after: None,
        })
    }

    async fn read_stream(
        &self,
        response: reqwest::Response,
        on_delta: Option<DeltaCallback>,
    ) -> Result<ChatResponse, AgentError> {
        let mut stream = response.bytes_stream();
        let mut pending: Vec<u8> = Vec::new();
        let mut data_lines: Vec<String> = Vec::new();
        let mut content = String::new();
        let mut calls: BTreeMap<u64, PartialCall> = BTreeMap::new();
        let mut finish_reason = String::new();
        let mut usage = Usage::default();
        let mut total_bytes: usize = 0;
        let mut done = false;

        while let Some(item) = stream.next().await {
            let chunk =
                item.map_err(|e| AgentError::provider(format!("provider: read stream: {e}")))?;
            total_bytes += chunk.len();
            if total_bytes > MAX_RESPONSE_BYTES {
                return Err(AgentError::provider(format!(
                    "provider: response body exceeds {MAX_RESPONSE_BYTES} byte limit"
                )));
            }
            pending.extend_from_slice(&chunk);
            while let Some(pos) = pending.iter().position(|b| *b == b'\n') {
                let mut line_bytes: Vec<u8> = pending.drain(..=pos).collect();
                line_bytes.pop();
                if line_bytes.last() == Some(&b'\r') {
                    line_bytes.pop();
                }
                let line = String::from_utf8_lossy(&line_bytes);
                if line.is_empty() {
                    if !data_lines.is_empty() {
                        let data = std::mem::take(&mut data_lines).join("\n");
                        if process_stream_data(
                            &data,
                            &mut content,
                            &mut calls,
                            &mut finish_reason,
                            &mut usage,
                            on_delta.as_ref(),
                            &mut done,
                        )? {
                            done = true;
                            break;
                        }
                    }
                    continue;
                }
                if let Some(rest) = line.strip_prefix("data:") {
                    data_lines.push(rest.trim_start().to_string());
                }
                // event:, id:, retry: and comments are ignored.
            }
            if done {
                break;
            }
        }
        if !done {
            if !pending.is_empty() {
                let line = String::from_utf8_lossy(&pending);
                let line = line.trim_end_matches('\r');
                if let Some(rest) = line.strip_prefix("data:") {
                    data_lines.push(rest.trim_start().to_string());
                }
            }
            if !data_lines.is_empty() {
                let data = std::mem::take(&mut data_lines).join("\n");
                process_stream_data(
                    &data,
                    &mut content,
                    &mut calls,
                    &mut finish_reason,
                    &mut usage,
                    on_delta.as_ref(),
                    &mut done,
                )?;
            }
        }

        let tool_calls: Vec<ToolCall> = calls
            .into_values()
            .map(|c| ToolCall {
                id: c.id,
                name: c.name,
                arguments: c.arguments,
            })
            .collect();
        if finish_reason.is_empty() {
            finish_reason = if tool_calls.is_empty() {
                "stop".into()
            } else {
                "tool_calls".into()
            };
        }
        Ok(ChatResponse {
            message: Message {
                role: "assistant".into(),
                content,
                tool_calls,
                tool_call_id: String::new(),
                name: String::new(),
            },
            finish_reason,
            usage: usage.normalize(),
        })
    }
}

struct PartialCall {
    id: String,
    name: String,
    arguments: String,
}

#[allow(clippy::too_many_arguments)]
fn process_stream_data(
    data: &str,
    content: &mut String,
    calls: &mut BTreeMap<u64, PartialCall>,
    finish_reason: &mut String,
    usage: &mut Usage,
    on_delta: Option<&DeltaCallback>,
    done: &mut bool,
) -> Result<bool, AgentError> {
    let trimmed = data.trim();
    if trimmed.is_empty() {
        return Ok(false);
    }
    if trimmed == "[DONE]" {
        *done = true;
        return Ok(true);
    }
    let value: Value = serde_json::from_str(trimmed)
        .map_err(|e| AgentError::provider(format!("provider: decode stream chunk: {e}")))?;
    if let Some(err) = value.get("error").filter(|v| !v.is_null()) {
        let msg = err
            .get("message")
            .and_then(|m| m.as_str())
            .unwrap_or("stream error");
        return Err(AgentError::provider(format!(
            "provider: stream error: {msg}"
        )));
    }
    if let Some(u) = value.get("usage").and_then(parse_usage) {
        *usage = u;
    }
    let Some(choices) = value.get("choices").and_then(|c| c.as_array()) else {
        return Ok(false);
    };
    let Some(choice) = choices.first() else {
        return Ok(false);
    };
    if let Some(reason) = choice.get("finish_reason").and_then(|v| v.as_str())
        && !reason.is_empty()
    {
        *finish_reason = reason.to_string();
    }
    if let Some(delta) = choice.get("delta").and_then(|d| d.as_object()) {
        if let Some(text) = delta.get("content").and_then(content_text)
            && !text.is_empty()
        {
            content.push_str(&text);
            if let Some(cb) = on_delta {
                cb(StreamDelta::Content(text));
            }
        }
        if let Some(items) = delta.get("tool_calls").and_then(|v| v.as_array()) {
            for (pos, item) in items.iter().enumerate() {
                let index = item
                    .get("index")
                    .and_then(|v| v.as_u64())
                    .unwrap_or(pos as u64);
                let entry = calls.entry(index).or_insert_with(|| PartialCall {
                    id: String::new(),
                    name: String::new(),
                    arguments: String::new(),
                });
                if let Some(id) = item.get("id").and_then(|v| v.as_str())
                    && !id.is_empty()
                {
                    entry.id = id.to_string();
                }
                if let Some(func) = item.get("function") {
                    if let Some(name) = func.get("name").and_then(|v| v.as_str()) {
                        if !name.is_empty() && entry.name.is_empty() {
                            entry.name = name.to_string();
                        } else if !name.is_empty() && !entry.name.ends_with(name) {
                            entry.name.push_str(name);
                        }
                    }
                    if let Some(args) = func.get("arguments") {
                        match args {
                            Value::String(s) => entry.arguments.push_str(s),
                            Value::Null => {}
                            other => entry.arguments.push_str(&other.to_string()),
                        }
                    }
                }
            }
        }
        return Ok(false);
    }
    if let Some(message) = choice.get("message") {
        // Some gateways ignore stream=true and send one full message object.
        let parsed = parse_message_value(message)?;
        if !parsed.content.is_empty() {
            content.push_str(&parsed.content);
            if let Some(cb) = on_delta {
                cb(StreamDelta::Content(parsed.content));
            }
        }
        for (pos, call) in parsed.tool_calls.into_iter().enumerate() {
            calls.insert(
                pos as u64,
                PartialCall {
                    id: call.id,
                    name: call.name,
                    arguments: call.arguments,
                },
            );
        }
        *done = true;
        return Ok(true);
    }
    Ok(false)
}

fn content_text(v: &Value) -> Option<String> {
    match v {
        Value::String(s) => Some(s.clone()),
        Value::Array(parts) => {
            let mut out = String::new();
            for part in parts {
                if let Some(text) = part.get("text").and_then(|t| t.as_str()) {
                    out.push_str(text);
                }
            }
            Some(out)
        }
        _ => None,
    }
}

fn parse_usage(v: &Value) -> Option<Usage> {
    if !v.is_object() {
        return None;
    }
    let mut usage = Usage {
        prompt_tokens: v.get("prompt_tokens").and_then(|n| n.as_i64()).unwrap_or(0),
        completion_tokens: v
            .get("completion_tokens")
            .and_then(|n| n.as_i64())
            .unwrap_or(0),
        total_tokens: v.get("total_tokens").and_then(|n| n.as_i64()).unwrap_or(0),
        cost: v.get("cost").and_then(|n| n.as_f64()).unwrap_or(0.0),
        allowance: 0.0,
        has_allowance: false,
    };
    if let Some(a) = v
        .get("opencode")
        .and_then(|o| o.get("allowance"))
        .and_then(|n| n.as_f64())
    {
        usage.allowance = a;
        usage.has_allowance = true;
    }
    Some(usage.normalize())
}

struct ParsedMessage {
    role: String,
    content: String,
    tool_calls: Vec<ToolCall>,
}

fn parse_message_value(message: &Value) -> Result<ParsedMessage, AgentError> {
    let role = message
        .get("role")
        .and_then(|v| v.as_str())
        .unwrap_or("assistant")
        .to_string();
    let role = if role.is_empty() {
        "assistant".to_string()
    } else {
        role
    };
    let content = match message.get("content") {
        None | Some(Value::Null) => String::new(),
        Some(Value::String(s)) => s.clone(),
        Some(Value::Array(parts)) => {
            let mut out = String::new();
            for part in parts {
                let kind = part.get("type").and_then(|v| v.as_str()).unwrap_or("");
                if (kind == "text" || kind.is_empty())
                    && let Some(text) = part.get("text").and_then(|v| v.as_str())
                {
                    out.push_str(text);
                }
            }
            out
        }
        Some(other) => {
            return Err(AgentError::provider(format!(
                "provider: decode response content: unexpected content type: {}",
                other.to_string().chars().take(32).collect::<String>()
            )));
        }
    };
    let mut tool_calls = Vec::new();
    if let Some(arr) = message.get("tool_calls").and_then(|v| v.as_array()) {
        for (i, call) in arr.iter().enumerate() {
            let id = call
                .get("id")
                .and_then(|v| v.as_str())
                .unwrap_or("")
                .to_string();
            let func = call.get("function").cloned().unwrap_or(Value::Null);
            let name = func
                .get("name")
                .and_then(|v| v.as_str())
                .unwrap_or("")
                .to_string();
            let arguments = parse_tool_arguments(func.get("arguments")).map_err(|e| {
                AgentError::provider(format!("provider: decode tool call {i} arguments: {e}"))
            })?;
            tool_calls.push(ToolCall {
                id,
                name,
                arguments,
            });
        }
    }
    Ok(ParsedMessage {
        role,
        content,
        tool_calls,
    })
}

fn parse_tool_arguments(raw: Option<&Value>) -> Result<String, String> {
    match raw {
        None | Some(Value::Null) => Ok(String::new()),
        Some(Value::String(s)) => Ok(s.clone()),
        Some(other) => Ok(serde_json::to_string(other).map_err(|e| e.to_string())?),
    }
}

fn parse_chat_response(bytes: &[u8]) -> Result<ChatResponse, AgentError> {
    let value: Value = serde_json::from_slice(bytes)
        .map_err(|e| AgentError::provider(format!("provider: decode response: {e}")))?;
    let choices = value
        .get("choices")
        .and_then(|v| v.as_array())
        .ok_or_else(|| AgentError::provider("provider: response contained no choices"))?;
    let choice = choices
        .first()
        .ok_or_else(|| AgentError::provider("provider: response contained no choices"))?;
    let message_value = choice.get("message").cloned().unwrap_or(Value::Null);
    let parsed = parse_message_value(&message_value)?;
    let usage = value.get("usage").and_then(parse_usage).unwrap_or_default();
    Ok(ChatResponse {
        message: Message {
            role: parsed.role,
            content: parsed.content,
            tool_calls: parsed.tool_calls,
            tool_call_id: String::new(),
            name: String::new(),
        },
        finish_reason: choice
            .get("finish_reason")
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string(),
        usage,
    })
}

fn parse_api_error(status: StatusCode, bytes: &[u8]) -> String {
    let mut kind = String::new();
    let mut msg = String::new();
    if let Ok(v) = serde_json::from_slice::<Value>(bytes)
        && let Some(err) = v.get("error")
    {
        kind = err
            .get("type")
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        msg = err
            .get("message")
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string();
        if kind.is_empty()
            && let Some(code) = err.get("code").and_then(|x| x.as_str())
        {
            kind = code.to_string();
        }
    }
    if kind.is_empty() && msg.is_empty() {
        let raw = String::from_utf8_lossy(bytes);
        let trimmed = raw.trim();
        if trimmed.is_empty() {
            msg = status.canonical_reason().unwrap_or("").to_string();
        } else if trimmed.chars().count() > 512 {
            let mut text: String = trimmed.chars().take(512).collect();
            text.push_str("...");
            msg = text;
        } else {
            msg = trimmed.to_string();
        }
    } else if msg.is_empty() {
        msg = status.canonical_reason().unwrap_or("").to_string();
    }
    if kind.is_empty() {
        format!("provider: API error (status {}): {msg}", status.as_u16())
    } else {
        format!(
            "provider: API error (status {}, type {kind}): {msg}",
            status.as_u16()
        )
    }
}

#[async_trait]
impl Provider for OpenAIClient {
    async fn chat(
        &self,
        req: ChatRequest,
        on_delta: Option<DeltaCallback>,
    ) -> Result<ChatResponse, AgentError> {
        if self.key.expose().trim().is_empty() {
            return Err(AgentError::provider("provider: API key is required"));
        }
        if req.model.trim().is_empty() {
            return Err(AgentError::provider("provider: model is required"));
        }
        if req.messages.is_empty() {
            return Err(AgentError::provider(
                "provider: at least one message is required",
            ));
        }
        let body = self.build_request(&req, true);
        let mut attempt: u32 = 0;
        loop {
            match self.attempt(&body, &req, on_delta.clone()).await {
                Ok(resp) => return Ok(resp),
                Err(err) if err.retryable && attempt < self.max_retries => {
                    let linear = self
                        .retry_delay
                        .saturating_mul((attempt + 1).min(150))
                        .min(Duration::from_secs(30));
                    let delay = err.retry_after.unwrap_or(linear);
                    attempt += 1;
                    tokio::time::sleep(delay).await;
                }
                Err(err) => return Err(err.error),
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;

    #[test]
    fn parses_non_streaming_tool_call_and_usage() {
        let body = r#"{
            "choices":[{"message":{"role":"assistant","content":null,"tool_calls":[
                {"id":"c1","type":"function","function":{"name":"web_search","arguments":"{\"input\":\"hi\"}"}}
            ]},"finish_reason":"tool_calls"}],
            "usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":0,"opencode":{"allowance":0.25}}
        }"#;
        let resp = parse_chat_response(body.as_bytes()).unwrap();
        assert_eq!(resp.message.role, "assistant");
        assert_eq!(resp.message.tool_calls.len(), 1);
        assert_eq!(resp.message.tool_calls[0].name, "web_search");
        assert_eq!(resp.message.tool_calls[0].arguments, "{\"input\":\"hi\"}");
        assert_eq!(resp.usage.total_tokens, 15);
        assert_eq!(resp.usage.allowance, 0.25);
        assert!(resp.usage.has_allowance);
    }

    #[test]
    fn normalizes_array_content_parts() {
        let body = r#"{"choices":[{"message":{"role":"assistant","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]}}]}"#;
        let resp = parse_chat_response(body.as_bytes()).unwrap();
        assert_eq!(resp.message.content, "ab");
    }

    struct RawResponse {
        chunks: Vec<Vec<u8>>,
        delay: Duration,
    }

    async fn read_http_request(stream: &mut tokio::net::TcpStream) -> String {
        use tokio::io::AsyncReadExt;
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

    async fn spawn_server(
        responses: Vec<RawResponse>,
    ) -> (
        String,
        Arc<std::sync::Mutex<Vec<String>>>,
        tokio::task::JoinHandle<()>,
    ) {
        use tokio::io::AsyncWriteExt;
        use tokio::net::TcpListener;
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let requests = Arc::new(std::sync::Mutex::new(Vec::new()));
        let requests_clone = requests.clone();
        let handle = tokio::spawn(async move {
            for response in responses {
                let (mut stream, _) = listener.accept().await.unwrap();
                let request = read_http_request(&mut stream).await;
                requests_clone.lock().unwrap().push(request);
                for (i, chunk) in response.chunks.iter().enumerate() {
                    if i > 0 && !response.delay.is_zero() {
                        tokio::time::sleep(response.delay).await;
                    }
                    let _ = stream.write_all(chunk).await;
                    let _ = stream.flush().await;
                }
                let _ = stream.shutdown().await;
            }
        });
        (
            format!("http://127.0.0.1:{}/v1", addr.port()),
            requests,
            handle,
        )
    }

    fn json_response(status: &str, headers: &str, body: &str) -> RawResponse {
        RawResponse {
            chunks: vec![format!(
                "HTTP/1.1 {status}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n{headers}\r\n{body}",
                body.len()
            )
            .into_bytes()],
            delay: Duration::ZERO,
        }
    }

    fn test_request() -> ChatRequest {
        ChatRequest {
            model: "test-model".into(),
            messages: vec![Message::system("be helpful"), Message::user("hello")],
            tools: vec![crate::provider::ToolSpec {
                name: "web_search".into(),
                description: "search".into(),
                parameters: serde_json::json!({"type":"object","properties":{"input":{"type":"string"}}}),
            }],
            max_tokens: 123,
            temperature: Some(0.2),
            session_id: "ses_abc".into(),
            user_agent: "rodent-agent/0.1".into(),
        }
    }

    #[tokio::test]
    async fn streams_sse_tool_calls_deltas_and_usage() {
        let sse_body = concat!(
            "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"},\"finish_reason\":null}]}\n\n",
            "data: {\"choices\":[{\"delta\":{\"content\":\"lo, café\"},\"finish_reason\":null}]}\n\n",
            "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"web_\",\"arguments\":\"{\\\"in\"}}]},\"finish_reason\":null}]}\n\n",
            "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"function\":{\"name\":\"search\",\"arguments\":\"put\\\":\\\"hi\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n",
            "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":4,\"total_tokens\":14,\"opencode\":{\"allowance\":0.5}}}\n\n",
            "data: [DONE]"
        );
        let full = format!(
            "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
            sse_body.len(),
            sse_body
        );
        // Split inside the multibyte UTF-8 sequence for é to ensure chunks are
        // not decoded independently.
        let e_acute = "café".as_bytes();
        let _ = e_acute;
        let cafe_pos = full.find("café").unwrap();
        let split1 = cafe_pos + 4; // after 'caf' and the first byte of é
        let split2 = (cafe_pos + 30).min(full.len());
        let chunks = vec![
            full.as_bytes()[..split1].to_vec(),
            full.as_bytes()[split1..split2].to_vec(),
            full.as_bytes()[split2..].to_vec(),
        ];
        let (base, requests, handle) = spawn_server(vec![RawResponse {
            chunks,
            delay: Duration::from_millis(5),
        }])
        .await;
        let provider = OpenAIClient::new(
            &base,
            ResolvedKey::new("test-key".into(), "test".into()),
            5,
            2,
            "default-agent/1",
        )
        .unwrap()
        .with_retry_delay(Duration::from_millis(1));
        let deltas: Arc<std::sync::Mutex<Vec<String>>> =
            Arc::new(std::sync::Mutex::new(Vec::new()));
        let deltas_clone = deltas.clone();
        let cb: DeltaCallback = Arc::new(move |delta| {
            let StreamDelta::Content(text) = delta;
            deltas_clone.lock().unwrap().push(text);
        });
        let resp = provider.chat(test_request(), Some(cb)).await.unwrap();
        handle.await.unwrap();
        assert_eq!(*deltas.lock().unwrap(), vec!["Hel", "lo, café"]);
        assert_eq!(resp.message.role, "assistant");
        assert_eq!(resp.message.content, "Hello, café");
        assert_eq!(resp.message.tool_calls.len(), 1);
        assert_eq!(resp.message.tool_calls[0].id, "c1");
        assert_eq!(resp.message.tool_calls[0].name, "web_search");
        assert_eq!(resp.message.tool_calls[0].arguments, "{\"input\":\"hi\"}");
        assert_eq!(resp.finish_reason, "tool_calls");
        assert_eq!(resp.usage.prompt_tokens, 10);
        assert_eq!(resp.usage.completion_tokens, 4);
        assert_eq!(resp.usage.total_tokens, 14);
        assert_eq!(resp.usage.allowance, 0.5);
        assert!(resp.usage.has_allowance);

        let request = requests.lock().unwrap()[0].clone();
        let lower = request.to_ascii_lowercase();
        assert!(
            request.starts_with("POST /v1/chat/completions HTTP/1.1"),
            "{request}"
        );
        assert!(
            lower.contains("authorization: bearer test-key"),
            "{request}"
        );
        assert!(lower.contains("x-opencode-session: ses_abc"), "{request}");
        assert!(lower.contains("user-agent: rodent-agent/0.1"), "{request}");
        let body = request.split("\r\n\r\n").nth(1).unwrap();
        let body: Value = serde_json::from_str(body).unwrap();
        assert_eq!(body["model"], "test-model");
        assert_eq!(body["stream"], true);
        assert_eq!(body["max_tokens"], 123);
        assert_eq!(body["temperature"], 0.2);
        assert_eq!(body["messages"][0]["role"], "system");
        assert_eq!(body["messages"][1]["content"], "hello");
        assert_eq!(body["tools"][0]["type"], "function");
        assert_eq!(body["tools"][0]["function"]["name"], "web_search");
    }

    #[tokio::test]
    async fn parses_non_streaming_gateway_response() {
        let body = r#"{"choices":[{"message":{"role":"assistant","content":"answer","tool_calls":[{"id":"c9","type":"function","function":{"name":"calc","arguments":{"b":2,"a":1}}}]},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"cost":0.01}}"#;
        let (base, requests, handle) = spawn_server(vec![json_response("200 OK", "", body)]).await;
        let provider = OpenAIClient::new(
            &base,
            ResolvedKey::new("k".into(), "test".into()),
            5,
            2,
            "ua",
        )
        .unwrap();
        let called = Arc::new(std::sync::atomic::AtomicBool::new(false));
        let called_clone = called.clone();
        let cb: DeltaCallback = Arc::new(move |_| {
            called_clone.store(true, std::sync::atomic::Ordering::SeqCst);
        });
        let resp = provider.chat(test_request(), Some(cb)).await.unwrap();
        handle.await.unwrap();
        assert_eq!(requests.lock().unwrap().len(), 1);
        assert!(!called.load(std::sync::atomic::Ordering::SeqCst));
        assert_eq!(resp.message.content, "answer");
        assert_eq!(resp.message.tool_calls[0].name, "calc");
        assert_eq!(resp.message.tool_calls[0].arguments, r#"{"a":1,"b":2}"#);
        assert_eq!(resp.finish_reason, "tool_calls");
        assert_eq!(resp.usage.total_tokens, 5);
        assert_eq!(resp.usage.cost, 0.01);
        assert!(!resp.usage.has_allowance);
    }

    #[tokio::test]
    async fn retries_429_and_5xx_then_stops_on_client_error() {
        let ok_body = r#"{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}"#;
        let (base, requests, handle) = spawn_server(vec![
            json_response(
                "429 Too Many Requests",
                "Retry-After: 0\r\n",
                r#"{"error":{"type":"rate_limit","message":"slow down"}}"#,
            ),
            json_response("500 Internal Server Error", "", "plain failure"),
            json_response("200 OK", "", ok_body),
        ])
        .await;
        let provider = OpenAIClient::new(
            &base,
            ResolvedKey::new("k".into(), "test".into()),
            5,
            2,
            "ua",
        )
        .unwrap()
        .with_retry_delay(Duration::from_millis(1));
        let resp = provider.chat(test_request(), None).await.unwrap();
        handle.await.unwrap();
        assert_eq!(resp.message.content, "ok");
        assert_eq!(requests.lock().unwrap().len(), 3);

        let (base, requests, handle) = spawn_server(vec![json_response(
            "400 Bad Request",
            "",
            r#"{"error":{"type":"invalid_request","message":"bad request"}}"#,
        )])
        .await;
        let provider = OpenAIClient::new(
            &base,
            ResolvedKey::new("k".into(), "test".into()),
            5,
            2,
            "ua",
        )
        .unwrap()
        .with_retry_delay(Duration::from_millis(1));
        let err = provider
            .chat(test_request(), None)
            .await
            .unwrap_err()
            .to_string();
        handle.await.unwrap();
        assert_eq!(requests.lock().unwrap().len(), 1);
        assert_eq!(
            err,
            "provider: API error (status 400, type invalid_request): bad request"
        );
    }
}
