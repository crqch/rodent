use std::fs::{self, File, OpenOptions};
use std::io::Write;
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use chrono::{DateTime, SecondsFormat, Utc};
use rand::RngCore;
use serde::{Deserialize, Serialize};
use serde_json::{Map, Value, json};

fn now_utc() -> DateTime<Utc> {
    Utc::now()
}

pub fn timestamp_nanos(t: DateTime<Utc>) -> String {
    t.to_rfc3339_opts(SecondsFormat::Nanos, true)
}

fn now_nanos() -> String {
    timestamp_nanos(now_utc())
}

pub fn random_hex(bytes: usize) -> String {
    let mut buf = vec![0u8; bytes];
    rand::thread_rng().fill_bytes(&mut buf);
    buf.iter().map(|b| format!("{b:02x}")).collect()
}

pub fn generate_session_id() -> String {
    format!("ses_{}", random_hex(12))
}

pub fn generate_run_id() -> String {
    format!("{}-{}", Utc::now().format("%Y%m%d-%H%M%S"), random_hex(4))
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct RunSummary {
    pub run_id: String,
    pub session_id: String,
    pub agent: String,
    pub model: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub base_url: String,
    pub status: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub final_message: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
    pub turns: i64,
    pub tool_calls: i64,
    pub allowed_calls: i64,
    pub denied_calls: i64,
    pub tool_errors: i64,
    pub prompt_tokens: i64,
    pub completion_tokens: i64,
    pub total_tokens: i64,
    pub allowance_usd: f64,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub workspace: String,
    pub transcript_path: String,
    pub duration_ms: i64,
}

impl RunSummary {
    pub fn fields(&self) -> Map<String, Value> {
        match serde_json::to_value(self) {
            Ok(Value::Object(map)) => map,
            _ => {
                let mut map = Map::new();
                map.insert("status".into(), json!(self.status));
                map.insert("error".into(), json!(self.error));
                map
            }
        }
    }
}

/// Append-only JSONL transcript compatible with the Go harness record shape:
/// every line has `type`, `time`, and the record-specific fields.
pub struct TranscriptWriter {
    file: File,
    path: PathBuf,
}

impl TranscriptWriter {
    pub fn create(path: &Path) -> Result<Self, String> {
        if let Some(dir) = path.parent() {
            fs::create_dir_all(dir).map_err(|e| format!("create transcript directory: {e}"))?;
        }
        let file = OpenOptions::new()
            .create_new(true)
            .write(true)
            .open(path)
            .map_err(|e| format!("create transcript {}: {e}", path.display()))?;
        Ok(Self {
            file,
            path: path.to_path_buf(),
        })
    }

    pub fn path(&self) -> &Path {
        &self.path
    }

    pub fn record(&mut self, kind: &str, fields: Map<String, Value>) -> Result<(), String> {
        let mut rec = Map::new();
        rec.insert("type".into(), Value::String(kind.to_string()));
        rec.insert("time".into(), Value::String(now_nanos()));
        for (k, v) in fields {
            rec.insert(k, v);
        }
        let line = serde_json::to_string(&Value::Object(rec))
            .map_err(|e| format!("encode transcript record: {e}"))?;
        self.file
            .write_all(line.as_bytes())
            .and_then(|_| self.file.write_all(b"\n"))
            .map_err(|e| format!("write transcript: {e}"))
    }
}

/// Display transcript path using the same relative display convention as the
/// configured transcript directory.
pub fn display_transcript_path(transcript_dir: &str, run_id: &str) -> String {
    let p = Path::new(transcript_dir).join(format!("{run_id}.jsonl"));
    p.to_string_lossy().to_string()
}

pub fn temp_epoch_ms() -> i64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or(Duration::ZERO)
        .as_millis() as i64
}

pub fn truncate_runes(s: &str, max: usize) -> String {
    let count = s.chars().count();
    if count <= max {
        return s.to_string();
    }
    if max <= 1 {
        return s.chars().take(max).collect();
    }
    let mut out: String = s.chars().take(max - 1).collect();
    out.push('…');
    out
}

pub fn one_line(s: &str) -> String {
    s.replace(['\r', '\n'], " ").trim().to_string()
}

pub fn compact_json(value: &Value) -> String {
    serde_json::to_string(value).unwrap_or_else(|_| "{\"error\":\"encode_failed\"}".to_string())
}
