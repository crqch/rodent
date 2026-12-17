// Package playground implements rodent-harness's local-only web playground:
// a loopback HTTP server with a session token, a scenario allowlist, a single
// serialized active run driven through the normal harness loop, a replayable
// event timeline reconstructed from JSONL transcripts, and read-only network
// state/reachability views.
//
// It never adds endpoints to rodentd, never exposes a policy or admin API, and
// never returns API keys or the data-plane socket to the browser.
package playground

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/crqch/rodent/internal/harness"
	"github.com/crqch/rodent/internal/policy"
)

const (
	sessionCookieName   = "rodent_playground_session"
	requestHeaderName   = "X-Rodent-Request"
	maxRequestBodyBytes = 1 << 20
	maxStaticBodyBytes  = 8 << 20
	defaultStatePath    = ".rodent/state.json"
	defaultStateEnv     = "RODENT_STATE"
	healthPingTimeout   = 1500 * time.Millisecond
)

// Options configures a local playground Server.
type Options struct {
	Version       string
	ScenarioRoot  string // starter template registry root (default experiments)
	ConfigRoot    string // managed editable config library (default .rodent/configs)
	WorkspaceRoot string // allowed root for config workspaces (default .)
	TranscriptDir string // JSONL transcript directory (default .rodent/runs)
	StatePath     string // engine state file (default $RODENT_STATE or .rodent/state.json)
	SocketPath    string // optional override for every scenario's policy.socket
	Now           func() time.Time
}

// Server is the local playground HTTP handler and run registry.
type Server struct {
	version          string
	now              func() time.Time
	scenarios        []scenarioEntry
	scenarioByID     map[string]*scenarioEntry
	scenarioRoot     string
	transcriptDir    string
	transcriptDirAbs string
	statePath        string
	statePathAbs     string
	configRoot       string
	configRootAbs    string
	workspaceRoot    string
	workspaceRootAbs string
	socketPath       string
	linkToken        string
	sessionToken     string
	web              http.Handler

	mu     sync.Mutex
	active *runState
	runs   map[string]*runState
}

// New validates the scenario registry and creates a playground server. It
// does not open any sockets or read model API keys until requests arrive.
func New(opts Options) (*Server, error) {
	now := opts.Now
	if now == nil {
		now = time.Now
	}
	version := strings.TrimSpace(opts.Version)
	if version == "" {
		version = "dev"
	}
	scenarioRoot := strings.TrimSpace(opts.ScenarioRoot)
	if scenarioRoot == "" {
		scenarioRoot = "experiments"
	}
	transcriptDir := strings.TrimSpace(opts.TranscriptDir)
	if transcriptDir == "" {
		transcriptDir = harness.DefaultTranscriptDir
	}
	statePath := strings.TrimSpace(opts.StatePath)
	if statePath == "" {
		if v := strings.TrimSpace(os.Getenv(defaultStateEnv)); v != "" {
			statePath = v
		} else {
			statePath = defaultStatePath
		}
	}
	socketOverride := strings.TrimSpace(opts.SocketPath)

	entries, _, err := loadScenarios(scenarioRoot, socketOverride, transcriptDir)
	if err != nil {
		return nil, err
	}
	socketPath := socketOverride
	if socketPath == "" {
		for i := range entries {
			if s := strings.TrimSpace(entries[i].cfg.Policy.Socket); s != "" {
				socketPath = s
				break
			}
		}
		if socketPath == "" {
			socketPath = policy.DefaultSocketPath
		}
	}
	// Every scenario in one playground process uses the same daemon socket.
	for i := range entries {
		entries[i].cfg.Policy.Socket = socketPath
	}

	configRoot := strings.TrimSpace(opts.ConfigRoot)
	if configRoot == "" {
		configRoot = defaultConfigRoot
	}
	workspaceRoot := strings.TrimSpace(opts.WorkspaceRoot)
	if workspaceRoot == "" {
		workspaceRoot = defaultWorkspaceRoot
	}
	transcriptAbs, err := filepath.Abs(transcriptDir)
	if err != nil {
		return nil, fmt.Errorf("resolve transcript directory %s: %w", transcriptDir, err)
	}
	stateAbs, err := filepath.Abs(statePath)
	if err != nil {
		return nil, fmt.Errorf("resolve state path %s: %w", statePath, err)
	}
	configAbs, err := filepath.Abs(configRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve config root %s: %w", configRoot, err)
	}
	workspaceAbs, err := filepath.Abs(workspaceRoot)
	if err != nil {
		return nil, fmt.Errorf("resolve workspace root %s: %w", workspaceRoot, err)
	}
	if fi, serr := os.Stat(workspaceAbs); serr != nil {
		return nil, fmt.Errorf("workspace root %s: %w", workspaceRoot, serr)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("workspace root %s is not a directory", workspaceRoot)
	}
	linkToken, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("generate session token: %w", err)
	}
	sessionToken, err := randomToken()
	if err != nil {
		return nil, fmt.Errorf("generate session token: %w", err)
	}

	s := &Server{
		version:          version,
		now:              now,
		scenarios:        entries,
		scenarioByID:     make(map[string]*scenarioEntry, len(entries)),
		scenarioRoot:     filepath.ToSlash(filepath.Clean(scenarioRoot)),
		transcriptDir:    filepath.ToSlash(filepath.Clean(transcriptDir)),
		transcriptDirAbs: transcriptAbs,
		statePath:        filepath.ToSlash(filepath.Clean(statePath)),
		statePathAbs:     stateAbs,
		configRoot:       filepath.ToSlash(filepath.Clean(configRoot)),
		configRootAbs:    configAbs,
		workspaceRoot:    filepath.ToSlash(filepath.Clean(workspaceRoot)),
		workspaceRootAbs: workspaceAbs,
		socketPath:       socketPath,
		linkToken:        linkToken,
		sessionToken:     sessionToken,
		runs:             make(map[string]*runState),
	}
	for i := range entries {
		s.scenarioByID[entries[i].Scenario.ID] = &entries[i]
	}
	s.web = s.staticHandler()
	return s, nil
}

