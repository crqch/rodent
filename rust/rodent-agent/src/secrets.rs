use std::fmt;
use std::fs;
use std::os::unix::fs::PermissionsExt;
use std::path::{Path, PathBuf};

use crate::config::{Config, expand_home};
use crate::error::AgentError;

pub const DEFAULT_API_KEY_ENV: &str = "OPENCODE_API_KEY";
pub const DEFAULT_API_KEY_FILE: &str = "~/.config/rodent/opencode.key";

/// A resolved API key. The value is deliberately redacted from Debug output
/// and is never serialized into transcripts or event payloads.
#[derive(Clone)]
pub struct ResolvedKey {
    key: String,
    pub source: String,
}

impl ResolvedKey {
    pub fn new(key: String, source: String) -> Self {
        Self { key, source }
    }

    pub fn expose(&self) -> &str {
        &self.key
    }
}

impl fmt::Debug for ResolvedKey {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        f.debug_struct("ResolvedKey")
            .field("key", &"[redacted]")
            .field("source", &self.source)
            .finish()
    }
}

fn read_key_file(path: &Path, display: &str) -> Result<String, String> {
    let meta = fs::metadata(path).map_err(|e| format!("read API key file {display}: {e}"))?;
    if meta.is_dir() {
        return Err(format!("API key path {display} is a directory"));
    }
    let perm = meta.permissions().mode() & 0o777;
    if perm & 0o077 != 0 {
        return Err(format!(
            "API key file {display} has insecure permissions {perm:04o}; run: chmod 600 {display}"
        ));
    }
    if meta.len() > 64 * 1024 {
        return Err(format!(
            "API key file {display} is too large ({} bytes)",
            meta.len()
        ));
    }
    let data = fs::read_to_string(path).map_err(|e| format!("read API key file {display}: {e}"))?;
    let key = data.trim().to_string();
    if key.is_empty() {
        return Err(format!("API key file {display} is empty"));
    }
    if key.chars().any(|c| c.is_whitespace()) {
        return Err(format!(
            "API key file {display} must contain a single key without whitespace"
        ));
    }
    Ok(key)
}

/// Resolve the live model API key with the same order and checks as the Go
/// harness:
/// 1. explicit `model.api_key_file` (0600, `~` supported; no env fallback),
/// 2. the environment variable `model.api_key_env` (default OPENCODE_API_KEY),
/// 3. `~/.config/rodent/opencode.key` when it exists (0600).
pub fn resolve_api_key(cfg: &Config) -> Result<ResolvedKey, AgentError> {
    let explicit = cfg.model.api_key_file.trim();
    if !explicit.is_empty() {
        let path = expand_home(explicit).map_err(AgentError::key)?;
        let key = read_key_file(&path, explicit).map_err(AgentError::key)?;
        return Ok(ResolvedKey::new(key, format!("file {explicit}")));
    }

    let env_name = if cfg.model.api_key_env.trim().is_empty() {
        DEFAULT_API_KEY_ENV
    } else {
        cfg.model.api_key_env.trim()
    };
    if let Ok(value) = std::env::var(env_name) {
        let value = value.trim().to_string();
        if !value.is_empty() {
            return Ok(ResolvedKey::new(value, format!("env {env_name}")));
        }
    }

    match expand_home(DEFAULT_API_KEY_FILE) {
        Ok(path) => match fs::metadata(&path) {
            Ok(_) => {
                let key = read_key_file(&path, DEFAULT_API_KEY_FILE).map_err(AgentError::key)?;
                Ok(ResolvedKey::new(
                    key,
                    format!("file {DEFAULT_API_KEY_FILE}"),
                ))
            }
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => {
                Err(AgentError::key(format!(
                    "API key not available: set ${env_name}, pass --api-key-file FILE, set model.api_key_file, or create {DEFAULT_API_KEY_FILE} with mode 0600"
                )))
            }
            Err(err) => Err(AgentError::key(format!(
                "API key file {DEFAULT_API_KEY_FILE}: {err}"
            ))),
        },
        Err(err) => Err(AgentError::key(format!(
            "API key not available: {err}; set ${env_name}"
        ))),
    }
}

/// Return a non-fatal status for UI/header display without revealing key data.
pub fn key_status(cfg: &Config) -> (bool, String, String) {
    match resolve_api_key(cfg) {
        Ok(key) => {
            let source = key.source.clone();
            (true, source, String::new())
        }
        Err(err) => (false, String::new(), err.to_string()),
    }
}

pub fn path_exists_with_mode(path: &Path) -> bool {
    fs::metadata(path).is_ok()
}

