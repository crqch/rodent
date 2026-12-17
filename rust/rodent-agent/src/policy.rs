use std::path::{Path, PathBuf};
use std::time::Duration;

use bytes::{Bytes, BytesMut};
use http_body_util::{BodyExt, Full};
use hyper::body::Incoming;
use hyper::client::conn::http1;
use hyper::{Method, Request};
use hyper_util::rt::TokioIo;
use serde::{Deserialize, Serialize};
use serde_json::Value;
use tokio::net::UnixStream;

use crate::error::AgentError;

pub const COMPLETE_TIMEOUT: Duration = Duration::from_secs(15);
const DIAL_TIMEOUT: Duration = Duration::from_secs(5);
const MAX_RESPONSE_BYTES: usize = 64 << 20;

#[derive(Debug, Clone, Serialize)]
pub struct AuthorizeRequest {
    pub agent: String,
    pub target: String,
    pub payload: String,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub protocol: String,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub port: i64,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub ttl: i64,
    #[serde(skip_serializing_if = "is_zero_i64")]
    pub max_payload: i64,
}

fn is_zero_i64(v: &i64) -> bool {
    *v == 0
}

#[derive(Debug, Clone, Deserialize)]
pub struct AuthorizeResponse {
    #[serde(default)]
    pub allowed: bool,
    #[serde(default)]
    pub flow_id: String,
    #[serde(default)]
    pub verdict: String,
    #[serde(default)]
    pub code: String,
    #[serde(default)]
    pub trace: Option<Value>,
}

#[derive(Debug, Clone, Serialize)]
pub struct CompleteRequest {
    pub flow_id: String,
    pub response: String,
    pub bytes_resp: i64,
    #[serde(skip_serializing_if = "String::is_empty")]
    pub summary: String,
    #[serde(skip_serializing_if = "is_false")]
    pub synthetic: bool,
}

fn is_false(v: &bool) -> bool {
    !*v
}

#[derive(Debug, Clone, Deserialize)]
pub struct CompleteResponse {
    #[serde(default)]
    pub trace: Option<Value>,
}

#[derive(Debug, Clone, Deserialize)]
pub struct HealthResponse {
    #[serde(default)]
    pub status: String,
    #[serde(default)]
    pub version: String,
}

#[derive(Debug, Clone, Deserialize)]
struct ErrorEnvelope {
    #[serde(default)]
    error: Option<ErrorBody>,
}

#[derive(Debug, Clone, Deserialize)]
struct ErrorBody {
    #[serde(rename = "type", default)]
    kind: String,
    #[serde(default)]
    message: String,
}

/// Data-plane client for `rodentd` over its Unix-domain HTTP socket.
/// Only `/v1/health`, `/v1/authorize`, and `/v1/complete` are used.
#[derive(Debug, Clone)]
pub struct PolicyClient {
    socket_path: PathBuf,
}

impl PolicyClient {
    pub fn new(socket_path: &str) -> Self {
        let raw = if socket_path.trim().is_empty() {
            ".rodent/rodentd.sock"
        } else {
            socket_path.trim()
        };
        Self {
            socket_path: PathBuf::from(raw),
        }
    }

    pub fn socket_path(&self) -> &Path {
        &self.socket_path
    }

    async fn send<T: for<'de> Deserialize<'de>>(
        &self,
        method: Method,
        path: &str,
        body: Option<Vec<u8>>,
        timeout: Option<Duration>,
    ) -> Result<T, AgentError> {
        let fut = self.send_inner::<T>(method, path, body);
        match timeout {
            Some(limit) => tokio::time::timeout(limit, fut).await.map_err(|_| {
                AgentError::policy(format!("rodentd request timed out after {:?}", limit))
            })?,
            None => fut.await,
        }
    }

