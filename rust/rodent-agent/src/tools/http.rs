use std::net::{IpAddr, Ipv4Addr, Ipv6Addr, SocketAddr};
use std::time::Duration;

use futures_util::StreamExt;
use reqwest::header::{ACCEPT, CONTENT_TYPE, LOCATION, USER_AGENT};
use reqwest::{Client, Method, StatusCode};
use serde::Deserialize;
use serde_json::Value;
use tokio_util::sync::CancellationToken;
use url::Url;

use super::{ExecResult, decode_args};

const MAX_REDIRECTS: usize = 3;

#[derive(Debug, Clone)]
pub struct HostRule {
    exact: Option<String>,
    wildcard_suffix: Option<String>,
    port: Option<String>,
}

impl HostRule {
    pub fn parse_list(entries: &[String]) -> Result<Vec<HostRule>, String> {
        entries.iter().map(|e| Self::parse(e)).collect()
    }

    pub fn parse(raw: &str) -> Result<Self, String> {
        let raw = raw.trim();
        if raw.is_empty() {
            return Err("host must not be empty".into());
        }
        if raw.chars().any(|c| c.is_whitespace()) {
            return Err("host must not contain whitespace".into());
        }
        if raw.contains("://")
            || raw.contains('/')
            || raw.contains('?')
            || raw.contains('#')
            || raw.contains('@')
        {
            return Err("expected a hostname (optionally with port), not a URL".into());
        }
        let (host, port) = split_host_port_rule(raw)?;
        let host = host.to_lowercase();
        if host.is_empty() {
            return Err("host must not be empty".into());
        }
        if let Some(domain) = host.strip_prefix("*.") {
            if domain.is_empty() {
                return Err("wildcard host must include a domain".into());
            }
            if domain.contains('*')
                || domain.contains('[')
                || domain.contains(']')
                || domain.contains('/')
                || domain.contains(':')
            {
                return Err(format!("invalid wildcard host {raw:?}"));
            }
            return Ok(Self {
                exact: None,
                wildcard_suffix: Some(format!(".{domain}")),
                port,
            });
        }
        if host.contains('*') || host.contains('[') || host.contains(']') {
            return Err(format!("invalid host {host:?}"));
        }
        Ok(Self {
            exact: Some(host),
            wildcard_suffix: None,
            port,
        })
    }

    pub fn matches(&self, host: &str, port: &str) -> bool {
        if let Some(required) = &self.port
            && required != port
        {
            return false;
        }
        if let Some(exact) = &self.exact {
            return host == exact;
        }
        if let Some(suffix) = &self.wildcard_suffix {
            return host.len() > suffix.len() && host.ends_with(suffix);
        }
        false
    }
}

fn validate_port(port: &str) -> Result<(), String> {
    let n: u32 = port.parse().map_err(|_| format!("invalid port {port:?}"))?;
    if !(1..=65535).contains(&n) {
        return Err(format!("invalid port {port:?}"));
    }
    Ok(())
}

fn split_host_port_rule(raw: &str) -> Result<(String, Option<String>), String> {
    if raw.starts_with('[') {
        if let Some(rest) = raw.strip_prefix('[')
            && let Some((h, _)) = rest.split_once(']')
        {
            if h.parse::<Ipv6Addr>().is_err() {
                return Err(format!("invalid IPv6 host {raw:?}"));
            }
            if let Some(port) = raw.strip_prefix(&format!("[{h}]:")) {
                validate_port(port)?;
                return Ok((h.to_string(), Some(port.to_string())));
            }
            if raw == format!("[{h}]") {
                return Ok((h.to_string(), None));
            }
        }
        // net.SplitHostPort-style [ipv6]:port is handled above.
        return Err(format!("invalid host {raw:?}"));
    }
    let colons = raw.matches(':').count();
    match colons {
        0 => Ok((raw.to_string(), None)),
        1 => {
            let (h, p) = raw
                .split_once(':')
                .ok_or_else(|| format!("invalid host {raw:?}"))?;
            if h.is_empty() {
                return Err(format!("invalid host {raw:?}: missing hostname"));
            }
            validate_port(p)?;
            Ok((h.to_string(), Some(p.to_string())))
        }
        _ => {
            if raw.parse::<Ipv6Addr>().is_ok() {
                Ok((raw.to_string(), None))
            } else {
                Err(format!("invalid host {raw:?}"))
            }
        }
    }
}

