package toolkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type hostRule struct {
	exact          string
	wildcardSuffix string
	port           string // optional exact port; empty matches any port
}

func (r hostRule) matches(host, port string) bool {
	if r.port != "" && r.port != port {
		return false
	}
	if r.exact != "" {
		return host == r.exact
	}
	return r.wildcardSuffix != "" &&
		len(host) > len(r.wildcardSuffix) &&
		strings.HasSuffix(host, r.wildcardSuffix)
}

func normalizeAllowedHosts(entries []string) ([]hostRule, error) {
	rules := make([]hostRule, 0, len(entries))
	for _, raw := range entries {
		rule, err := parseHostRule(raw)
		if err != nil {
			return nil, fmt.Errorf("entry %q: %w", raw, err)
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func parseHostRule(entry string) (hostRule, error) {
	raw := strings.TrimSpace(entry)
	if raw == "" {
		return hostRule{}, errors.New("host must not be empty")
	}
	if strings.ContainsAny(raw, " \t\r\n") {
		return hostRule{}, errors.New("host must not contain whitespace")
	}
	if strings.Contains(raw, "://") || strings.ContainsAny(raw, "/?#@") {
		return hostRule{}, errors.New("expected a hostname (optionally with port), not a URL")
	}
	host, port, err := splitHostPortRule(raw)
	if err != nil {
		return hostRule{}, err
	}
	host = strings.ToLower(host)
	if host == "" {
		return hostRule{}, errors.New("host must not be empty")
	}
	if strings.HasPrefix(host, "*.") {
		domain := strings.TrimPrefix(host, "*.")
		if domain == "" {
			return hostRule{}, errors.New("wildcard host must include a domain")
		}
		if strings.ContainsAny(domain, "*[]/:") {
			return hostRule{}, fmt.Errorf("invalid wildcard host %q", entry)
		}
		return hostRule{wildcardSuffix: "." + domain, port: port}, nil
	}
	if strings.ContainsAny(host, "*[]") {
		return hostRule{}, fmt.Errorf("invalid host %q", host)
	}
	return hostRule{exact: host, port: port}, nil
}

// splitHostPortRule parses host, [ipv6]:port, host:port, or a bare IPv6
// literal. The returned port is empty when the entry does not restrict one.
func splitHostPortRule(raw string) (host, port string, err error) {
	if strings.HasPrefix(raw, "[") {
		if strings.HasSuffix(raw, "]") {
			h := raw[1 : len(raw)-1]
			if net.ParseIP(h) == nil {
				return "", "", fmt.Errorf("invalid IPv6 host %q", raw)
			}
			return h, "", nil
		}
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", fmt.Errorf("invalid host %q: %w", raw, err)
		}
		if net.ParseIP(h) == nil {
			return "", "", fmt.Errorf("invalid IPv6 host %q", raw)
		}
		if err := validatePort(p); err != nil {
			return "", "", fmt.Errorf("invalid host %q: %w", raw, err)
		}
		return h, p, nil
	}

	switch strings.Count(raw, ":") {
	case 0:
		return raw, "", nil
	case 1:
		h, p, err := net.SplitHostPort(raw)
		if err != nil {
			return "", "", fmt.Errorf("invalid host %q: %w", raw, err)
		}
		if h == "" {
			return "", "", fmt.Errorf("invalid host %q: missing hostname", raw)
		}
		if err := validatePort(p); err != nil {
			return "", "", fmt.Errorf("invalid host %q: %w", raw, err)
		}
		return h, p, nil
	default:
		if net.ParseIP(raw) == nil {
			return "", "", fmt.Errorf("invalid host %q", raw)
		}
		return raw, "", nil
	}
}

func validatePort(port string) error {
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return fmt.Errorf("invalid port %q", port)
	}
	return nil
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func (t *Tool) hostAllowed(host, port string) bool {
	h := strings.ToLower(host)
	for _, rule := range t.allowedHosts {
		if rule.matches(h, port) {
			return true
		}
	}
	return false
}

func (t *Tool) execHTTPFetch(ctx context.Context, call Call) (Result, error) {
	var args struct {
		URL    string `json:"url"`
		Method string `json:"method"`
		Body   string `json:"body"`
	}
	if err := decodeArgs(call.Args, &args); err != nil {
		return Result{}, err
	}
	if args.URL == "" {
		return Result{}, errors.New("url is required")
	}
	for i := 0; i < len(args.URL); i++ {
		if args.URL[i] < 0x20 || args.URL[i] == 0x7f {
			return Result{}, errors.New("url contains control characters")
		}
	}

	method := args.Method
	if method == "" {
		method = http.MethodGet
	}
	if method != http.MethodGet && method != http.MethodPost {
		return Result{}, fmt.Errorf("unsupported method %q (only GET and POST are allowed)", method)
	}

	u, err := url.Parse(args.URL)
	if err != nil {
		return Result{}, fmt.Errorf("invalid url: %w", err)
	}

	runCtx, cancel := context.WithTimeout(ctx, t.timeout)
	defer cancel()

	if err := t.validateURLForFetch(runCtx, u); err != nil {
		return Result{}, fmt.Errorf("url not allowed: %w", err)
	}

	transport := &http.Transport{
		Proxy:                  nil,
		DialContext:            t.dialContext,
		DisableCompression:     true,
		DisableKeepAlives:      true,
		ForceAttemptHTTP2:      false,
		TLSHandshakeTimeout:    10 * time.Second,
		MaxResponseHeaderBytes: 1 << 20,
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return fmt.Errorf("too many redirects (max %d)", maxRedirects)
			}
			if err := t.validateURLForFetch(req.Context(), req.URL); err != nil {
				return fmt.Errorf("redirect target not allowed: %w", err)
			}
			return nil
		},
	}

	var body io.Reader
	if method == http.MethodPost && args.Body != "" {
		body = strings.NewReader(args.Body)
	}
	req, err := http.NewRequestWithContext(runCtx, method, u.String(), body)
	if err != nil {
		return Result{}, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("User-Agent", "rodent-harness-tool/0.1")
	req.Header.Set("Accept", "*/*")
	if method == http.MethodPost && args.Body != "" {
		req.Header.Set("Content-Type", "text/plain")
	}

	resp, err := client.Do(req)
	if err != nil {
		return Result{}, t.wrapFetchError(runCtx, err)
	}
	defer resp.Body.Close()

	limit := int64(t.maxOutput)
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return Result{}, t.wrapFetchError(runCtx, fmt.Errorf("read response: %w", err))
	}
	truncated := int64(len(data)) > limit
	if truncated {
		data = data[:limit]
	}

	status := resp.Status
	if status == "" {
		status = fmt.Sprintf("%d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	var out strings.Builder
	fmt.Fprintf(&out, "HTTP %s\nContent-Type: %s\n\n", status, resp.Header.Get("Content-Type"))
	out.Write(data)
	if truncated {
		out.WriteString("\n…[response truncated]")
	}
	output := out.String()

	finalURL := u.String()
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	summary := fmt.Sprintf("fetched %s -> HTTP %d (%d bytes)", finalURL, resp.StatusCode, len(output))
	return Result{Output: output, Bytes: len(output), Summary: summary}, nil
}

func (t *Tool) wrapFetchError(runCtx context.Context, err error) error {
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("http fetch timed out after %s: %w", t.timeout, err)
	}
	if errors.Is(runCtx.Err(), context.Canceled) {
		return fmt.Errorf("http fetch canceled: %w", err)
	}
	return fmt.Errorf("http fetch: %w", err)
}

func (t *Tool) validateURLForFetch(ctx context.Context, u *url.URL) error {
	if u == nil {
		return errors.New("url is required")
	}
	if u.User != nil {
		return errors.New("url must not include userinfo")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q (only http and https are allowed)", u.Scheme)
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("url must include a host")
	}
	if strings.ContainsAny(host, " \t\r\n\x00") {
		return errors.New("url host contains invalid characters")
	}
	if !t.hostAllowed(host, effectivePort(u)) {
		return fmt.Errorf("host %q port %s is not in allowed_hosts", host, effectivePort(u))
	}
	if !t.allowPrivate {
		if _, err := t.resolveAndValidateHost(ctx, host); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tool) resolveAndValidateHost(ctx context.Context, host string) ([]net.IP, error) {
	if host == "" {
		return nil, errors.New("empty host")
	}
	if ip := net.ParseIP(host); ip != nil {
		if !t.allowPrivate && !isPublicIP(ip) {
			return nil, fmt.Errorf("host %q resolved to non-public address %s", host, ip)
		}
		return []net.IP{ip}, nil
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve host %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("resolve host %q: no addresses returned", host)
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		ip := addr.IP
		if ip == nil {
			continue
		}
		if !t.allowPrivate && !isPublicIP(ip) {
			return nil, fmt.Errorf("host %q resolved to non-public address %s", host, ip)
		}
		ips = append(ips, ip)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolve host %q: no usable addresses", host)
	}
	return ips, nil
}

func (t *Tool) dialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("invalid dial address %q: %w", addr, err)
	}
	if host == "" || port == "" {
		return nil, fmt.Errorf("invalid dial address %q", addr)
	}
	ips, err := t.resolveAndValidateHost(ctx, host)
	if err != nil {
		return nil, err
	}
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = errors.New("no addresses to dial")
	}
	return nil, lastErr
}