#[allow(dead_code)]
pub fn key_file_path_for_display() -> PathBuf {
    expand_home(DEFAULT_API_KEY_FILE).unwrap_or_else(|_| PathBuf::from(DEFAULT_API_KEY_FILE))
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;

    fn config_with_key_file(file: &str, env_name: &str) -> Config {
        let value = serde_json::json!({
            "agent": "scout",
            "model": {
                "provider": "openai",
                "base_url": "https://example.test/v1",
                "model": "m",
                "api_key_env": env_name,
                "api_key_file": file
            },
            "system_prompt": "test",
            "tools": [],
            "limits": {"max_turns": 2, "max_tool_calls": 2, "max_total_tokens": 0, "max_allowance_usd": 0.0, "max_wall_seconds": 30}
        });
        Config::parse(value.to_string().as_bytes(), "test.json").unwrap()
    }

    fn write_mode(path: &Path, content: &str, mode: u32) {
        fs::write(path, content).unwrap();
        fs::set_permissions(path, fs::Permissions::from_mode(mode)).unwrap();
    }

    #[test]
    fn explicit_key_file_precedence_and_permission_checks() {
        let dir = tempfile::tempdir().unwrap();
        let key_path = dir.path().join("explicit.key");
        write_mode(&key_path, "  secret-from-file  \n", 0o600);
        let env_name = format!("RODENT_TEST_KEY_{}", crate::transcript::random_hex(6));
        unsafe {
            std::env::set_var(&env_name, "secret-from-env");
        }
        let cfg = config_with_key_file(key_path.to_str().unwrap(), &env_name);
        let resolved = resolve_api_key(&cfg).unwrap();
        assert_eq!(resolved.expose(), "secret-from-file");
        assert!(resolved.source.starts_with("file "));
        let debug = format!("{resolved:?}");
        assert!(!debug.contains("secret-from-file"));
        assert!(debug.contains("[redacted]"));

        unsafe {
            std::env::remove_var(&env_name);
        }
        let resolved = resolve_api_key(&cfg).unwrap();
        assert_eq!(resolved.expose(), "secret-from-file");
    }

    #[test]
    fn rejects_insecure_empty_whitespace_and_directory_key_files() {
        let dir = tempfile::tempdir().unwrap();
        let cfg_env = format!("RODENT_TEST_KEY_{}", crate::transcript::random_hex(6));

        let insecure = dir.path().join("insecure.key");
        write_mode(&insecure, "abc", 0o644);
        let cfg = config_with_key_file(insecure.to_str().unwrap(), &cfg_env);
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("insecure permissions"), "{err}");

        let empty = dir.path().join("empty.key");
        write_mode(&empty, " \n", 0o600);
        let cfg = config_with_key_file(empty.to_str().unwrap(), &cfg_env);
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("empty"), "{err}");

        let multi = dir.path().join("multi.key");
        write_mode(&multi, "one two", 0o600);
        let cfg = config_with_key_file(multi.to_str().unwrap(), &cfg_env);
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("without whitespace"), "{err}");

        let cfg = config_with_key_file(dir.path().to_str().unwrap(), &cfg_env);
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("is a directory"), "{err}");

        // An explicitly configured file never falls back to the environment.
        unsafe {
            std::env::set_var(&cfg_env, "env-should-not-win");
        }
        let missing = dir.path().join("missing.key");
        let cfg = config_with_key_file(missing.to_str().unwrap(), &cfg_env);
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("read API key file"), "{err}");
        assert!(!err.contains("env-should-not-win"));
        unsafe {
            std::env::remove_var(&cfg_env);
        }
    }

    #[test]
    fn env_then_default_file_fallback() {
        let env_name = format!("RODENT_TEST_KEY_{}", crate::transcript::random_hex(6));
        unsafe {
            std::env::remove_var(&env_name);
        }
        let cfg = config_with_key_file("", &env_name);
        unsafe {
            std::env::set_var(&env_name, "  env-key  ");
        }
        let resolved = resolve_api_key(&cfg).unwrap();
        assert_eq!(resolved.expose(), "env-key");
        assert_eq!(resolved.source, format!("env {env_name}"));
        unsafe {
            std::env::remove_var(&env_name);
        }

        let old_home = std::env::var_os("HOME");
        let dir = tempfile::tempdir().unwrap();
        unsafe {
            std::env::set_var("HOME", dir.path());
        }
        let key_dir = dir.path().join(".config/rodent");
        fs::create_dir_all(&key_dir).unwrap();
        let key_path = key_dir.join("opencode.key");
        write_mode(&key_path, "default-key", 0o600);
        let resolved = resolve_api_key(&cfg).unwrap();
        assert_eq!(resolved.expose(), "default-key");
        assert_eq!(resolved.source, "file ~/.config/rodent/opencode.key");

        fs::set_permissions(&key_path, fs::Permissions::from_mode(0o640)).unwrap();
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("insecure permissions"), "{err}");

        fs::remove_file(&key_path).unwrap();
        let err = resolve_api_key(&cfg).unwrap_err().to_string();
        assert!(err.contains("API key not available"), "{err}");
        assert!(err.contains(&env_name), "{err}");
        match old_home {
            Some(home) => unsafe { std::env::set_var("HOME", home) },
            None => unsafe { std::env::remove_var("HOME") },
        }
    }
}
