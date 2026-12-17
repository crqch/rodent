use std::collections::HashSet;
use std::io;
use std::os::fd::{FromRawFd, OwnedFd};
use std::os::unix::process::CommandExt;
use std::path::{Path, PathBuf};
use std::process::Stdio;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use serde::Deserialize;
use serde_json::Value;
use tokio::io::AsyncReadExt;
use tokio::process::Command;
use tokio_util::sync::CancellationToken;

use super::{ExecResult, decode_args, validate_program_name};

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct CmdArgs {
    program: String,
    #[serde(default)]
    args: Vec<String>,
}

struct TempTree(PathBuf);

impl Drop for TempTree {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

pub async fn exec(
    args: &Value,
    workspace: &Path,
    allowed_programs: &HashSet<String>,
    timeout: Duration,
    max_output: usize,
    cancel: &CancellationToken,
) -> Result<ExecResult, String> {
    let args: CmdArgs = decode_args(args)?;
    if args.program.is_empty() {
        return Err("program is required".into());
    }
    validate_program_name(&args.program)
        .map_err(|e| format!("invalid program {:?}: {e}", args.program))?;
    if !allowed_programs.contains(&args.program) {
        return Err(format!("program {:?} is not allowed", args.program));
    }
    for (i, arg) in args.args.iter().enumerate() {
        if arg.contains('\0') {
            return Err(format!("argument {i} contains a NUL byte"));
        }
    }

    let temp_path =
        std::env::temp_dir().join(format!("rodent-tool-{}", crate::transcript::random_hex(8)));
    let temp = TempTree(temp_path.clone());
    std::fs::create_dir_all(&temp.0).map_err(|e| format!("create temporary environment: {e}"))?;
    let home = temp.0.join("home");
    let tmp_dir = temp.0.join("tmp");
    let go_cache = temp.0.join("gocache");
    let go_path = temp.0.join("gopath");
    for d in [&home, &tmp_dir, &go_cache, &go_path] {
        std::fs::create_dir_all(d).map_err(|e| format!("prepare temporary environment: {e}"))?;
        use std::os::unix::fs::PermissionsExt;
        let _ = std::fs::set_permissions(d, std::fs::Permissions::from_mode(0o700));
    }

    // One pipe shared by stdout and stderr keeps output ordering and caps memory.
    let mut fds = [0i32; 2];
    #[cfg(target_os = "linux")]
    let rc = unsafe { libc::pipe2(fds.as_mut_ptr(), libc::O_CLOEXEC) };
    #[cfg(not(target_os = "linux"))]
    let rc = {
        // macOS (and other Unixes) lack pipe2; create a pipe and set
        // close-on-exec on both ends so descendants cannot inherit them.
        let rc = unsafe { libc::pipe(fds.as_mut_ptr()) };
        if rc == 0 {
            for fd in fds {
                if unsafe { libc::fcntl(fd, libc::F_SETFD, libc::FD_CLOEXEC) } != 0 {
                    let err = io::Error::last_os_error();
                    unsafe {
                        libc::close(fds[0]);
                        libc::close(fds[1]);
                    }
                    return Err(format!("set close-on-exec on output pipe: {err}"));
                }
            }
        }
        rc
    };
    if rc != 0 {
        return Err(format!(
            "create output pipe: {}",
            io::Error::last_os_error()
        ));
    }
    let read_fd = unsafe { OwnedFd::from_raw_fd(fds[0]) };
    let write_fd = unsafe { OwnedFd::from_raw_fd(fds[1]) };
    let write_file = std::fs::File::from(write_fd);
    let write_clone = write_file
        .try_clone()
        .map_err(|e| format!("duplicate output pipe: {e}"))?;

    let mut command = Command::new(&args.program);
    command
        .args(&args.args)
        .current_dir(workspace)
        .env_clear()
        .env("PATH", std::env::var("PATH").unwrap_or_default())
        .env("LANG", "C.UTF-8")
        .env("TZ", "UTC")
        .env("HOME", &home)
        .env("TMPDIR", &tmp_dir)
        .env("GOCACHE", &go_cache)
        .env("GOPATH", &go_path)
        .stdin(Stdio::null())
        .stdout(Stdio::from(write_file))
        .stderr(Stdio::from(write_clone))
        .kill_on_drop(false);
    unsafe {
        command.as_std_mut().pre_exec(|| {
            if libc::setpgid(0, 0) != 0 {
                return Err(io::Error::last_os_error());
            }
            Ok(())
        });
    }

    let mut child = match command.spawn() {
        Ok(c) => c,
        Err(e) => return Err(format!("start program {:?}: {e}", args.program)),
    };
    // Stdio handles are moved into the child during spawn; drop the Command
    // so the parent does not retain a copy of the pipe's write end.
    drop(command);
    let pid = child.id().unwrap_or(0) as i32;

    let mut read_file = tokio::fs::File::from_std(std::fs::File::from(read_fd));
    let buffer = Arc::new(Mutex::new((Vec::<u8>::new(), false)));
    let buf_clone = buffer.clone();
    let reader = tokio::spawn(async move {
        let mut chunk = [0u8; 8192];
        loop {
            match read_file.read(&mut chunk).await {
                Ok(0) => break,
                Ok(n) => {
                    let mut guard = buf_clone.lock().unwrap_or_else(|e| e.into_inner());
                    let (bytes, truncated) = &mut *guard;
                    let remaining = max_output.saturating_sub(bytes.len());
                    if remaining == 0 {
                        *truncated = true;
                    } else if n <= remaining {
                        bytes.extend_from_slice(&chunk[..n]);
                    } else {
                        bytes.extend_from_slice(&chunk[..remaining]);
                        *truncated = true;
                    }
                }
                Err(_) => break,
            }
        }
    });

    enum WaitOutcome {
        Status(std::process::ExitStatus),
        Timeout,
        Canceled,
        Error(io::Error),
    }

    let wait_result: Result<Result<std::process::ExitStatus, io::Error>, &'static str> = tokio::select! {
        biased;
        _ = cancel.cancelled() => Ok(Err(io::Error::new(io::ErrorKind::Interrupted, "canceled"))),
        res = tokio::time::timeout(timeout, child.wait()) => match res {
            Ok(r) => Ok(r),
            Err(_) => Err("timeout"),
        },
    };