func isPublicIPv4(ip4 net.IP) bool {
	if ip4 == nil || len(ip4) != net.IPv4len {
		return false
	}
	switch {
	case ip4[0] == 0:
		return false
	case ip4[0] == 10:
		return false
	case ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127:
		return false
	case ip4[0] == 127:
		return false
	case ip4[0] == 169 && ip4[1] == 254:
		return false
	case ip4[0] == 172 && ip4[1] >= 16 && ip4[1] <= 31:
		return false
	case ip4[0] == 192 && ip4[1] == 168:
		return false
	case ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 0:
		return false
	case ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2:
		return false
	case ip4[0] == 192 && ip4[1] == 88 && ip4[2] == 99:
		return false
	case ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19):
		return false
	case ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100:
		return false
	case ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113:
		return false
	case ip4[0] >= 224:
		return false
	}
	return true
}

func isPublicIP(ip net.IP) bool {
	if len(ip) != net.IPv4len && len(ip) != net.IPv6len {
		return false
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if !ip.IsGlobalUnicast() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		return isPublicIPv4(ip4)
	}

	ip16 := ip.To16()
	if ip16 == nil {
		return false
	}
	// Only global unicast IPv6 space (2000::/3) can be public. This excludes
	// NAT64 (64:ff9b::/96, 64:ff9b:1::/48), discard-only, ULA, site-local,
	// IPv4-compatible, and other special-purpose prefixes.
	if ip16[0]&0xe0 != 0x20 {
		return false
	}
	// 2001:db8::/32 documentation range.
	if ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x0d && ip16[3] == 0xb8 {
		return false
	}
	// 2001:2::/48 benchmarking range.
	if ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ip16[3] == 0x02 && ip16[4] == 0 && ip16[5] == 0 {
		return false
	}
	// 2002::/16 6to4 embeds an IPv4 address in bytes 2..5.
	if ip16[0] == 0x20 && ip16[1] == 0x02 {
		return isPublicIPv4(net.IP(ip16[2:6]))
	}
	// 2001:0000::/32 Teredo embeds the server IPv4 (bytes 4..7) and an
	// obfuscated client IPv4 (last four bytes).
	if ip16[0] == 0x20 && ip16[1] == 0x01 && ip16[2] == 0x00 && ip16[3] == 0x00 {
		server := net.IP{ip16[4], ip16[5], ip16[6], ip16[7]}
		client := net.IP{^ip16[12], ^ip16[13], ^ip16[14], ^ip16[15]}
		return isPublicIPv4(server) && isPublicIPv4(client)
	}
	return true
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}