// AccessPath returns the loopback URL path containing the link token. The
// caller should print it once; opening it exchanges the token for an
// HttpOnly cookie.
func (s *Server) AccessPath() string {
	return "/?token=" + s.linkToken
}

// ScenarioRoot returns the configured scenario root as displayed in health.
func (s *Server) ScenarioRoot() string { return s.scenarioRoot }

// TranscriptDir returns the configured transcript directory as displayed.
func (s *Server) TranscriptDir() string { return s.transcriptDir }

// StatePath returns the configured state path as displayed.
func (s *Server) StatePath() string { return s.statePath }

// SocketPath returns the rodentd Unix socket path used for health and runs.
func (s *Server) SocketPath() string { return s.socketPath }

// ConfigRoot returns the managed config library directory as displayed.
func (s *Server) ConfigRoot() string { return s.configRoot }

// WorkspaceRoot returns the allowed workspace root as displayed.
func (s *Server) WorkspaceRoot() string { return s.workspaceRoot }

func randomToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func tokensEqual(a, b string) bool {
	if len(a) == 0 || len(b) == 0 || len(a) != len(b) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// Close cancels an active run, if any. It is intended for process shutdown.
func (s *Server) Close() {
	s.mu.Lock()
	rs := s.active
	var cancel context.CancelFunc
	if rs != nil {
		rs.mu.Lock()
		cancel = rs.cancel
		rs.mu.Unlock()
	}
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

type apiErrorBody struct {
	Type    string `json:"type"`
	Message string `json:"message"`
}

type apiErrorEnvelope struct {
	Error apiErrorBody `json:"error"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func writeAPIError(w http.ResponseWriter, status int, typ, message string) {
	writeJSON(w, status, apiErrorEnvelope{Error: apiErrorBody{Type: typ, Message: message}})
}

func setSecurityHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
	h.Set("Cross-Origin-Resource-Policy", "same-origin")
	h.Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
}

// Handler returns the playground HTTP handler. Static assets are served
// without secrets, but every API request requires the session cookie set by
// opening AccessPath() in a browser on this machine.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	setSecurityHeaders(w)

	if !validHostHeader(r.Host) {
		writeAPIError(w, http.StatusForbidden, "forbidden_host", "requests must use a loopback Host")
		return
	}

	// Token exchange: opening the printed URL sets an HttpOnly, SameSite=Strict
	// cookie and redirects to "/" so the token does not linger in the address bar.
	if r.URL.Path == "/" && r.URL.Query().Has("token") {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", http.MethodGet)
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed", "token exchange requires GET")
			return
		}
		if !tokensEqual(r.URL.Query().Get("token"), s.linkToken) {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "invalid session link. Reopen the URL printed by `rodent-harness ui`.")
			return
		}
		http.SetCookie(w, &http.Cookie{
			Name:     sessionCookieName,
			Value:    s.sessionToken,
			Path:     "/",
			HttpOnly: true,
			SameSite: http.SameSiteStrictMode,
		})
		http.Redirect(w, r, "/", http.StatusFound)
		return
	}

	if !s.validOrigin(r) {
		writeAPIError(w, http.StatusForbidden, "forbidden_origin", "cross-origin requests are not allowed")
		return
	}

	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") {
		if !s.authorized(r) {
			writeAPIError(w, http.StatusUnauthorized, "unauthorized", "Session not authorized. Reopen the URL printed by `rodent-harness ui`.")
			return
		}
		s.routeAPI(w, r)
		return
	}
	s.web.ServeHTTP(w, r)
}

func validHostHeader(hostport string) bool {
	host := strings.TrimSpace(hostport)
	if host == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	} else {
		// Strip IPv6 brackets if no port was present.
		host = strings.Trim(host, "[]")
	}
	switch strings.ToLower(host) {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

func (s *Server) validOrigin(r *http.Request) bool {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		if !strings.EqualFold(origin, "http://"+r.Host) {
			return false
		}
	}
	if site := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); site != "" {
		if site != "same-origin" && site != "none" {
			return false
		}
	}
	return true
}

func (s *Server) authorized(r *http.Request) bool {
	c, err := r.Cookie(sessionCookieName)
	if err != nil {
		return false
	}
	return tokensEqual(c.Value, s.sessionToken)
}

func (s *Server) pingDaemon(ctx context.Context) error {
	cctx, cancel := context.WithTimeout(ctx, healthPingTimeout)
	defer cancel()
	client := policy.NewSocketClient(s.socketPath)
	defer client.Close()
	_, err := client.Health(cctx)
	return err
}

func (s *Server) daemonUnavailableMessage(err error) string {
	msg := fmt.Sprintf("rodentd is not reachable at %s; start it with: rodentd", s.socketPath)
	if err != nil {
		detail := err.Error()
		if len(detail) > 240 {
			detail = detail[:239] + "…"
		}
		msg += " (" + detail + ")"
	}
	return msg
}

func (s *Server) liveKeyStatus() (available bool, source, errMsg string) {
	var firstErr string
	for i := range s.scenarios {
		entry := &s.scenarios[i]
		if entry.Scenario.Provider != "openai" {
			continue
		}
		_, src, err := harness.ResolveAPIKey(entry.cfg)
		if err == nil {
			return true, src, ""
		}
		if firstErr == "" {
			firstErr = err.Error()
		}
	}
	if firstErr == "" {
		firstErr = "no live (openai provider) scenario is configured"
	}
	return false, "", firstErr
}

type rodentdHealth struct {
	Reachable bool   `json:"reachable"`
	Socket    string `json:"socket"`
	Error     string `json:"error"`
}

type modesHealth struct {
	Demo bool `json:"demo"`
	Live bool `json:"live"`
}

type healthResponse struct {
	OK               bool          `json:"ok"`
	Version          string        `json:"version"`
	Rodentd          rodentdHealth `json:"rodentd"`
	Modes            modesHealth   `json:"modes"`
	LiveKeyAvailable bool          `json:"live_key_available"`
	LiveKeySource    string        `json:"live_key_source"`
	LiveKeyError     string        `json:"live_key_error"`
	ScenarioRoot     string        `json:"scenario_root"`
	ConfigRoot       string        `json:"config_root"`
	WorkspaceRoot    string        `json:"workspace_root"`
	TranscriptDir    string        `json:"transcript_dir"`
	StatePath        string        `json:"state_path"`
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	daemonErr := s.pingDaemon(r.Context())
	health := rodentdHealth{Reachable: daemonErr == nil, Socket: s.socketPath}
	if daemonErr != nil {
		health.Error = daemonErr.Error()
	}
	keyOK, keySource, keyErr := s.liveKeyStatus()
	demoOK := false
	liveScenarios := false
	for i := range s.scenarios {
		if s.scenarios[i].Scenario.DemoAvailable {
			demoOK = true
		}
		if s.scenarios[i].Scenario.Provider == "openai" {
			liveScenarios = true
		}
	}
	writeJSON(w, http.StatusOK, healthResponse{
		OK:               true,
		Version:          s.version,
		Rodentd:          health,
		Modes:            modesHealth{Demo: demoOK, Live: liveScenarios},
		LiveKeyAvailable: keyOK,
		LiveKeySource:    keySource,
		LiveKeyError:     keyErr,
		ScenarioRoot:     s.scenarioRoot,
		ConfigRoot:       s.configRoot,
		WorkspaceRoot:    s.workspaceRoot,
		TranscriptDir:    s.transcriptDir,
		StatePath:        s.statePath,
	})
}

func (s *Server) handleScenarios(w http.ResponseWriter, _ *http.Request) {
	list := make([]Scenario, 0, len(s.scenarios))
	for i := range s.scenarios {
		list = append(list, s.scenarios[i].Scenario)
	}
	writeJSON(w, http.StatusOK, map[string]any{"scenarios": list})
}

func requireMethod(w http.ResponseWriter, r *http.Request, method string, fn func(http.ResponseWriter, *http.Request)) {
	if r.Method != method {
		w.Header().Set("Allow", method)
		writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed",
			fmt.Sprintf("method %s is not allowed for %s", r.Method, r.URL.Path))
		return
	}
	fn(w, r)
}

func (s *Server) routeAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		if strings.TrimSpace(r.Header.Get(requestHeaderName)) != "1" {
			writeAPIError(w, http.StatusForbidden, "forbidden", "missing "+requestHeaderName+" header")
			return
		}
	}
	p := r.URL.Path
	switch p {
	case "/api/v1/health":
		requireMethod(w, r, http.MethodGet, s.handleHealth)
		return
	case "/api/v1/scenarios":
		requireMethod(w, r, http.MethodGet, s.handleScenarios)
		return
	case "/api/v1/configs":
		switch r.Method {
		case http.MethodGet:
			s.handleConfigsList(w, r)
		case http.MethodPost:
			s.handleConfigCreate(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, p))
		}
		return
	case "/api/v1/configs/validate":
		requireMethod(w, r, http.MethodPost, s.handleConfigValidate)
		return
	case "/api/v1/configs/export":
		requireMethod(w, r, http.MethodPost, s.handleConfigExport)
		return
	case "/api/v1/runs":
		switch r.Method {
		case http.MethodGet:
			s.handleRunsList(w, r)
		case http.MethodPost:
			s.handleStartRun(w, r)
		default:
			w.Header().Set("Allow", "GET, POST")
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, p))
		}
		return
	case "/api/v1/state":
		requireMethod(w, r, http.MethodGet, s.handleState)
		return
	case "/api/v1/reach":
		requireMethod(w, r, http.MethodGet, s.handleReach)
		return
	}

	const configPrefix = "/api/v1/configs/"
	if strings.HasPrefix(p, configPrefix) {
		rest := strings.TrimPrefix(p, configPrefix)
		if rest == "" || strings.HasSuffix(rest, "/") || strings.Contains(rest, "/") {
			writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown path %q", p))
			return
		}
		if !scenarioIDRe.MatchString(rest) {
			writeAPIError(w, http.StatusNotFound, "config_not_found", fmt.Sprintf("config %q was not found", rest))
			return
		}
		switch r.Method {
		case http.MethodGet:
			s.handleConfigGet(w, r, rest)
		case http.MethodPut:
			s.handleConfigUpdate(w, r, rest)
		case http.MethodDelete:
			s.handleConfigDelete(w, r, rest)
		default:
			w.Header().Set("Allow", "GET, PUT, DELETE")
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, p))
		}
		return
	}

	const runPrefix = "/api/v1/runs/"
	if strings.HasPrefix(p, runPrefix) {
		rest := strings.TrimPrefix(p, runPrefix)
		if rest == "" || strings.HasSuffix(rest, "/") {
			writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown path %q", p))
			return
		}
		parts := strings.Split(rest, "/")
		id := parts[0]
		if !validRunID(id) {
			writeAPIError(w, http.StatusNotFound, "run_not_found", fmt.Sprintf("run %q was not found", id))
			return
		}
		switch len(parts) {
		case 1:
			requireMethod(w, r, http.MethodGet, func(w http.ResponseWriter, r *http.Request) { s.handleRun(w, r, id) })
			return
		case 2:
			switch parts[1] {
			case "events":
				requireMethod(w, r, http.MethodGet, func(w http.ResponseWriter, r *http.Request) { s.handleRunEvents(w, r, id) })
				return
			case "cancel":
				requireMethod(w, r, http.MethodPost, func(w http.ResponseWriter, r *http.Request) { s.handleRunCancel(w, r, id) })
				return
			}
		}
	}

	writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown path %q", p))
}

// ---------------------------------------------------------------- static web

var staticContentTypes = map[string]string{
	".html":  "text/html; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".svg":   "image/svg+xml; charset=utf-8",
	".woff2": "font/woff2",
	".txt":   "text/plain; charset=utf-8",
	".png":   "image/png",
	".ico":   "image/x-icon",
}

func init() {
	for ext, typ := range staticContentTypes {
		if err := mime.AddExtensionType(ext, typ); err != nil {
			panic(err)
		}
	}
}

func (s *Server) staticHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeAPIError(w, http.StatusMethodNotAllowed, "method_not_allowed",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, r.URL.Path))
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		} else if strings.HasSuffix(r.URL.Path, "/") {
			writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown path %q", r.URL.Path))
			return
		}
		if !fs.ValidPath(name) {
			writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown path %q", r.URL.Path))
			return
		}
		data, err := fs.ReadFile(webFS, "web/"+name)
		if err != nil || len(data) > maxStaticBodyBytes {
			writeAPIError(w, http.StatusNotFound, "not_found", fmt.Sprintf("unknown path %q", r.URL.Path))
			return
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ct, ok := staticContentTypes[ext]; ok {
			w.Header().Set("Content-Type", ct)
		} else {
			w.Header().Set("Content-Type", "application/octet-stream")
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(data)
		}
	})
}

// ---------------------------------------------------------------- start run

type startRunRequest struct {
	ScenarioID string          `json:"scenario_id,omitempty"` // legacy template id alias
	ConfigID   string          `json:"config_id,omitempty"`
	Config     *ConfigDocument `json:"config,omitempty"` // inline workbench draft
	Task       string          `json:"task,omitempty"`
	Mode       string          `json:"mode,omitempty"`
}

func decodeStartRequest(w http.ResponseWriter, r *http.Request) (startRunRequest, bool) {
	var req startRunRequest
	body := http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "request body is too large")
			return req, false
		}
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "invalid JSON request: "+err.Error())
		return req, false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "request body must contain exactly one JSON object")
		return req, false
	}
	return req, true
}

func (s *Server) handleStartRun(w http.ResponseWriter, r *http.Request) {
	req, ok := decodeStartRequest(w, r)
	if !ok {
		return
	}
	mode := strings.ToLower(strings.TrimSpace(req.Mode))
	if mode != "" && mode != "demo" && mode != "live" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", `mode must be "demo" or "live"`)
		return
	}

	// Resolve the config: inline draft from the workbench, a saved library
	// config, or a legacy starter-template scenario id.
	var (
		cfg         *harness.Config
		configID    string
		configTitle string
		doc         ConfigDocument
	)
	if req.Config != nil {
		doc = *req.Config
		configID = strings.TrimSpace(doc.ID)
		if configID == "" {
			configID = "custom-config"
		}
		if !scenarioIDRe.MatchString(configID) {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", fmt.Sprintf("config id must match ^[a-z0-9][a-z0-9-]{0,63}$ (got %q)", configID))
			return
		}
		doc.ID = configID
		built, err := s.buildWorkbenchConfig(&doc)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_config", err.Error())
			return
		}
		cfg = built
		if entry := s.scenarioByID[configID]; entry != nil {
			configTitle = entry.Scenario.Title
		} else {
			configTitle = configID
		}
	} else {
		configID = strings.TrimSpace(req.ConfigID)
		legacyScenario := false
		if configID == "" {
			configID = strings.TrimSpace(req.ScenarioID)
			legacyScenario = true
		}
		if configID == "" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "config_id or scenario_id is required")
			return
		}
		loadedDoc, summary, _, err := s.loadConfigByID(configID)
		if err != nil {
			if errors.Is(err, errConfigNotFound) {
				if legacyScenario {
					writeAPIError(w, http.StatusNotFound, "scenario_not_found", fmt.Sprintf("scenario %q was not found", configID))
				} else {
					writeAPIError(w, http.StatusNotFound, "config_not_found", fmt.Sprintf("config %q was not found", configID))
				}
				return
			}
			writeAPIError(w, http.StatusBadRequest, "invalid_config", err.Error())
			return
		}
		built, err := s.buildWorkbenchConfig(&loadedDoc)
		if err != nil {
			writeAPIError(w, http.StatusBadRequest, "invalid_config", err.Error())
			return
		}
		doc = loadedDoc
		cfg = built
		configTitle = summary.Title
		if configTitle == "" {
			configTitle = configID
		}
	}

	demoAvailable := len(cfg.Model.DemoTurns) > 0
	if mode == "" {
		if demoAvailable {
			mode = "demo"
		} else {
			mode = "live"
		}
	}

	apiKey := ""
	switch mode {
	case "demo":
		if !demoAvailable {
			writeAPIError(w, http.StatusBadRequest, "invalid_request",
				fmt.Sprintf("demo mode is not available for %q (add scripted demo_turns to run without a model)", configID))
			return
		}
	case "live":
		if cfg.Model.Provider != "openai" {
			writeAPIError(w, http.StatusBadRequest, "invalid_request",
				fmt.Sprintf("live mode is not available for %q (the config uses the demo provider)", configID))
			return
		}
		var keyErr error
		apiKey, _, keyErr = harness.ResolveAPIKey(cfg)
		if keyErr != nil {
			writeAPIError(w, http.StatusBadRequest, "key_unavailable", keyErr.Error())
			return
		}
	}

	task := strings.TrimSpace(req.Task)
	if task == "" {
		task = strings.TrimSpace(cfg.Task)
	}
	if task == "" {
		writeAPIError(w, http.StatusBadRequest, "invalid_request", "task is required (set task in the config or pass a run task)")
		return
	}

	if err := s.pingDaemon(r.Context()); err != nil {
		writeAPIError(w, http.StatusServiceUnavailable, "daemon_unavailable", s.daemonUnavailableMessage(err))
		return
	}

	view, err := s.startRun(cfg, doc.ID, configTitle, mode, task, apiKey)
	if err != nil {
		if errors.Is(err, errRunActive) {
			writeAPIError(w, http.StatusConflict, "run_active", "another run is already active; wait for it to finish or cancel it")
			return
		}
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "could not start run: "+err.Error())
		return
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run": view})
}

// ---------------------------------------------------------------- run queries

func (s *Server) handleRunsList(w http.ResponseWriter, r *http.Request) {
	views, activeID, err := s.listRuns()
	if err != nil {
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "could not list runs: "+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"active_run_id": activeID,
		"runs":          views,
	})
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request, id string) {
	view, _, err := s.loadRun(id)
	if err != nil {
		s.writeRunLoadError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": view})
}

func (s *Server) handleRunEvents(w http.ResponseWriter, r *http.Request, id string) {
	var after int64
	if raw := strings.TrimSpace(r.URL.Query().Get("after")); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeAPIError(w, http.StatusBadRequest, "invalid_request", "after must be a non-negative integer")
			return
		}
		after = n
	}
	view, events, err := s.loadRunEvents(id)
	if err != nil {
		s.writeRunLoadError(w, err)
		return
	}
	filtered := make([]Event, 0, len(events))
	for _, ev := range events {
		if ev.Seq > after {
			filtered = append(filtered, ev)
		}
	}
	nextSeq := view.LastEventSeq
	if len(events) > 0 {
		if last := events[len(events)-1].Seq; last > nextSeq {
			nextSeq = last
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"run_id":   id,
		"events":   filtered,
		"next_seq": nextSeq,
		"run":      view,
	})
}

func (s *Server) writeRunLoadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errRunNotFound):
		writeAPIError(w, http.StatusNotFound, "run_not_found", err.Error())
	default:
		writeAPIError(w, http.StatusInternalServerError, "internal_error", "could not read run: "+err.Error())
	}
}

func (s *Server) handleRunCancel(w http.ResponseWriter, r *http.Request, id string) {
	s.mu.Lock()
	rs := s.runs[id]
	if rs == nil || s.active != rs {
		s.mu.Unlock()
		if rs != nil {
			writeAPIError(w, http.StatusConflict, "run_not_active", fmt.Sprintf("run %q is not active", id))
			return
		}
		if _, _, err := s.parseTranscript(id); err == nil {
			writeAPIError(w, http.StatusConflict, "run_not_active", fmt.Sprintf("run %q is not active", id))
			return
		}
		writeAPIError(w, http.StatusNotFound, "run_not_found", fmt.Sprintf("run %q was not found", id))
		return
	}
	rs.mu.Lock()
	if rs.view.Status != "running" {
		rs.mu.Unlock()
		s.mu.Unlock()
		writeAPIError(w, http.StatusConflict, "run_not_active", fmt.Sprintf("run %q is not active", id))
		return
	}
	rs.view.CancelRequested = true
	view := cloneRunView(rs.view)
	cancel := rs.cancel
	rs.mu.Unlock()
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	writeJSON(w, http.StatusAccepted, map[string]any{"run": view})
}
