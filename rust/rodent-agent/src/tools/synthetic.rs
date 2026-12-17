use serde_json::Value;

use super::ExecResult;

pub fn exec(reply: &str, name: &str, service: &str, payload: &str) -> ExecResult {
    let args = payload;
    let output = if reply.is_empty() {
        format!("synthetic reply from {service}: {payload}")
    } else {
        reply
            .replace("{input}", payload)
            .replace("{service}", service)
            .replace("{name}", name)
    };
    let summary = format!("synthetic reply ({} bytes)", output.len());
    let _ = args;
    ExecResult { output, summary }
}

#[allow(dead_code)]
pub fn payload_from_args(args: &Value) -> String {
    serde_json::to_string(args).unwrap_or_else(|_| "{}".into())
}