    async fn send_inner<T: for<'de> Deserialize<'de>>(
        &self,
        method: Method,
        path: &str,
        body: Option<Vec<u8>>,
    ) -> Result<T, AgentError> {
        let stream = tokio::time::timeout(DIAL_TIMEOUT, UnixStream::connect(&self.socket_path))
            .await
            .map_err(|_| {
                AgentError::policy(format!(
                    "rodentd is not reachable at {}; start it with: rodentd",
                    self.socket_path.display()
                ))
            })?
            .map_err(|e| {
                AgentError::policy(format!(
                    "rodentd is not reachable at {}: {e}; start it with: rodentd",
                    self.socket_path.display()
                ))
            })?;
        let io = TokioIo::new(stream);
        let (mut sender, conn) = http1::handshake(io)
            .await
            .map_err(|e| AgentError::policy(format!("rodentd handshake failed: {e}")))?;
        tokio::spawn(async move {
            let _ = conn.await;
        });

        let mut builder = Request::builder()
            .method(method)
            .uri(path)
            .header("Host", "localhost")
            .header("Accept", "application/json");
        if body.is_some() {
            builder = builder.header("Content-Type", "application/json");
        }
        let req = builder
            .body(Full::new(Bytes::from(body.unwrap_or_default())))
            .map_err(|e| AgentError::policy(format!("build rodentd request: {e}")))?;
        let resp: hyper::Response<Incoming> = sender
            .send_request(req)
            .await
            .map_err(|e| AgentError::policy(format!("rodentd request failed: {e}")))?;
        let status = resp.status();
        let mut body = resp.into_body();
        let mut bytes = BytesMut::new();
        while let Some(frame) = body
            .frame()
            .await
            .transpose()
            .map_err(|e| AgentError::policy(format!("read rodentd response: {e}")))?
        {
            if let Ok(data) = frame.into_data() {
                if bytes.len().saturating_add(data.len()) > MAX_RESPONSE_BYTES {
                    return Err(AgentError::policy("rodentd response was too large"));
                }
                bytes.extend_from_slice(&data);
            }
        }
        let bytes = bytes.freeze();
        if !status.is_success() {
            let mut kind = String::new();
            let mut message = String::new();
            if let Ok(env) = serde_json::from_slice::<ErrorEnvelope>(&bytes)
                && let Some(err) = env.error
            {
                kind = err.kind;
                message = err.message;
            }
            if kind.is_empty() && message.is_empty() {
                let raw = String::from_utf8_lossy(&bytes);
                let trimmed = raw.trim();
                if !trimmed.is_empty() {
                    let mut text: String = trimmed.chars().take(300).collect();
                    if trimmed.chars().count() > 300 {
                        text.push('…');
                    }
                    message = text;
                }
            }
            if message.is_empty() {
                message = status.canonical_reason().unwrap_or("").to_string();
            }
            let mut out = format!("policy API error (HTTP {}", status.as_u16());
            if !kind.is_empty() {
                out.push_str(", ");
                out.push_str(&kind);
            }
            out.push(')');
            if !message.is_empty() {
                out.push_str(": ");
                out.push_str(&message);
            }
            return Err(AgentError::policy(out));
        }
        serde_json::from_slice(&bytes)
            .map_err(|e| AgentError::policy(format!("decode rodentd response: {e}")))
    }

    pub async fn health(&self) -> Result<HealthResponse, AgentError> {
        self.send(
            Method::GET,
            "/v1/health",
            None,
            Some(Duration::from_millis(1500)),
        )
        .await
    }

    pub async fn authorize(&self, req: &AuthorizeRequest) -> Result<AuthorizeResponse, AgentError> {
        let body = serde_json::to_vec(req)
            .map_err(|e| AgentError::policy(format!("encode authorize request: {e}")))?;
        self.send(Method::POST, "/v1/authorize", Some(body), None)
            .await
    }