#[derive(Deserialize)]
#[serde(deny_unknown_fields)]
struct FetchArgs {
    url: String,
    #[serde(default)]
    method: Option<String>,
    #[serde(default)]
    body: Option<String>,
}

pub fn is_public_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => is_public_ipv4(v4),
        IpAddr::V6(v6) => is_public_ipv6(v6),
    }
}

fn is_public_ipv4(ip: Ipv4Addr) -> bool {
    let o = ip.octets();
    !(o[0] == 0
        || o[0] == 10
        || (o[0] == 100 && (64..=127).contains(&o[1]))
        || o[0] == 127
        || (o[0] == 169 && o[1] == 254)
        || (o[0] == 172 && (16..=31).contains(&o[1]))
        || (o[0] == 192 && o[1] == 168)
        || (o[0] == 192 && o[1] == 0 && o[2] == 0)
        || (o[0] == 192 && o[1] == 0 && o[2] == 2)
        || (o[0] == 192 && o[1] == 88 && o[2] == 99)
        || (o[0] == 198 && (o[1] == 18 || o[1] == 19))
        || (o[0] == 198 && o[1] == 51 && o[2] == 100)
        || (o[0] == 203 && o[1] == 0 && o[2] == 113)
        || o[0] >= 224)
}

fn is_public_ipv6(ip: Ipv6Addr) -> bool {
    if let Some(v4) = ip.to_ipv4_mapped() {
        return is_public_ipv4(v4);
    }
    let seg = ip.segments();
    // Only global unicast IPv6 space (2000::/3) can be public. This excludes
    // ULA, link-local, loopback, NAT64, IPv4-compatible, and other special
    // purpose prefixes.
    if seg[0] & 0xe000 != 0x2000 {
        return false;
    }
    // 2001:db8::/32 documentation range.
    if seg[0] == 0x2001 && seg[1] == 0x0db8 {
        return false;
    }
    // 2001:2::/48 benchmarking range.
    if seg[0] == 0x2001 && seg[1] == 0x0002 && seg[2] == 0 {
        return false;
    }
    // 2002::/16 6to4 embeds an IPv4 address in bytes 2..5.
    if seg[0] == 0x2002 {
        let v4 = Ipv4Addr::new(
            (seg[1] >> 8) as u8,
            seg[1] as u8,
            (seg[2] >> 8) as u8,
            seg[2] as u8,
        );
        return is_public_ipv4(v4);
    }
    // 2001:0000::/32 Teredo embeds the server IPv4 (segments 2..3) and an
    // obfuscated client IPv4 (last two segments).
    if seg[0] == 0x2001 && seg[1] == 0x0000 {
        let server = Ipv4Addr::new(
            (seg[2] >> 8) as u8,
            seg[2] as u8,
            (seg[3] >> 8) as u8,
            seg[3] as u8,
        );
        let client_bits = (((!seg[6]) as u32) << 16) | ((!seg[7]) as u32);
        let client = Ipv4Addr::from(client_bits);
        return is_public_ipv4(server) && is_public_ipv4(client);
    }
    true
}

fn effective_port(u: &Url) -> String {
    match u.port() {
        Some(p) => p.to_string(),
        None if u.scheme() == "https" => "443".into(),
        None => "80".into(),
    }
}

fn host_allowed(host: &str, port: &str, rules: &[HostRule]) -> bool {
    let host = host.to_lowercase();
    rules.iter().any(|r| r.matches(&host, port))
}

#[derive(Debug)]
struct ValidatedTarget {
    url: Url,
    host: String,
    addrs: Vec<SocketAddr>,
}