    // Always terminate the whole process group after the main process exits,
    // times out, or is canceled, so descendants cannot linger or hold the pipe.
    if pid > 0 {
        unsafe {
            libc::kill(-pid, libc::SIGKILL);
        }
    }
    let outcome = match wait_result {
        Ok(Ok(status)) => WaitOutcome::Status(status),
        Ok(Err(e)) if e.kind() == io::ErrorKind::Interrupted => {
            let _ = child.kill().await;
            WaitOutcome::Canceled
        }
        Ok(Err(e)) => {
            let _ = child.wait().await;
            WaitOutcome::Error(e)
        }
        Err("timeout") => {
            let _ = child.wait().await;
            WaitOutcome::Timeout
        }
        Err(_) => {
            let _ = child.wait().await;
            WaitOutcome::Error(io::Error::other("command wait failed"))
        }
    };
    let _ = tokio::time::timeout(Duration::from_secs(2), reader).await;

    let (bytes, truncated) = {
        let guard = buffer.lock().unwrap_or_else(|e| e.into_inner());
        guard.clone()
    };
    let mut output = String::from_utf8_lossy(&bytes).to_string();
    if truncated {
        output.push_str("\n…[output truncated]");
    }

    match outcome {
        WaitOutcome::Timeout => {
            let prefix = format!(
                "program {:?} timed out after {}s",
                args.program,
                timeout.as_secs()
            );
            if output.is_empty() {
                Err(prefix)
            } else {
                Err(format!("{prefix}; output:\n{output}"))
            }
        }
        WaitOutcome::Canceled => Err(format!("program {:?} canceled", args.program)),
        WaitOutcome::Status(status) if status.success() => {
            let summary = format!("{} exited 0 ({} bytes)", args.program, output.len());
            Ok(ExecResult { output, summary })
        }
        WaitOutcome::Status(status) => {
            let prefix = format!("program {:?} failed (exit status: {status})", args.program);
            if output.is_empty() {
                Err(prefix)
            } else {
                Err(format!("{prefix}; output:\n{output}"))
            }
        }
        WaitOutcome::Error(e) => Err(format!("program {:?} failed: {e}", args.program)),
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    use std::time::Instant;

    fn allow(programs: &[&str]) -> HashSet<String> {
        programs.iter().map(|s| s.to_string()).collect()
    }

    #[tokio::test]
    async fn runs_allowlisted_program_in_isolated_env_and_workspace() {
        let ws = tempfile::tempdir().unwrap();
        let cancel = CancellationToken::new();
        let script = r#"printf '%s|%s|%s|%s|%s|%s|%s|%s' "$(pwd)" "$LANG" "$TZ" "$LEAK" "$HOME" "$TMPDIR" "$GOCACHE" "$GOPATH""#;
        let res = exec(
            &json!({"program": "sh", "args": ["-c", script]}),
            ws.path(),
            &allow(&["sh"]),
            Duration::from_secs(3),
            64 * 1024,
            &cancel,
        )
        .await
        .unwrap();
        let parts: Vec<&str> = res.output.split('|').collect();
        assert_eq!(parts.len(), 8, "{}", res.output);
        assert_eq!(
            std::fs::canonicalize(parts[0]).unwrap(),
            std::fs::canonicalize(ws.path()).unwrap()
        );
        assert_eq!(parts[1], "C.UTF-8");
        assert_eq!(parts[2], "UTC");
        assert_eq!(parts[3], "");
        assert_ne!(parts[4], std::env::var("HOME").unwrap_or_default());
        assert!(parts[4].ends_with("/home"));
        assert!(parts[5].ends_with("/tmp"));
        assert!(parts[6].ends_with("/gocache"));
        assert!(parts[7].ends_with("/gopath"));
        assert!(res.summary.contains("exited 0 ("));
    }

    #[tokio::test]
    async fn rejects_unlisted_programs_and_bad_arguments() {
        let ws = tempfile::tempdir().unwrap();
        let cancel = CancellationToken::new();
        let allow_sh = allow(&["sh"]);
        let cases = [
            (json!({"program": "echo", "args": ["hi"]}), "not allowed"),
            (json!({"program": "../sh"}), "path separators"),
            (json!({"program": "/bin/sh"}), "path separators"),
            (json!({"program": ""}), "program is required"),
            (json!({"program": "sh", "args": ["a\u{0}b"]}), "NUL"),
            (json!({"program": "sh", "args": null}), "must not be null"),
            (json!({"program": "sh", "extra": 1}), "invalid arguments"),
            (json!({"program": "sh", "args": "x"}), "invalid arguments"),
            (json!("sh"), "invalid arguments"),
        ];
        for (args, want) in cases {
            let err = exec(
                &args,
                ws.path(),
                &allow_sh,
                Duration::from_secs(1),
                1024,
                &cancel,
            )
            .await
            .unwrap_err();
            assert!(err.contains(want), "args {args}: {err}");
        }
    }

    #[tokio::test]
    async fn truncates_output_and_reports_exit_failures() {
        let ws = tempfile::tempdir().unwrap();
        let cancel = CancellationToken::new();
        let res = exec(
            &json!({"program": "sh", "args": ["-c", "printf 1234567890"]}),
            ws.path(),
            &allow(&["sh"]),
            Duration::from_secs(2),
            4,
            &cancel,
        )
        .await
        .unwrap();
        assert_eq!(res.output, "1234\n…[output truncated]");

        let err = exec(
            &json!({"program": "sh", "args": ["-c", "echo oops; exit 3"]}),
            ws.path(),
            &allow(&["sh"]),
            Duration::from_secs(2),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("failed"), "{err}");
        assert!(err.contains("oops"), "{err}");
    }

    #[tokio::test]
    async fn timeout_and_cancel_kill_process_group() {
        let ws = tempfile::tempdir().unwrap();
        let cancel = CancellationToken::new();
        let started = Instant::now();
        let err = exec(
            &json!({"program": "sh", "args": ["-c", "sleep 30 & wait"]}),
            ws.path(),
            &allow(&["sh"]),
            Duration::from_millis(150),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("timed out after"), "{err}");
        assert!(started.elapsed() < Duration::from_secs(3));

        let cancel = CancellationToken::new();
        let token = cancel.clone();
        tokio::spawn(async move {
            tokio::time::sleep(Duration::from_millis(80)).await;
            token.cancel();
        });
        let started = Instant::now();
        let err = exec(
            &json!({"program": "sh", "args": ["-c", "sleep 30 & wait"]}),
            ws.path(),
            &allow(&["sh"]),
            Duration::from_secs(10),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("canceled"), "{err}");
        assert!(started.elapsed() < Duration::from_secs(3));
    }
}