    pub async fn complete(&self, req: &CompleteRequest) -> Result<CompleteResponse, AgentError> {
        let body = serde_json::to_vec(req)
            .map_err(|e| AgentError::policy(format!("encode complete request: {e}")))?;
        self.send(
            Method::POST,
            "/v1/complete",
            Some(body),
            Some(COMPLETE_TIMEOUT),
        )
        .await
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::UnixListener;

    struct FakeResponse {
        status: u16,
        body: String,
    }

    async fn read_request(stream: &mut tokio::net::UnixStream) -> String {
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

    async fn spawn_daemon(
        socket: std::path::PathBuf,
        responses: Vec<FakeResponse>,
    ) -> (Arc<Mutex<Vec<String>>>, tokio::task::JoinHandle<()>) {
        let listener = UnixListener::bind(&socket).unwrap();
        let requests = Arc::new(Mutex::new(Vec::new()));
        let requests_clone = requests.clone();
        let handle = tokio::spawn(async move {
            for response in responses {
                let (mut stream, _) = listener.accept().await.unwrap();
                let request = read_request(&mut stream).await;
                requests_clone.lock().unwrap().push(request);
                let reason = match response.status {
                    200 => "OK",
                    404 => "Not Found",
                    500 => "Internal Server Error",
                    _ => "Error",
                };
                let reply = format!(
                    "HTTP/1.1 {} {}\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{}",
                    response.status,
                    reason,
                    response.body.len(),
                    response.body
                );
                let _ = stream.write_all(reply.as_bytes()).await;
                let _ = stream.shutdown().await;
            }
        });
        (requests, handle)
    }

    fn body_of(request: &str) -> Value {
        let body = request.split("\r\n\r\n").nth(1).unwrap_or("");
        serde_json::from_str(body).unwrap_or(Value::Null)
    }

    #[tokio::test]
    async fn health_authorize_and_complete_round_trip() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (requests, handle) = spawn_daemon(
            socket.clone(),
            vec![
                FakeResponse {
                    status: 200,
                    body: r#"{"status":"ok","version":"0.1.0-beta.1"}"#.into(),
                },
                FakeResponse {
                    status: 200,
                    body: r#"{"allowed":true,"flow_id":"fl-1","verdict":"authorized","code":"AUTHORIZED","trace":{"flow_id":"fl-1","egress_rule_id":"research-eg-01","steps":[{"layer":"dns","status":"ok","title":"resolved"}]}}"#.into(),
                },
                FakeResponse {
                    status: 200,
                    body: r#"{"trace":{"verdict":"delivered","code":"DELIVERED","egress_rule_id":"research-eg-01"}}"#.into(),
                },
            ],
        )
        .await;
        let client = PolicyClient::new(socket.to_str().unwrap());
        let health = client.health().await.unwrap();
        assert_eq!(health.status, "ok");
        assert_eq!(health.version, "0.1.0-beta.1");
        let auth = client
            .authorize(&AuthorizeRequest {
                agent: "scout".into(),
                target: "web.search.atlas.rodent".into(),
                payload: r#"{"input":"hi"}"#.into(),
                protocol: String::new(),
                port: 0,
                ttl: 0,
                max_payload: 1 << 20,
            })
            .await
            .unwrap();
        assert!(auth.allowed);
        assert_eq!(auth.flow_id, "fl-1");
        assert_eq!(auth.code, "AUTHORIZED");
        let trace = auth.trace.unwrap();
        assert_eq!(trace["egress_rule_id"], "research-eg-01");
        let complete = client
            .complete(&CompleteRequest {
                flow_id: "fl-1".into(),
                response: "preview".into(),
                bytes_resp: 12,
                summary: "synthetic reply".into(),
                synthetic: false,
            })
            .await
            .unwrap();
        assert_eq!(complete.trace.unwrap()["code"], "DELIVERED");
        handle.await.unwrap();

        let reqs = requests.lock().unwrap();
        assert_eq!(reqs.len(), 3);
        assert!(reqs[0].starts_with("GET /v1/health HTTP/1.1\r\n"));
        assert!(reqs[1].starts_with("POST /v1/authorize HTTP/1.1\r\n"));
        let auth_body = body_of(&reqs[1]);
        assert_eq!(auth_body["agent"], "scout");
        assert_eq!(auth_body["target"], "web.search.atlas.rodent");
        assert_eq!(auth_body["payload"], r#"{"input":"hi"}"#);
        assert_eq!(auth_body["max_payload"], 1 << 20);
        assert!(auth_body.get("protocol").is_none());
        assert!(auth_body.get("port").is_none());
        assert!(auth_body.get("ttl").is_none());
        assert!(reqs[2].starts_with("POST /v1/complete HTTP/1.1\r\n"));
        let complete_body = body_of(&reqs[2]);
        assert_eq!(complete_body["flow_id"], "fl-1");
        assert_eq!(complete_body["response"], "preview");
        assert_eq!(complete_body["bytes_resp"], 12);
        assert_eq!(complete_body["summary"], "synthetic reply");
        assert!(complete_body.get("synthetic").is_none());
    }

    #[tokio::test]
    async fn parses_denials_and_formats_policy_errors() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("rodentd.sock");
        let (_, handle) = spawn_daemon(
            socket.clone(),
            vec![
                FakeResponse {
                    status: 200,
                    body: r#"{"allowed":false,"flow_id":"fl-2","verdict":"blocked","code":"EGRESS_DENY"}"#.into(),
                },
                FakeResponse {
                    status: 500,
                    body: r#"{"error":{"type":"state_error","message":"state unavailable"}}"#.into(),
                },
                FakeResponse {
                    status: 404,
                    body: "unknown path".into(),
                },
            ],
        )
        .await;
        let client = PolicyClient::new(socket.to_str().unwrap());
        let auth = client
            .authorize(&AuthorizeRequest {
                agent: "scout".into(),
                target: "shell.exec".into(),
                payload: "{}".into(),
                protocol: String::new(),
                port: 0,
                ttl: 0,
                max_payload: 1024,
            })
            .await
            .unwrap();
        assert!(!auth.allowed);
        assert_eq!(auth.code, "EGRESS_DENY");
        assert!(auth.trace.is_none());

        let err = client
            .authorize(&AuthorizeRequest {
                agent: "scout".into(),
                target: "shell.exec".into(),
                payload: "{}".into(),
                protocol: String::new(),
                port: 0,
                ttl: 0,
                max_payload: 1024,
            })
            .await
            .unwrap_err()
            .to_string();
        assert_eq!(
            err,
            "policy API error (HTTP 500, state_error): state unavailable"
        );

        let err = client
            .authorize(&AuthorizeRequest {
                agent: "scout".into(),
                target: "shell.exec".into(),
                payload: "{}".into(),
                protocol: String::new(),
                port: 0,
                ttl: 0,
                max_payload: 1024,
            })
            .await
            .unwrap_err()
            .to_string();
        assert!(err.contains("HTTP 404"), "{err}");
        assert!(err.contains("unknown path"), "{err}");
        handle.await.unwrap();
    }

    #[tokio::test]
    async fn reports_unreachable_daemon() {
        let dir = tempfile::tempdir().unwrap();
        let socket = dir.path().join("missing.sock");
        let client = PolicyClient::new(socket.to_str().unwrap());
        let err = client.health().await.unwrap_err().to_string();
        assert!(err.contains("rodentd is not reachable at"), "{err}");
        assert!(err.contains("start it with: rodentd"), "{err}");
    }
}
