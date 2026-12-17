use std::fs;
use std::io::Write;
use std::path::{Path, PathBuf};

use chrono::{SecondsFormat, Utc};
use serde::{Deserialize, Serialize};

use crate::provider::Message;
use crate::transcript::RunSummary;

const SESSION_VERSION: u32 = 1;

pub fn now_timestamp() -> String {
    Utc::now().to_rfc3339_opts(SecondsFormat::Nanos, true)
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SessionRun {
    pub run_id: String,
    pub transcript_path: String,
    pub status: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub error: String,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub final_message: String,
    #[serde(default)]
    pub turns: i64,
    #[serde(default)]
    pub tool_calls: i64,
    #[serde(default)]
    pub allowed_calls: i64,
    #[serde(default)]
    pub denied_calls: i64,
    #[serde(default)]
    pub tool_errors: i64,
    #[serde(default)]
    pub total_tokens: i64,
    #[serde(default)]
    pub allowance_usd: f64,
    #[serde(default)]
    pub duration_ms: i64,
}

impl From<&RunSummary> for SessionRun {
    fn from(summary: &RunSummary) -> Self {
        Self {
            run_id: summary.run_id.clone(),
            transcript_path: summary.transcript_path.clone(),
            status: summary.status.clone(),
            error: summary.error.clone(),
            final_message: summary.final_message.clone(),
            turns: summary.turns,
            tool_calls: summary.tool_calls,
            allowed_calls: summary.allowed_calls,
            denied_calls: summary.denied_calls,
            tool_errors: summary.tool_errors,
            total_tokens: summary.total_tokens,
            allowance_usd: summary.allowance_usd,
            duration_ms: summary.duration_ms,
        }
    }
}

/// Persisted conversation state for one agent session. It is local history and
/// model context only: no API keys or provider credentials are stored.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SessionFile {
    #[serde(default = "default_version")]
    pub version: u32,
    pub session_id: String,
    pub agent: String,
    #[serde(default)]
    pub model: String,
    #[serde(default)]
    pub base_url: String,
    #[serde(default)]
    pub workspace: String,
    #[serde(default)]
    pub created_at: String,
    #[serde(default)]
    pub updated_at: String,
    #[serde(default)]
    pub messages: Vec<Message>,
    #[serde(default)]
    pub runs: Vec<SessionRun>,
    #[serde(default)]
    pub prompts: Vec<String>,
}

fn default_version() -> u32 {
    SESSION_VERSION
}

impl SessionFile {
    pub fn new(
        session_id: String,
        agent: String,
        model: String,
        base_url: String,
        workspace: String,
        messages: Vec<Message>,
    ) -> Self {
        let now = now_timestamp();
        Self {
            version: SESSION_VERSION,
            session_id,
            agent,
            model,
            base_url,
            workspace,
            created_at: now.clone(),
            updated_at: now,
            messages,
            runs: Vec::new(),
            prompts: Vec::new(),
        }
    }

    pub fn short_id(&self) -> String {
        let id = &self.session_id;
        if id.len() > 16 {
            format!("{}…", &id[..16])
        } else {
            id.clone()
        }
    }

    pub fn touch(&mut self) {
        self.updated_at = now_timestamp();
    }
}

pub fn valid_session_id(id: &str) -> bool {
    !id.is_empty()
        && id.len() <= 64
        && id
            .chars()
            .all(|c| c.is_ascii_alphanumeric() || c == '_' || c == '-')
        && !id.contains("..")
}

/// Stores one JSON file per session under `<transcript_dir>/sessions/`.
#[derive(Debug, Clone)]
pub struct SessionStore {
    dir: PathBuf,
}

impl SessionStore {
    pub fn new(transcript_dir: &str) -> Self {
        let base = if transcript_dir.trim().is_empty() {
            ".rodent/runs"
        } else {
            transcript_dir.trim()
        };
        Self {
            dir: Path::new(base).join("sessions"),
        }
    }

    pub fn dir(&self) -> &Path {
        &self.dir
    }

    pub fn path_for(&self, session_id: &str) -> PathBuf {
        self.dir.join(format!("{session_id}.json"))
    }

    pub fn save(&self, session: &SessionFile) -> Result<(), String> {
        if !valid_session_id(&session.session_id) {
            return Err(format!("invalid session id {:?}", session.session_id));
        }
        fs::create_dir_all(&self.dir)
            .map_err(|e| format!("create session directory {}: {e}", self.dir.display()))?;
        let data = serde_json::to_vec_pretty(session)
            .map_err(|e| format!("encode session {}: {e}", session.session_id))?;
        let mut tmp = tempfile::Builder::new()
            .prefix(".session-")
            .tempfile_in(&self.dir)
            .map_err(|e| format!("create temp session file: {e}"))?;
        tmp.write_all(&data)
            .map_err(|e| format!("write session file: {e}"))?;
        tmp.as_file()
            .sync_all()
            .map_err(|e| format!("sync session file: {e}"))?;
        use std::os::unix::fs::PermissionsExt;
        let _ = fs::set_permissions(tmp.path(), fs::Permissions::from_mode(0o600));
        tmp.persist(self.path_for(&session.session_id))
            .map_err(|e| format!("persist session file: {}", e.error))?;
        Ok(())
    }