async fn resolve_ips(host: &str, port: &str) -> Result<Vec<IpAddr>, String> {
    if let Ok(ip) = host.parse::<IpAddr>() {
        return Ok(vec![ip]);
    }
    let addrs = tokio::net::lookup_host((host, port.parse::<u16>().unwrap_or(80)))
        .await
        .map_err(|e| format!("resolve host {host:?}: {e}"))?;
    let ips: Vec<IpAddr> = addrs.map(|a| a.ip()).collect();
    if ips.is_empty() {
        return Err(format!("resolve host {host:?}: no addresses returned"));
    }
    Ok(ips)
}

async fn validate_url(
    url: &Url,
    rules: &[HostRule],
    allow_private: bool,
) -> Result<ValidatedTarget, String> {
    if !url.username().is_empty() || url.password().is_some() {
        return Err("url must not include userinfo".into());
    }
    let scheme = url.scheme().to_lowercase();
    if scheme != "http" && scheme != "https" {
        return Err(format!(
            "unsupported URL scheme {:?} (only http and https are allowed)",
            url.scheme()
        ));
    }
    let host = match url.host() {
        Some(url::Host::Domain(domain)) => domain.to_string(),
        Some(url::Host::Ipv4(ip)) => ip.to_string(),
        Some(url::Host::Ipv6(ip)) => ip.to_string(),
        None => return Err("url must include a host".into()),
    };
    if host.chars().any(|c| c.is_whitespace() || c == '\0') {
        return Err("url host contains invalid characters".into());
    }
    let port = effective_port(url);
    if !host_allowed(&host, &port, rules) {
        return Err(format!("host {host:?} port {port} is not in allowed_hosts"));
    }
    let ips = resolve_ips(&host, &port).await?;
    if !allow_private {
        for ip in &ips {
            if !is_public_ip(*ip) {
                return Err(format!("host {host:?} resolved to non-public address {ip}"));
            }
        }
    }
    let addrs: Vec<SocketAddr> = ips
        .into_iter()
        .map(|ip| SocketAddr::new(ip, port.parse::<u16>().unwrap_or(80)))
        .collect();
    if addrs.is_empty() {
        return Err(format!("resolve host {host:?}: no usable addresses"));
    }
    Ok(ValidatedTarget {
        url: url.clone(),
        host,
        addrs,
    })
}

async fn build_client(target: &ValidatedTarget, timeout: Duration) -> Result<Client, String> {
    let mut builder = Client::builder()
        .connect_timeout(Duration::from_secs(10))
        .timeout(timeout)
        .redirect(reqwest::redirect::Policy::none())
        .no_proxy();
    if target.host.parse::<IpAddr>().is_err() {
        builder = builder.resolve_to_addrs(&target.host, &target.addrs);
    }
    builder
        .build()
        .map_err(|e| format!("build HTTP client: {e}"))
}

