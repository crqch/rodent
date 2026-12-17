use std::path::Path;

use serde::Deserialize;
use serde_json::Value;

use super::ExecResult;
use super::decode_args;

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ReadArgs {
    path: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct WriteArgs {
    path: String,
    content: String,
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct ListArgs {
    #[serde(default)]
    path: Option<String>,
}

fn clean_rel_path(raw: &str) -> Result<String, String> {
    if raw.is_empty() {
        return Err("path must not be empty".into());
    }
    if raw.contains('\0') {
        return Err("path must not contain NUL bytes".into());
    }
    let path = Path::new(raw);
    if path.is_absolute() {
        return Err(format!("path {raw:?} must be relative to the workspace"));
    }
    let mut parts: Vec<&str> = Vec::new();
    for part in raw.split('/') {
        match part {
            "" | "." => {}
            ".." => {
                if parts.pop().is_none() {
                    return Err(format!("path {raw:?} escapes workspace"));
                }
            }
            other => parts.push(other),
        }
    }
    if parts.is_empty() {
        return Ok(".".into());
    }
    Ok(parts.join("/"))
}

fn within_root(root: &Path, path: &Path) -> bool {
    path.strip_prefix(root).is_ok()
}

fn resolve_existing(workspace: &Path, raw: &str) -> Result<(std::path::PathBuf, String), String> {
    let clean = clean_rel_path(raw)?;
    let target = if clean == "." {
        workspace.to_path_buf()
    } else {
        workspace.join(&clean)
    };
    let real = std::fs::canonicalize(&target).map_err(|e| format!("resolve {raw:?}: {e}"))?;
    if !within_root(workspace, &real) {
        return Err(format!("path {raw:?} escapes workspace"));
    }
    Ok((real, clean))
}

fn looks_binary(data: &[u8]) -> bool {
    if data.contains(&0) || std::str::from_utf8(data).is_err() {
        return true;
    }
    let controls = data
        .iter()
        .filter(|&&b| (b < 0x20 && b != b'\n' && b != b'\r' && b != b'\t') || b == 0x7f)
        .count();
    !data.is_empty() && controls * 10 > data.len()
}

pub fn exec_read(args: &Value, workspace: &Path, max_file: usize) -> Result<ExecResult, String> {
    let args: ReadArgs = decode_args(args)?;
    if args.path.is_empty() {
        return Err("path is required".into());
    }
    let (real, clean) = resolve_existing(workspace, &args.path)?;
    let meta = std::fs::metadata(&real).map_err(|e| format!("stat {clean:?}: {e}"))?;
    if !meta.is_file() {
        return Err(format!("path {clean:?} is not a regular file"));
    }
    if meta.len() > max_file as u64 {
        return Err(format!(
            "file {clean:?} is too large: {} bytes (max_file_bytes is {max_file})",
            meta.len()
        ));
    }
    let data = std::fs::read(&real).map_err(|e| format!("read {clean:?}: {e}"))?;
    if data.len() > max_file {
        return Err(format!(
            "file {clean:?} exceeds max_file_bytes ({max_file})"
        ));
    }
    if looks_binary(&data) {
        return Err(format!(
            "binary file not supported: {clean:?} contains NUL/control bytes or invalid UTF-8"
        ));
    }
    let output = String::from_utf8_lossy(&data).to_string();
    let summary = format!("read {} bytes from {clean}", data.len());
    Ok(ExecResult { output, summary })
}

fn resolve_write_path(workspace: &Path, raw: &str) -> Result<(std::path::PathBuf, String), String> {
    let clean = clean_rel_path(raw)?;
    if clean == "." {
        return Err(format!("path {raw:?} does not name a file"));
    }
    let target = workspace.join(&clean);
    match std::fs::symlink_metadata(&target) {
        Ok(_) => {
            let real =
                std::fs::canonicalize(&target).map_err(|e| format!("resolve {clean:?}: {e}"))?;
            if !within_root(workspace, &real) {
                return Err(format!("path {clean:?} escapes workspace"));
            }
            let info = std::fs::metadata(&real).map_err(|e| format!("stat {clean:?}: {e}"))?;
            if info.is_dir() {
                return Err(format!("path {clean:?} is a directory"));
            }
            if !info.is_file() {
                return Err(format!("path {clean:?} is not a regular file"));
            }
            return Ok((real, clean));
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("stat {clean:?}: {e}")),
    }

    // Find the nearest existing ancestor of the parent path, resolve it inside
    // the workspace root, then create missing directories.
    let parent = target.parent().unwrap_or(workspace);
    let mut existing = parent.to_path_buf();
    let mut missing: Vec<String> = Vec::new();
    loop {
        match std::fs::symlink_metadata(&existing) {
            Ok(_) => break,
            Err(e) if e.kind() == std::io::ErrorKind::NotFound => {
                if existing == workspace {
                    return Err("workspace root is unavailable".into());
                }
                let name = existing
                    .file_name()
                    .map(|n| n.to_string_lossy().to_string())
                    .ok_or_else(|| "invalid workspace path".to_string())?;
                missing.insert(0, name);
                existing = existing
                    .parent()
                    .ok_or_else(|| "invalid workspace path".to_string())?
                    .to_path_buf();
            }
            Err(e) => return Err(format!("stat parent of {clean:?}: {e}")),
        }
    }
    let resolved_ancestor = std::fs::canonicalize(&existing)
        .map_err(|e| format!("resolve parent of {clean:?}: {e}"))?;
    if !within_root(workspace, &resolved_ancestor) {
        return Err(format!("path {clean:?} escapes workspace"));
    }
    let ancestor_info = std::fs::metadata(&resolved_ancestor)
        .map_err(|e| format!("stat parent of {clean:?}: {e}"))?;
    if !ancestor_info.is_dir() {
        return Err(format!("parent of {clean:?} is not a directory"));
    }
    let mut parent_resolved = resolved_ancestor;
    for comp in missing {
        parent_resolved.push(comp);
        std::fs::create_dir(&parent_resolved)
            .map_err(|e| format!("create directory for {clean:?}: {e}"))?;
    }
    let file_name = target
        .file_name()
        .ok_or_else(|| format!("path {clean:?} does not name a file"))?;
    Ok((parent_resolved.join(file_name), clean))
}

pub fn exec_write(args: &Value, workspace: &Path, max_file: usize) -> Result<ExecResult, String> {
    let args: WriteArgs = decode_args(args)?;
    if args.path.is_empty() {
        return Err("path is required".into());
    }
    if args.content.len() > max_file {
        return Err(format!(
            "content is too large: {} bytes (max_file_bytes is {max_file})",
            args.content.len()
        ));
    }
    let (final_path, clean) = resolve_write_path(workspace, &args.path)?;
    let parent = final_path
        .parent()
        .ok_or_else(|| format!("path {clean:?} has no parent directory"))?;
    if !within_root(workspace, parent) {
        return Err(format!("path {clean:?} escapes workspace"));
    }
    let mut tmp = tempfile::Builder::new()
        .prefix(".rodent-write-")
        .tempfile_in(parent)
        .map_err(|e| format!("create temp file for {clean:?}: {e}"))?;
    use std::io::Write;
    tmp.write_all(args.content.as_bytes())
        .map_err(|e| format!("write {clean:?}: {e}"))?;
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(tmp.path(), std::fs::Permissions::from_mode(0o644))
        .map_err(|e| format!("chmod {clean:?}: {e}"))?;
    tmp.persist(&final_path)
        .map_err(|e| format!("rename into {clean:?}: {}", e.error))?;
    let out = format!("wrote {} bytes to {clean}", args.content.len());
    Ok(ExecResult {
        output: out.clone(),
        summary: out,
    })
}

pub fn exec_list(args: &Value, workspace: &Path) -> Result<ExecResult, String> {
    let args: ListArgs = decode_args(args)?;
    let raw = match args.path {
        None => ".".to_string(),
        Some(p) if p.is_empty() => return Err("path must not be empty".into()),
        Some(p) => p,
    };
    let (real, clean) = resolve_existing(workspace, &raw)?;
    let info = std::fs::metadata(&real).map_err(|e| format!("stat {clean:?}: {e}"))?;
    if !info.is_dir() {
        return Err(format!("path {clean:?} is not a directory"));
    }
    let mut names = Vec::new();
    for entry in std::fs::read_dir(&real).map_err(|e| format!("list {clean:?}: {e}"))? {
        let entry = entry.map_err(|e| format!("list {clean:?}: {e}"))?;
        let mut name = entry.file_name().to_string_lossy().to_string();
        let file_type = entry
            .file_type()
            .map_err(|e| format!("list {clean:?}: {e}"))?;
        if file_type.is_dir() {
            name.push('/');
        }
        names.push(name);
    }
    names.sort();
    let n = names.len();
    let output = names.join("\n");
    Ok(ExecResult {
        summary: format!("listed {n} entries in {clean}"),
        output,
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn rejects_escape_and_symlink_escape() {
        let ws = tempfile::tempdir().unwrap();
        let outside = tempfile::tempdir().unwrap();
        std::fs::write(outside.path().join("secret.txt"), "secret").unwrap();
        std::os::unix::fs::symlink(outside.path().join("secret.txt"), ws.path().join("link"))
            .unwrap();
        assert!(exec_read(&json!({"path":"../secret"}), ws.path(), 1024).is_err());
        assert!(exec_read(&json!({"path":"link"}), ws.path(), 1024).is_err());
        assert!(exec_list(&json!({"path":"link"}), ws.path()).is_err());
    }

    #[test]
    fn read_write_list_and_binary_guard() {
        let ws = tempfile::tempdir().unwrap();
        let w = exec_write(
            &json!({"path":"dir/a.txt","content":"hello"}),
            ws.path(),
            1024,
        )
        .unwrap();
        assert_eq!(w.output, "wrote 5 bytes to dir/a.txt");
        let r = exec_read(&json!({"path":"dir/a.txt"}), ws.path(), 1024).unwrap();
        assert_eq!(r.output, "hello");
        let l = exec_list(&json!({"path":"dir"}), ws.path()).unwrap();
        assert_eq!(l.output, "a.txt");
        std::fs::write(ws.path().join("bin"), b"a\0b").unwrap();
        assert!(exec_read(&json!({"path":"bin"}), ws.path(), 1024).is_err());
        assert!(exec_read(&json!({"path":"dir/a.txt","extra":1}), ws.path(), 1024).is_err());
        assert!(exec_read(&json!({"path":null}), ws.path(), 1024).is_err());
        assert!(exec_write(&json!({"path":"../x","content":"x"}), ws.path(), 1024).is_err());
    }
}

#[cfg(test)]
mod extra_tests {
    use super::*;
    use serde_json::json;

    #[test]
    fn write_rejects_symlinked_parents_and_respects_limits() {
        let ws = tempfile::tempdir().unwrap();
        let outside = tempfile::tempdir().unwrap();
        std::os::unix::fs::symlink(outside.path(), ws.path().join("out")).unwrap();
        let err = exec_write(
            &json!({"path": "out/file.txt", "content": "x"}),
            ws.path(),
            1024,
        )
        .unwrap_err();
        assert!(err.contains("escapes workspace"), "{err}");
        assert!(!outside.path().join("file.txt").exists());

        let err = exec_write(
            &json!({"path": "big.txt", "content": "12345"}),
            ws.path(),
            4,
        )
        .unwrap_err();
        assert!(err.contains("content is too large"), "{err}");

        let err = exec_write(&json!({"path": ".", "content": "x"}), ws.path(), 100).unwrap_err();
        assert!(err.contains("does not name a file"), "{err}");

        let err = exec_write(&json!({"path": "x", "content": null}), ws.path(), 100).unwrap_err();
        assert!(err.contains("must not be null"), "{err}");

        // Existing file symlink escaping the workspace is rejected on write.
        std::fs::write(outside.path().join("target"), "old").unwrap();
        std::os::unix::fs::symlink(outside.path().join("target"), ws.path().join("link")).unwrap();
        let err = exec_write(&json!({"path": "link", "content": "x"}), ws.path(), 100).unwrap_err();
        assert!(err.contains("escapes workspace"), "{err}");
        assert_eq!(
            std::fs::read_to_string(outside.path().join("target")).unwrap(),
            "old"
        );
    }

    #[test]
    fn list_rejects_null_empty_and_absolute_paths() {
        let ws = tempfile::tempdir().unwrap();
        std::fs::create_dir(ws.path().join("sub")).unwrap();
        std::fs::write(ws.path().join("sub/a"), "a").unwrap();
        std::fs::write(ws.path().join("top"), "t").unwrap();
        let listing = exec_list(&json!({"path": "sub"}), ws.path()).unwrap();
        assert_eq!(listing.output, "a");
        assert_eq!(listing.summary, "listed 1 entries in sub");
        let root = exec_list(&json!({}), ws.path()).unwrap();
        assert_eq!(root.output, "sub/\ntop");

        for (args, want) in [
            (json!({"path": ""}), "must not be empty"),
            (json!({"path": null}), "must not be null"),
            (json!({"path": "/etc"}), "relative to the workspace"),
            (json!({"path": "../"}), "escapes workspace"),
            (json!({"path": "nope"}), "resolve"),
        ] {
            let err = exec_list(&args, ws.path()).unwrap_err();
            assert!(err.contains(want), "{args}: {err}");
        }
        let err = exec_read(&json!({"path": "missing"}), ws.path(), 1024).unwrap_err();
        assert!(err.contains("resolve"), "{err}");
        let err = exec_read(&json!({"path": "top"}), ws.path(), 0).unwrap_err();
        assert!(err.contains("too large"), "{err}");
        let other = tempfile::tempdir().unwrap();
        std::fs::write(other.path().join("bin"), b"a\x01b\x02c").unwrap();
        let err = exec_read(&json!({"path": "bin"}), other.path(), 1024).unwrap_err();
        assert!(err.contains("binary file"), "{err}");
    }
}