    pub fn load(&self, session_id: &str) -> Result<SessionFile, String> {
        if !valid_session_id(session_id) {
            return Err(format!("invalid session id {session_id:?}"));
        }
        let path = self.path_for(session_id);
        let data = fs::read(&path).map_err(|e| format!("read session {}: {e}", path.display()))?;
        let session: SessionFile = serde_json::from_slice(&data)
            .map_err(|e| format!("decode session {}: {e}", path.display()))?;
        if session.session_id != session_id {
            return Err(format!(
                "session file {} contains mismatched id {:?}",
                path.display(),
                session.session_id
            ));
        }
        Ok(session)
    }

    /// Most recent first. Invalid or malformed session files are skipped.
    pub fn list(&self) -> Vec<SessionFile> {
        let Ok(entries) = fs::read_dir(&self.dir) else {
            return Vec::new();
        };
        let mut sessions = Vec::new();
        for entry in entries.flatten() {
            let path = entry.path();
            if path.extension().and_then(|e| e.to_str()) != Some("json") {
                continue;
            }
            let Some(stem) = path.file_stem().and_then(|s| s.to_str()) else {
                continue;
            };
            if !valid_session_id(stem) {
                continue;
            }
            if let Ok(data) = fs::read(&path)
                && let Ok(session) = serde_json::from_slice::<SessionFile>(&data)
                && session.session_id == stem
            {
                sessions.push(session);
            }
        }
        sessions.sort_by(|a, b| {
            b.updated_at
                .cmp(&a.updated_at)
                .then_with(|| b.session_id.cmp(&a.session_id))
        });
        sessions
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample_session(id: &str) -> SessionFile {
        let mut session = SessionFile::new(
            id.into(),
            "builder".into(),
            "model".into(),
            "http://example.test/v1".into(),
            "/tmp/work".into(),
            vec![
                Message::system("prompt"),
                Message::user("hello"),
                Message::assistant("hi", Vec::new()),
            ],
        );
        session.prompts.push("hello".into());
        session.runs.push(SessionRun {
            run_id: "run-1".into(),
            transcript_path: ".rodent/runs/run-1.jsonl".into(),
            status: "completed".into(),
            error: String::new(),
            final_message: "hi".into(),
            turns: 1,
            tool_calls: 0,
            allowed_calls: 0,
            denied_calls: 0,
            tool_errors: 0,
            total_tokens: 12,
            allowance_usd: 0.0,
            duration_ms: 50,
        });
        session
    }

    #[test]
    fn validates_session_ids() {
        assert!(valid_session_id("ses_abcdef012345"));
        assert!(valid_session_id("ses-a_b"));
        for bad in ["", "../x", "a/b", "ses..x", "a b", "a\\b"] {
            assert!(!valid_session_id(bad), "{bad:?}");
        }
    }

    #[test]
    fn saves_loads_lists_and_sorts_sessions() {
        let dir = tempfile::tempdir().unwrap();
        let store = SessionStore::new(dir.path().to_str().unwrap());
        assert!(store.list().is_empty());
        assert!(store.load("ses_missing").is_err());

        let mut a = sample_session("ses_aaa");
        a.updated_at = "2026-01-01T00:00:00.000000000Z".into();
        let mut b = sample_session("ses_bbb");
        b.updated_at = "2026-02-01T00:00:00.000000000Z".into();
        store.save(&a).unwrap();
        store.save(&b).unwrap();
        // Overwrite is atomic and allowed.
        a.prompts.push("second".into());
        store.save(&a).unwrap();

        let loaded = store.load("ses_aaa").unwrap();
        assert_eq!(loaded.session_id, "ses_aaa");
        assert_eq!(loaded.messages.len(), 3);
        assert_eq!(loaded.prompts, vec!["hello", "second"]);
        assert_eq!(loaded.runs.len(), 1);

        let list = store.list();
        let ids: Vec<&str> = list.iter().map(|s| s.session_id.as_str()).collect();
        assert_eq!(ids, vec!["ses_bbb", "ses_aaa"]);

        // Malformed/foreign files are ignored.
        fs::write(store.dir().join("ses_bad.json"), b"not json").unwrap();
        fs::write(store.dir().join("ignored.txt"), b"{}").unwrap();
        assert_eq!(store.list().len(), 2);
        assert!(store.load("../escape").is_err());
    }
}