fn fetch_error(
    err: &(dyn std::error::Error + 'static),
    timeout: Duration,
    cancel: &CancellationToken,
) -> String {
    if cancel.is_cancelled() {
        return "http fetch canceled".into();
    }
    if let Some(req) = err.downcast_ref::<reqwest::Error>()
        && req.is_timeout()
    {
        return format!("http fetch timed out after {}s: {req}", timeout.as_secs());
    }
    format!("http fetch: {err}")
}

pub async fn exec(
    args: &Value,
    rules: &[HostRule],
    allow_private: bool,
    timeout: Duration,
    max_output: usize,
    cancel: &CancellationToken,
) -> Result<ExecResult, String> {
    let args: FetchArgs = decode_args(args)?;
    if args.url.is_empty() {
        return Err("url is required".into());
    }
    if args.url.chars().any(|c| (c as u32) < 0x20 || c == '\u{7f}') {
        return Err("url contains control characters".into());
    }
    let method_raw = args.method.unwrap_or_else(|| "GET".into());
    if method_raw != "GET" && method_raw != "POST" {
        return Err(format!(
            "unsupported method {method_raw:?} (only GET and POST are allowed)"
        ));
    }
    let mut method = if method_raw == "POST" {
        Method::POST
    } else {
        Method::GET
    };
    let mut body = args.body.unwrap_or_default();
    let mut current = Url::parse(&args.url).map_err(|e| format!("invalid url: {e}"))?;
    let started = std::time::Instant::now();

    let mut redirects = 0usize;
    loop {
        let target = validate_url(&current, rules, allow_private)
            .await
            .map_err(|e| {
                if redirects == 0 {
                    format!("url not allowed: {e}")
                } else {
                    format!("redirect target not allowed: {e}")
                }
            })?;
        let remaining = timeout
            .checked_sub(started.elapsed())
            .unwrap_or(Duration::from_millis(1));
        if remaining.is_zero() {
            return Err(format!("http fetch timed out after {}s", timeout.as_secs()));
        }
        let client = build_client(&target, remaining).await?;
        let mut req = client
            .request(method.clone(), target.url.clone())
            .header(USER_AGENT, "rodent-harness-tool/0.1")
            .header(ACCEPT, "*/*");
        if method == Method::POST && !body.is_empty() {
            req = req.header(CONTENT_TYPE, "text/plain").body(body.clone());
        }
        let response = tokio::select! {
            biased;
            _ = cancel.cancelled() => return Err("http fetch canceled".into()),
            res = req.send() => res.map_err(|e| fetch_error(&e, timeout, cancel))?,
        };
        let status = response.status();
        if status.is_redirection()
            && let Some(loc) = response
                .headers()
                .get(LOCATION)
                .and_then(|v| v.to_str().ok())
        {
            if redirects >= MAX_REDIRECTS {
                return Err(format!("too many redirects (max {MAX_REDIRECTS})"));
            }
            redirects += 1;
            let next = target
                .url
                .join(loc)
                .map_err(|e| format!("resolve redirect location: {e}"))?;
            if status == StatusCode::SEE_OTHER
                || ((status == StatusCode::MOVED_PERMANENTLY || status == StatusCode::FOUND)
                    && method == Method::POST)
            {
                method = Method::GET;
                body.clear();
            }
            current = next;
            continue;
        }
        let content_type = response
            .headers()
            .get(CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("")
            .to_string();
        let mut data = Vec::new();
        let mut truncated = false;
        let mut stream = response.bytes_stream();
        while let Some(chunk) = tokio::select! {
            biased;
            _ = cancel.cancelled() => return Err("http fetch canceled".into()),
            item = stream.next() => item,
        } {
            let chunk = chunk.map_err(|e| fetch_error(&e, timeout, cancel))?;
            let remaining = max_output.saturating_sub(data.len());
            if remaining == 0 {
                truncated = true;
                break;
            }
            if chunk.len() <= remaining {
                data.extend_from_slice(&chunk);
            } else {
                data.extend_from_slice(&chunk[..remaining]);
                truncated = true;
                break;
            }
        }
        let body_text = String::from_utf8_lossy(&data);
        let status_text = format!(
            "{} {}",
            status.as_u16(),
            status.canonical_reason().unwrap_or("")
        );
        let mut output = format!(
            "HTTP {}\nContent-Type: {}\n\n{}",
            status_text.trim(),
            content_type,
            body_text
        );
        if truncated {
            output.push_str("\n…[response truncated]");
        }
        let final_url = target.url.to_string();
        let summary = format!(
            "fetched {final_url} -> HTTP {} ({} bytes)",
            status.as_u16(),
            output.len()
        );
        return Ok(ExecResult { output, summary });
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use serde_json::json;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    async fn read_http_request(stream: &mut tokio::net::TcpStream) -> String {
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

    async fn spawn_http(responses: Vec<String>) -> (String, tokio::task::JoinHandle<()>) {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let handle = tokio::spawn(async move {
            for response in responses {
                let (mut stream, _) = listener.accept().await.unwrap();
                let _request = read_http_request(&mut stream).await;
                let _ = stream.write_all(response.as_bytes()).await;
                let _ = stream.shutdown().await;
            }
        });
        (format!("http://127.0.0.1:{}", addr.port()), handle)
    }

    fn http_response(status: &str, headers: &str, body: &str) -> String {
        format!(
            "HTTP/1.1 {status}\r\nContent-Length: {}\r\nConnection: close\r\n{headers}\r\n{body}",
            body.len()
        )
    }

    #[test]
    fn parses_host_rules() {
        let rule = HostRule::parse("Example.COM").unwrap();
        assert!(rule.matches("example.com", "80"));
        assert!(rule.matches("example.com", "443"));
        assert!(!rule.matches("www.example.com", "80"));

        let rule = HostRule::parse("*.example.com").unwrap();
        assert!(rule.matches("api.example.com", "443"));
        assert!(!rule.matches("example.com", "443"));
        assert!(!rule.matches(".example.com", "443"));

        let rule = HostRule::parse("api.example.com:8443").unwrap();
        assert!(rule.matches("api.example.com", "8443"));
        assert!(!rule.matches("api.example.com", "443"));

        let rule = HostRule::parse("[::1]:8080").unwrap();
        assert!(rule.matches("::1", "8080"));
        let rule = HostRule::parse("::1").unwrap();
        assert!(rule.matches("::1", "80"));

        for bad in [
            "",
            " ",
            "http://example.com",
            "example.com/path",
            "user@example.com",
            "*.example.com:99999",
            "*.example.com:0",
            "**.example.com",
            "[::1]:abc",
            "[not-ipv6]",
            "host:22:33",
        ] {
            assert!(HostRule::parse(bad).is_err(), "expected error for {bad:?}");
        }
    }

    #[test]
    fn public_ip_classification_matches_ssrf_policy() {
        for ip in [
            "127.0.0.1",
            "10.0.0.1",
            "172.16.0.1",
            "192.168.1.1",
            "169.254.1.1",
            "100.64.0.1",
            "0.0.0.0",
            "224.0.0.1",
            "192.0.2.1",
            "198.18.0.1",
            "203.0.113.1",
        ] {
            assert!(
                !is_public_ip(ip.parse().unwrap()),
                "{ip} should be non-public"
            );
        }
        for ip in ["8.8.8.8", "1.1.1.1", "93.184.216.34"] {
            assert!(is_public_ip(ip.parse().unwrap()), "{ip} should be public");
        }
        for ip in [
            "::1",
            "::",
            "fc00::1",
            "fd12::1",
            "fe80::1",
            "ff02::1",
            "::ffff:127.0.0.1",
            "::ffff:10.0.0.1",
            "64:ff9b::7f00:1",
            "2001:db8::1",
            "2001:2::1",
            "2001::1",
            "fec0::1",
        ] {
            assert!(
                !is_public_ip(ip.parse().unwrap()),
                "{ip} should be non-public"
            );
        }
        for ip in [
            "2606:2800:220:1:248:1893:25c8:1946",
            "2001:4860:4860::8888",
            "::ffff:8.8.8.8",
        ] {
            assert!(is_public_ip(ip.parse().unwrap()), "{ip} should be public");
        }
    }

    #[tokio::test]
    async fn rejects_private_targets_and_disallowed_hosts_before_connect() {
        let (base, _handle) = spawn_http(vec![]).await;
        let port = base.rsplit(':').next().unwrap();
        let rules = vec![HostRule::parse(&format!("127.0.0.1:{port}")).unwrap()];
        let cancel = CancellationToken::new();
        let err = exec(
            &json!({"url": format!("{base}/"), "method": "GET"}),
            &rules,
            false,
            Duration::from_secs(2),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(
            err.contains("not allowed") && err.contains("non-public"),
            "{err}"
        );

        let err = exec(
            &json!({"url": format!("{base}/")}),
            &[],
            true,
            Duration::from_secs(2),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("not in allowed_hosts"), "{err}");

        let err = exec(
            &json!({"url": "file:///etc/passwd"}),
            &[],
            true,
            Duration::from_secs(2),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("unsupported URL scheme"), "{err}");

        let err = exec(
            &json!({"url": format!("http://user:pass@{base}/")}),
            &rules,
            true,
            Duration::from_secs(2),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("userinfo"), "{err}");
    }

    #[tokio::test]
    async fn fetches_post_and_truncates_output() {
        let body = "hello from local server";
        let response = http_response("200 OK", "Content-Type: text/plain\r\n", body);
        let (base, handle) = spawn_http(vec![response]).await;
        let rules = vec![HostRule::parse("127.0.0.1").unwrap()];
        let cancel = CancellationToken::new();
        let res = exec(
            &json!({"url": format!("{base}/path?q=1"), "method": "POST", "body": "payload"}),
            &rules,
            true,
            Duration::from_secs(2),
            8,
            &cancel,
        )
        .await
        .unwrap();
        handle.await.unwrap();
        assert!(
            res.output
                .starts_with("HTTP 200 OK\nContent-Type: text/plain\n\n")
        );
        assert!(res.output.contains("hello fr"));
        assert!(res.output.contains("…[response truncated]"));
        assert!(!res.output.contains("local server"));
        assert!(res.summary.starts_with("fetched http://127.0.0.1:"));
        assert!(res.summary.contains("-> HTTP 200"));

        let err = exec(
            &json!({"url": format!("{base}/"), "method": "PUT"}),
            &rules,
            true,
            Duration::from_secs(2),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("unsupported method"));
    }

    #[tokio::test]
    async fn follows_allowed_redirects_and_blocks_escape_redirects() {
        let target_resp = http_response("200 OK", "Content-Type: text/plain\r\n", "final");
        let (target, target_handle) = spawn_http(vec![target_resp]).await;
        let redirect = |loc: &str| http_response("302 Found", &format!("Location: {loc}\r\n"), "");
        let (source, source_handle) = spawn_http(vec![
            redirect(&format!("{target}/next")),
            redirect("http://127.0.0.1:1/blocked"),
        ])
        .await;
        let rules = vec![HostRule::parse("127.0.0.1").unwrap()];
        let cancel = CancellationToken::new();
        let res = exec(
            &json!({"url": format!("{source}/start")}),
            &rules,
            true,
            Duration::from_secs(3),
            1024,
            &cancel,
        )
        .await
        .unwrap();
        assert!(res.output.contains("final"));
        assert!(res.summary.contains(&target));

        // The redirect target is outside the allowed host list.
        let err = exec(
            &json!({"url": format!("{source}/start")}),
            &[
                HostRule::parse(&format!("127.0.0.1:{}", source.rsplit(':').next().unwrap()))
                    .unwrap(),
            ],
            true,
            Duration::from_secs(3),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("redirect target not allowed"), "{err}");
        source_handle.await.unwrap();
        target_handle.await.unwrap();
    }

    #[tokio::test]
    async fn canceled_fetch_stops() {
        let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let (mut stream, _) = listener.accept().await.unwrap();
            let _ = read_http_request(&mut stream).await;
            tokio::time::sleep(Duration::from_secs(30)).await;
        });
        let cancel = CancellationToken::new();
        let token = cancel.clone();
        tokio::spawn(async move {
            tokio::time::sleep(Duration::from_millis(80)).await;
            token.cancel();
        });
        let rules = vec![HostRule::parse("127.0.0.1").unwrap()];
        let err = exec(
            &json!({"url": format!("http://{addr}/")}),
            &rules,
            true,
            Duration::from_secs(10),
            1024,
            &cancel,
        )
        .await
        .unwrap_err();
        assert!(err.contains("canceled"), "{err}");
        server.abort();
    }

    #[tokio::test]
    async fn validates_ipv6_literal_hosts_without_brackets() {
        let url = Url::parse("http://[::1]:8080/status").unwrap();
        let rules = vec![HostRule::parse("[::1]:8080").unwrap()];
        let target = validate_url(&url, &rules, true).await.unwrap();
        assert_eq!(target.host, "::1");
        assert_eq!(
            target.addrs,
            vec![SocketAddr::new("::1".parse().unwrap(), 8080)]
        );
        let err = validate_url(&url, &rules, false).await.unwrap_err();
        assert!(err.contains("non-public"), "{err}");
    }
}
