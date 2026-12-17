/* rodent playground — vanilla ES module, no build step, strict-CSP friendly. */

const API_BASE = "/api/v1";
const SVG_NS = "http://www.w3.org/2000/svg";
const TERMINAL_STATUSES = new Set(["completed", "error", "limit_exceeded", "canceled", "interrupted"]);
const TAB_ORDER = ["network", "reach", "runs"];
const TAB_IDS = {
  network: { tab: "tab-network", panel: "panel-network" },
  reach: { tab: "tab-reach", panel: "panel-reach" },
  runs: { tab: "tab-runs", panel: "panel-runs" },
};
const POLL_MS = 400;
const POLL_RETRY_MS = 1200;

const byId = (id) => document.getElementById(id);

const el = {
  scenarioCount: byId("scenario-count"),
  scenarioList: byId("scenario-list"),
  providerState: byId("provider-state"),
  modeDemo: byId("mode-demo"),
  modeLive: byId("mode-live"),
  providerNote: byId("provider-note"),
  daemonLamp: byId("daemon-lamp"),
  daemonTitle: byId("daemon-title"),
  daemonDetail: byId("daemon-detail"),
  daemonError: byId("daemon-error"),
  retryHealth: byId("retry-health"),
  appVersion: byId("app-version"),

  runStateTitle: byId("run-state-title"),
  runStateStamp: byId("run-state-stamp"),
  runModeTag: byId("run-mode-tag"),
  runStateSub: byId("run-state-sub"),
  pollIndicator: byId("poll-indicator"),
  pollIndicatorText: byId("poll-indicator-text"),
  topbarCancelBtn: byId("topbar-cancel-btn"),
  topbarCancelLabel: byId("topbar-cancel-label"),
  topbarLogBtn: byId("topbar-log-btn"),
  notices: byId("notices"),
  authPanel: byId("auth-panel"),
  benchContent: byId("bench-content"),

  briefCard: byId("brief-card"),
  briefLoading: byId("brief-loading"),
  briefEmpty: byId("brief-empty"),
  briefBody: byId("brief-body"),
  scenarioTitle: byId("scenario-title"),
  scenarioBlurb: byId("scenario-blurb"),
  scenarioMeta: byId("scenario-meta"),
  lessonStrip: byId("lesson-strip"),
  scenarioLesson: byId("scenario-lesson"),
  taskInput: byId("task-input"),
  resetTask: byId("reset-task"),
  runActionError: byId("run-action-error"),
  runButton: byId("run-button"),
  runButtonLabel: byId("run-button-label"),
  cancelButton: byId("cancel-button"),
  cancelButtonLabel: byId("cancel-button-label"),
  runHint: byId("run-hint"),
  toolsCount: byId("tools-count"),
  toolList: byId("tool-list"),
  expectedList: byId("expected-list"),
  limitsList: byId("limits-list"),

  timelineSection: byId("timeline-section"),
  timelineMeta: byId("timeline-meta"),
  timelineAlert: byId("timeline-alert"),
  timelineLive: byId("timeline-live"),
  timelineContent: byId("timeline-content"),

  observatorySection: byId("observatory-section"),
  tabNetwork: byId("tab-network"),
  tabReach: byId("tab-reach"),
  tabRuns: byId("tab-runs"),
  tabsContainer: byId("tab-network").parentElement,
  runsTabCount: byId("runs-tab-count"),
  panelNetwork: byId("panel-network"),
  panelReach: byId("panel-reach"),
  panelRuns: byId("panel-runs"),
};

const state = {
  authRequired: false,

  health: null,
  healthLoading: true,
  healthError: null,

  scenarios: [],
  scenariosLoading: true,
  scenariosError: null,
  selectedScenarioId: null,
  mode: "demo",
  taskDrafts: new Map(),

  runs: [],
  runsLoading: true,
  runsError: null,
  activeRunId: null,
  runActionPending: false,
  cancelPending: false,
  runActionError: null,

  viewedRunId: null,
  viewedRun: null,
  viewedRunLoading: false,
  viewedRunError: null,
  viewOrigin: "idle",
  openingRunId: null,

  events: [],
  lastSeq: 0,
  pollError: null,
  polling: false,
  pollGeneration: 0,
  drainTries: 0,

  stateData: null,
  stateError: null,
  stateLoading: true,
  stateUpdatedAt: null,
  stateReqSeq: 0,

  reachData: null,
  reachError: null,
  reachLoading: false,
  reachUpdatedAt: null,
  reachReqSeq: 0,
  reachAgent: "",
  reachAgentTouched: false,
  reachShowDenied: true,

  activeTab: "network",
  networkHighlightSig: "",
  retrying: false,

  arrivals: {
    turnKeys: new Set(),
    stampKeys: new Set(),
    runEnd: false,
  },
};

let pollTimer = null;

/* ------------------------------------------------------------------ */
/* DOM + formatting helpers                                            */
/* ------------------------------------------------------------------ */

function append(node, children) {
  for (const child of children) {
    if (child === null || child === undefined || child === false || child === true) continue;
    if (Array.isArray(child)) {
      append(node, child);
    } else if (child instanceof Node) {
      node.appendChild(child);
    } else {
      node.appendChild(document.createTextNode(String(child)));
    }
  }
}

function h(tag, opts = {}, ...children) {
  const node = document.createElement(tag);
  if (opts.class) node.className = opts.class;
  if (opts.text !== undefined && opts.text !== null) node.textContent = String(opts.text);
  if (opts.attrs) {
    for (const [key, value] of Object.entries(opts.attrs)) {
      if (value === null || value === undefined || value === false) continue;
      node.setAttribute(key, value === true ? "" : String(value));
    }
  }
  if (opts.dataset) {
    for (const [key, value] of Object.entries(opts.dataset)) {
      if (value !== null && value !== undefined) node.dataset[key] = String(value);
    }
  }
  if (opts.props) {
    for (const [key, value] of Object.entries(opts.props)) {
      node[key] = value;
    }
  }
  if (opts.on) {
    for (const [name, handler] of Object.entries(opts.on)) {
      node.addEventListener(name, handler);
    }
  }
  append(node, children);
  return node;
}

function icon(name, extraClass = "") {
  const svg = document.createElementNS(SVG_NS, "svg");
  svg.setAttribute("class", extraClass ? `icon ${extraClass}` : "icon");
  svg.setAttribute("aria-hidden", "true");
  svg.setAttribute("focusable", "false");
  const use = document.createElementNS(SVG_NS, "use");
  use.setAttribute("href", `#i-${name}`);
  svg.appendChild(use);
  return svg;
}

function iconSlot(name, extraClass = "") {
  return h("span", { class: `icon-slot${extraClass ? ` ${extraClass}` : ""}`, attrs: { "aria-hidden": "true" } }, icon(name));
}

function hydrateIcons(root = document) {
  root.querySelectorAll("[data-icon]").forEach((slot) => {
    const name = slot.getAttribute("data-icon");
    if (!name) return;
    slot.replaceChildren(icon(name));
    if (!slot.classList.contains("icon-slot")) slot.classList.add("icon-slot");
  });
}

function str(value) {
  if (value === null || value === undefined) return "";
  if (typeof value === "string") return value;
  if (typeof value === "object") {
    try {
      return JSON.stringify(value);
    } catch {
      return String(value);
    }
  }
  return String(value);
}

function numOrNull(value) {
  if (value === null || value === undefined || value === "") return null;
  const n = Number(value);
  return Number.isFinite(n) ? n : null;
}

const intFormatter = new Intl.NumberFormat("en-US");
const dateTimeFormatter = new Intl.DateTimeFormat(undefined, {
  month: "short",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
});
const clockFormatter = new Intl.DateTimeFormat(undefined, {
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hour12: false,
});

function formatInt(value) {
  const n = numOrNull(value);
  return n === null ? "—" : intFormatter.format(Math.round(n));
}

function formatUSD(value) {
  const n = numOrNull(value);
  if (n === null) return "—";
  const abs = Math.abs(n);
  const body = abs === 0 ? "0.00" : abs < 0.01 ? abs.toFixed(4) : abs.toFixed(2);
  return `${n < 0 ? "-" : ""}$${body}`;
}

function formatDuration(ms) {
  const n = numOrNull(ms);
  if (n === null) return "—";
  if (n < 1000) return `${Math.round(n)} ms`;
  if (n < 60000) return `${(n / 1000).toFixed(2)} s`;
  const mins = Math.floor(n / 60000);
  const secs = Math.round((n % 60000) / 1000);
  return `${mins}m ${secs}s`;
}

function formatBytes(value) {
  const n = numOrNull(value);
  if (n === null) return "—";
  if (n < 1024) return `${Math.round(n)} B`;
  if (n < 1024 * 1024) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1024 * 1024)).toFixed(1)} MB`;
}

function parseDate(value) {
  if (!value) return null;
  if (value instanceof Date) return Number.isNaN(value.getTime()) ? null : value;
  const d = new Date(String(value));
  return Number.isNaN(d.getTime()) ? null : d;
}

function formatDateTime(value) {
  const d = parseDate(value);
  if (!d) return value ? str(value) : "—";
  return dateTimeFormatter.format(d);
}

function formatClock(value) {
  const d = parseDate(value);
  if (!d) return value ? str(value) : "—";
  return clockFormatter.format(d);
}

function oneLine(value) {
  return str(value).replace(/\s+/g, " ").trim();
}

function truncateText(value, max) {
  const s = str(value);
  if (s.length <= max) return s;
  return `${s.slice(0, max)}…`;
}

function asSentence(value) {
  const s = str(value).trim();
  if (!s) return "";
  return /[.!?)]$/.test(s) ? s : `${s}.`;
}

function prefersReducedMotion() {
  return !!(window.matchMedia && window.matchMedia("(prefers-reduced-motion: reduce)").matches);
}

class ApiError extends Error {
  constructor(status, type, message) {
    super(message || "Request failed.");
    this.name = "ApiError";
    this.status = status;
    this.type = type || "error";
  }
}

function errorMessage(err) {
  if (err instanceof ApiError) return err.message;
  if (err && typeof err.message === "string" && err.message.trim()) return err.message;
  return "Something went wrong.";
}

function isUnauthorized(err) {
  return err instanceof ApiError && err.status === 401;
}

async function api(path, opts = {}) {
  const method = String(opts.method || "GET").toUpperCase();
  const headers = { Accept: "application/json" };
  const init = { method, credentials: "same-origin", headers };
  if (method !== "GET" && method !== "HEAD") {
    headers["X-Rodent-Request"] = "1";
    headers["Content-Type"] = "application/json";
    init.body = opts.body !== undefined ? JSON.stringify(opts.body) : "{}";
  }
  let res;
  try {
    res = await fetch(`${API_BASE}${path}`, init);
  } catch {
    throw new ApiError(
      0,
      "network_error",
      "Cannot reach the local playground server. Is rodent-harness ui still running?"
    );
  }
  let raw = "";
  try {
    raw = await res.text();
  } catch {
    raw = "";
  }
  let payload = null;
  if (raw) {
    try {
      payload = JSON.parse(raw);
    } catch {
      payload = null;
    }
  }
  if (res.status === 401) {
    markUnauthorized();
    throw new ApiError(401, "unauthorized", "Session not authorized. Reopen the URL printed by rodent-harness ui.");
  }
  if (!res.ok) {
    const env = payload && typeof payload === "object" && payload.error && typeof payload.error === "object" ? payload.error : null;
    const type = env && env.type ? String(env.type) : "http_error";
    const msg = env && env.message ? String(env.message) : `Request failed (HTTP ${res.status}).`;
    throw new ApiError(res.status, type, msg);
  }
  return payload;
}

async function copyText(text) {
  try {
    if (navigator.clipboard && typeof navigator.clipboard.writeText === "function") {
      await navigator.clipboard.writeText(text);
      return true;
    }
  } catch {
    /* fall through to the legacy path */
  }
  try {
    const proxy = document.createElement("textarea");
    proxy.className = "clipboard-proxy";
    proxy.value = text;
    proxy.setAttribute("readonly", "");
    document.body.appendChild(proxy);
    proxy.select();
    const ok = document.execCommand("copy");
    proxy.remove();
    return ok;
  } catch {
    return false;
  }
}

function replacePreserving(container, mutator) {
  const active = document.activeElement;
  const activeInside = !!(active && container.contains(active) && active !== container);
  let focusKey = null;
  let focusId = null;
  if (activeInside) {
    focusKey = active.dataset && active.dataset.focusKey ? active.dataset.focusKey : null;
    focusId = active.id || null;
  }
  const openKeys = new Set();
  container.querySelectorAll("details[data-detail-key]").forEach((d) => {
    if (d.open) openKeys.add(d.dataset.detailKey);
  });
  const scrolled = [];
  container.querySelectorAll("[data-scroll-key]").forEach((node) => {
    scrolled.push([node.dataset.scrollKey, node.scrollTop]);
  });
  const containerScroll = container.scrollTop;

  mutator();

  container.querySelectorAll("details[data-detail-key]").forEach((d) => {
    if (openKeys.has(d.dataset.detailKey)) d.open = true;
  });
  if (scrolled.length) {
    const scrollNodes = Array.from(container.querySelectorAll("[data-scroll-key]"));
    for (const [key, top] of scrolled) {
      const node = scrollNodes.find((n) => n.dataset.scrollKey === key);
      if (node) node.scrollTop = top;
    }
  }
  if (containerScroll) container.scrollTop = containerScroll;

  if (activeInside) {
    let target = null;
    if (focusKey) {
      target = Array.from(container.querySelectorAll("[data-focus-key]")).find((n) => n.dataset.focusKey === focusKey) || null;
    }
    if (!target && focusId) {
      target = Array.from(container.querySelectorAll("[id]")).find((n) => n.id === focusId) || null;
    }
    if (target && !target.disabled && typeof target.focus === "function") {
      target.focus({ preventScroll: true });
    }
  }
}

function commandSnippet(command) {
  const button = h(
    "button",
    { class: "copy-btn", attrs: { type: "button", "aria-label": `Copy command: ${command}` } },
    icon("copy"),
    h("span", { text: "Copy" })
  );
  button.addEventListener("click", async () => {
    const ok = await copyText(command);
    const label = button.querySelector("span");
    if (label) label.textContent = ok ? "Copied" : "Copy failed";
    window.setTimeout(() => {
      if (button.isConnected && label) label.textContent = "Copy";
    }, 1600);
  });
  return h("span", { class: "command-snippet" }, h("code", { class: "command-code", text: command }), button);
}

function stamp(kind, label, iconName, opts = {}) {
  const classes = ["stamp", `stamp-${kind}`];
  if (opts.small) classes.push("stamp-sm");
  if (opts.animate) classes.push("is-new");
  return h("span", { class: classes.join(" ") }, icon(iconName), h("span", { text: label }));
}

function modeTag(mode, opts = {}) {
  const m = mode === "live" ? "live" : "demo";
  return h("span", {
    class: `mode-tag mode-tag-${m}${opts.small ? " mode-tag-sm" : ""}`,
    text: m,
  });
}

function codeChip(text, tone = "") {
  return h("span", { class: `code-chip${tone ? ` code-chip-${tone}` : ""}`, text: str(text) });
}

function metaKV(label, value) {
  return h(
    "span",
    { class: "meta-kv" },
    h("span", { class: "meta-k", text: label }),
    h("span", { class: "meta-v", text: str(value) })
  );
}

function ruleChip(label, value) {
  return h(
    "span",
    { class: "rule-chip" },
    h("b", { text: label }),
    h("span", { text: str(value) })
  );
}

function buildInlineAlert({ tone = "info", iconName = "info", strong = "", text = "", action = null }) {
  const bodyChildren = [
    h(
      "span",
      {},
      strong ? h("strong", { text: strong }) : null,
      strong && text ? " " : null,
      text ? h("span", { text }) : null
    ),
  ];
  if (action) bodyChildren.push(h("div", { class: "inline-alert-action" }, action));
  return h(
    "div",
    { class: `inline-alert inline-alert-${tone}`, attrs: tone === "danger" ? { role: "alert" } : null },
    icon(iconName),
    h("div", { class: "inline-alert-body" }, bodyChildren)
  );
}

function stateBlock({ tone = "", iconName = "info", title = "", text = "", actions = [], compact = false }) {
  return h(
    "div",
    { class: `state-block${tone ? ` is-${tone}` : ""}${compact ? " is-compact" : ""}` },
    iconName ? h("div", { class: "state-icon", attrs: { "aria-hidden": "true" } }, icon(iconName)) : null,
    h("p", { class: "state-title", text: title }),
    text ? h("p", { class: "state-text", text }) : null,
    actions && actions.length ? h("div", { class: "state-actions" }, actions) : null
  );
}

function quietButton({ id = null, label = "Refresh", on, disabled = false, iconName = "refresh" }) {
  return h(
    "button",
    {
      class: "btn-quiet",
      attrs: { type: "button", ...(id ? { id } : {}) },
      props: { disabled },
      on: { click: on },
    },
    icon(iconName),
    h("span", { text: label })
  );
}

function obsToolbar({ metaText = "", onRefresh, loading = false, id = null, action = null }) {
  return h(
    "div",
    { class: "obs-toolbar" },
    h("span", { class: "obs-toolbar-meta", text: metaText }),
    h("div", { class: "obs-toolbar-actions" }, action, quietButton({
      id,
      label: loading ? "Refreshing…" : "Refresh",
      on: onRefresh,
      disabled: loading,
    }))
  );
}

/* ------------------------------------------------------------------ */
/* Domain helpers                                                      */
/* ------------------------------------------------------------------ */

function selectedScenario() {
  return state.scenarios.find((s) => s.id === state.selectedScenarioId) || null;
}

function scenarioById(id) {
  if (id === null || id === undefined) return null;
  return state.scenarios.find((s) => s.id === String(id)) || null;
}

function daemonReachable() {
  return !!(state.health && state.health.rodentd && state.health.rodentd.reachable === true);
}

function liveCapable(scenario) {
  return !!(scenario && scenario.needs_key === true && scenario.provider === "openai");
}

function modeAvailability(scenario) {
  const modes = state.health && state.health.modes && typeof state.health.modes === "object" ? state.health.modes : null;
  const demo = !!(scenario && scenario.demo_available === true && (!modes || modes.demo !== false));
  const live = !!(
    liveCapable(scenario) &&
    state.health &&
    state.health.live_key_available === true &&
    (!modes || modes.live !== false)
  );
  return { demo, live };
}

function liveUnavailableReason(scenario) {
  if (!scenario) return "no scenario is selected";
  if (!liveCapable(scenario)) return "this scenario has no live provider configured";
  if (!state.health) {
    return state.healthLoading ? "checking live key availability" : "the playground API is unreachable";
  }
  if (state.health.modes && state.health.modes.live === false) return "live mode is disabled by the server";
  if (state.health.live_key_available !== true) {
    const reason = state.health.live_key_error ? oneLine(state.health.live_key_error) : "";
    return reason || "no live API key found";
  }
  return "";
}

function resolveModeFor(scenario, preferred) {
  const avail = modeAvailability(scenario);
  if (preferred === "live" && avail.live) return "live";
  if (preferred === "demo" && avail.demo) return "demo";
  if (avail.demo) return "demo";
  if (avail.live) return "live";
  return preferred === "live" ? "live" : "demo";
}

function controlsLocked() {
  return !!state.activeRunId || state.runActionPending;
}

function isTerminalStatus(status) {
  return TERMINAL_STATUSES.has(String(status || ""));
}

function runStatusMeta(run, opts = {}) {
  const status = run && run.status ? String(run.status) : "";
  if (status === "running") {
    if (opts.canceling || (run && run.cancel_requested)) {
      return { key: "stopping", label: "STOPPING", title: "Stop requested", kind: "warn", icon: "stop", tone: "warn" };
    }
    return { key: "running", label: "RUNNING", title: "Run in progress", kind: "info", icon: "activity", tone: "info" };
  }
  switch (status) {
    case "completed":
      return { key: "completed", label: "COMPLETED", title: "Run completed", kind: "allow", icon: "check", tone: "allow" };
    case "error":
      return { key: "error", label: "ERROR", title: "Run ended with an error", kind: "deny", icon: "alert", tone: "deny" };
    case "limit_exceeded":
      return { key: "limit_exceeded", label: "LIMIT EXCEEDED", title: "Run stopped at a limit", kind: "warn", icon: "alert", tone: "warn" };
    case "canceled":
      return { key: "canceled", label: "STOPPED", title: "Run stopped by operator", kind: "warn", icon: "stop", tone: "warn" };
    case "interrupted":
      return { key: "interrupted", label: "INTERRUPTED", title: "Run interrupted", kind: "warn", icon: "alert", tone: "warn" };
    default: {
      const label = status ? status.replace(/_/g, " ").toUpperCase() : "UNKNOWN";
      return { key: status || "unknown", label, title: "Run status", kind: "neutral", icon: "info", tone: "neutral" };
    }
  }
}

function isStateUninitialized() {
  if (state.stateData && state.stateData.initialized === false) return true;
  if (state.stateError) {
    return state.stateError.type === "state_unavailable" || (state.stateError.status === 503 && !state.stateData);
  }
  return false;
}

function taskForScenario(scenario) {
  if (!scenario) return "";
  if (state.taskDrafts.has(scenario.id)) return state.taskDrafts.get(scenario.id);
  return scenario.task ? String(scenario.task) : "";
}

function adapterClass(adapter) {
  const key = str(adapter).toLowerCase();
  const map = {
    synthetic: "synthetic",
    "fs.read": "fs-read",
    "fs.write": "fs-write",
    "fs.list": "fs-list",
    "cmd.run": "cmd-run",
    "http.fetch": "http-fetch",
  };
  return map[key] || "other";
}

const LAYER_META = {
  dns: { label: "DNS", cls: "dns" },
  fw: { label: "FW", cls: "fw" },
  arp: { label: "ARP", cls: "arp" },
  l2: { label: "L2", cls: "l2" },
  l3: { label: "L3", cls: "l3" },
  wan: { label: "WAN", cls: "wan" },
  tcp: { label: "TCP", cls: "l4" },
  udp: { label: "UDP", cls: "l4" },
  svc: { label: "SVC", cls: "svc" },
  ct: { label: "CT", cls: "ct" },
  l4: { label: "L4", cls: "l4" },
};

function layerMeta(layer) {
  const key = str(layer).toLowerCase();
  if (LAYER_META[key]) return LAYER_META[key];
  return { label: key ? key.slice(0, 5).toUpperCase() : "??", cls: "other" };
}

function normalizeStepStatus(status) {
  const s = str(status).toLowerCase();
  if (s === "ok") return "ok";
  if (s === "deny") return "deny";
  return "info";
}

function normalizeEvents(list) {
  const map = new Map();
  if (!Array.isArray(list)) return [];
  for (const raw of list) {
    if (!raw || typeof raw !== "object") continue;
    const seq = numOrNull(raw.seq);
    if (seq === null) continue;
    const data = raw.data && typeof raw.data === "object" && !Array.isArray(raw.data) ? raw.data : {};
    map.set(seq, {
      ...raw,
      seq,
      time: raw.time ? String(raw.time) : "",
      type: raw.type ? String(raw.type) : "unknown",
      data,
    });
  }
  return Array.from(map.values()).sort((a, b) => a.seq - b.seq);
}

/* ------------------------------------------------------------------ */
/* Timeline model                                                      */
/* ------------------------------------------------------------------ */

function turnNumber(value) {
  const n = numOrNull(value);
  return n === null ? 0 : n;
}

function turnKeyFor(value) {
  return `turn:${turnNumber(value)}`;
}

function callIdFromEvent(data) {
  if (data.tool_call_id !== null && data.tool_call_id !== undefined && data.tool_call_id !== "") {
    return String(data.tool_call_id);
  }
  const idx = numOrNull(data.tool_call_index);
  return `idx-${idx === null ? 0 : idx}`;
}

function callKeyFromEvent(data) {
  return `${turnKeyFor(data.turn)}:call:${callIdFromEvent(data)}`;
}

function markArrivals(fresh) {
  for (const ev of fresh) {
    const d = ev.data || {};
    if (ev.type === "model_response") {
      state.arrivals.turnKeys.add(turnKeyFor(d.turn));
    } else if (ev.type === "policy_decision" || ev.type === "tool_error") {
      state.arrivals.stampKeys.add(`${callKeyFromEvent(d)}:policy`);
    } else if (ev.type === "run_end") {
      state.arrivals.runEnd = true;
    }
  }
}

function clearArrivals() {
  state.arrivals.turnKeys.clear();
  state.arrivals.stampKeys.clear();
  state.arrivals.runEnd = false;
}

function buildTimelineModel(events) {
  const model = { start: null, end: null, turns: [], turnMap: new Map() };

  const ensureTurn = (turnNo) => {
    const n = turnNumber(turnNo);
    const key = `turn:${n}`;
    let turn = model.turnMap.get(key);
    if (!turn) {
      turn = { key, turn: n, responses: [], calls: new Map(), order: [] };
      model.turnMap.set(key, turn);
      model.turns.push(turn);
    }
    return turn;
  };

  const ensureCall = (turn, data) => {
    const id = callIdFromEvent(data);
    let call = turn.calls.get(id);
    if (!call) {
      call = {
        id,
        key: `${turn.key}:call:${id}`,
        toolCallIndex: numOrNull(data.tool_call_index),
        requested: null,
        policy: null,
        complete: null,
        result: null,
        inputError: null,
      };
      turn.calls.set(id, call);
      turn.order.push(id);
    } else if (call.toolCallIndex === null) {
      call.toolCallIndex = numOrNull(data.tool_call_index);
    }
    return call;
  };

  for (const ev of events) {
    const d = ev.data || {};
    if (ev.type === "run_start") {
      model.start = d;
    } else if (ev.type === "run_end") {
      model.end = d;
    } else if (ev.type === "model_response") {
      const turn = ensureTurn(d.turn);
      turn.responses.push(d);
      const toolCalls = Array.isArray(d.tool_calls) ? d.tool_calls : [];
      toolCalls.forEach((tc, idx) => {
        if (!tc || typeof tc !== "object") return;
        const id = tc.id !== null && tc.id !== undefined && tc.id !== "" ? String(tc.id) : `idx-${idx}`;
        let call = turn.calls.get(id);
        if (!call) {
          call = {
            id,
            key: `${turn.key}:call:${id}`,
            toolCallIndex: idx,
            requested: null,
            policy: null,
            complete: null,
            result: null,
            inputError: null,
          };
          turn.calls.set(id, call);
          turn.order.push(id);
        }
        call.requested = {
          id,
          name: tc.name !== null && tc.name !== undefined ? String(tc.name) : "",
          arguments: tc.arguments,
          index: idx,
        };
        if (call.toolCallIndex === null) call.toolCallIndex = idx;
      });
    } else if (ev.type === "policy_decision") {
      const turn = ensureTurn(d.turn);
      const call = ensureCall(turn, d);
      call.policy = d;
    } else if (ev.type === "policy_complete") {
      const turn = ensureTurn(d.turn);
      const call = ensureCall(turn, d);
      call.complete = d;
    } else if (ev.type === "tool_result") {
      const turn = ensureTurn(d.turn);
      const call = ensureCall(turn, d);
      call.result = d;
    } else if (ev.type === "tool_error") {
      const turn = ensureTurn(d.turn);
      const call = ensureCall(turn, d);
      call.inputError = d;
    }
  }
  model.turns.sort((a, b) => a.turn - b.turn);
  return model;
}

function deriveCallVerdict(call) {
  if (call.policy) {
    const p = call.policy;
    if (p.allowed === true) return "allow";
    if (p.allowed === false) return "deny";
    const verdict = str(p.verdict).toLowerCase();
    if (verdict === "authorized" || verdict === "delivered" || verdict === "allowed") return "allow";
    if (verdict === "blocked" || verdict === "denied") return "deny";
    return p.allowed ? "allow" : "deny";
  }
  if (call.result) {
    if (call.result.allowed === false) return "deny";
    return "allow";
  }
  if (call.inputError) return "input_error";
  return "pending";
}

function deriveRules(trace) {
  if (!trace || typeof trace !== "object") return [];
  const rules = [];
  const seen = new Set();
  const add = (kind, id, isDefault = false) => {
    if (!id) return;
    const key = `${kind}:${id}`;
    if (seen.has(key)) return;
    seen.add(key);
    rules.push({ kind, id: str(id), isDefault });
  };
  add("egress", trace.egress_rule_id);
  add("ingress", trace.ingress_rule_id);
  if (!rules.length && Array.isArray(trace.steps)) {
    for (const step of trace.steps) {
      if (!step || typeof step !== "object") continue;
      if (str(step.layer).toLowerCase() !== "fw") continue;
      if (step.rule_id) add(str(step.chain).toLowerCase() === "ingress" ? "ingress" : "egress", step.rule_id);
      else if (step.default_deny) add(str(step.chain).toLowerCase() === "ingress" ? "ingress" : "egress", "default deny", true);
    }
  }
  return rules;
}

function formatRuleLabel(rule) {
  if (rule.isDefault) return `${rule.kind} ${rule.id}`;
  return `${rule.kind} ${rule.id}`;
}

function formatArgsPreview(rawArgs) {
  if (rawArgs === null || rawArgs === undefined) return "(arguments not recorded)";
  let value = rawArgs;
  if (typeof rawArgs === "string") {
    const trimmed = rawArgs.trim();
    if (!trimmed) return "{}";
    try {
      value = JSON.parse(rawArgs);
    } catch {
      value = rawArgs;
    }
  }
  let text;
  if (typeof value === "string") {
    text = value;
  } else {
    try {
      text = JSON.stringify(value, null, 2);
    } catch {
      text = String(value);
    }
  }
  if (text === undefined) text = String(value);
  if (text.length > 900) {
    text = `${text.slice(0, 900)}\n… ${text.length - 900} more characters in the raw record`;
  }
  return text;
}

/* ------------------------------------------------------------------ */
/* Observatory highlights                                              */
/* ------------------------------------------------------------------ */

function looseKey(value) {
  return str(value).toLowerCase().replace(/[^a-z0-9]/g, "");
}

function getViewHighlights() {
  const run = state.viewedRun;
  const activeAgent = run && run.agent ? str(run.agent) : "";
  const toolEntries = new Map();
  const addTool = (name, service) => {
    const key = `${str(name)}|${str(service)}`;
    if (!toolEntries.has(key)) {
      toolEntries.set(key, { tool: looseKey(name), service: looseKey(service) });
    }
  };
  for (const ev of state.events) {
    const d = ev.data || {};
    if (ev.type === "model_response" && Array.isArray(d.tool_calls)) {
      for (const tc of d.tool_calls) {
        if (tc && tc.name) addTool(tc.name, "");
      }
    } else if (ev.type === "policy_decision" || ev.type === "tool_result") {
      if (d.tool || d.service) addTool(d.tool || "", d.service || "");
    } else if (ev.type === "tool_error" && d.tool) {
      addTool(d.tool, "");
    }
  }
  const tools = Array.from(toolEntries.values());
  const signature = [
    run ? run.run_id : "",
    run ? run.status : "",
    activeAgent,
    ...tools.map((t) => `${t.tool}=${t.service}`),
  ].join("|");
  return { activeAgent, tools, signature };
}

function agentMatchesRun(agent, highlights) {
  const target = looseKey(highlights.activeAgent);
  if (!target) return false;
  return looseKey(agent.id) === target || looseKey(agent.name) === target;
}

function toolMatchesRun(tool, highlights) {
  const id = looseKey(tool.id);
  const name = looseKey(tool.name);
  if (!id && !name) return false;
  for (const seen of highlights.tools) {
    if (seen.tool && (seen.tool === id || seen.tool === name)) return true;
    if (id && seen.service && (seen.service === id || seen.service.startsWith(id))) return true;
    if (name && seen.service && (seen.service === name || seen.service.startsWith(name))) return true;
  }
  return false;
}

/* ------------------------------------------------------------------ */
/* Sidebar / provider / brief                                          */
/* ------------------------------------------------------------------ */

function renderScenarioList() {
  el.scenarioCount.textContent = state.scenarios.length
    ? `${state.scenarios.length} file${state.scenarios.length === 1 ? "" : "s"}`
    : "";
  const locked = controlsLocked() || state.authRequired;

  if (state.authRequired) {
    el.scenarioList.replaceChildren(
      h("p", { class: "side-placeholder", text: "Reopen the URL printed by rodent-harness ui to load scenarios." })
    );
    return;
  }
  if (state.scenariosLoading && !state.scenarios.length) {
    el.scenarioList.replaceChildren(h("p", { class: "side-placeholder", text: "Reading scenarios…" }));
    return;
  }
  if (state.scenariosError && !state.scenarios.length) {
    el.scenarioList.replaceChildren(h("p", { class: "side-placeholder is-error", text: "Scenarios unavailable. Retry the connection from the banner." }));
    return;
  }
  if (!state.scenarios.length) {
    el.scenarioList.replaceChildren(h("p", { class: "side-placeholder", text: "No scenarios found in the scenario root." }));
    return;
  }

  const nodes = [];
  for (const s of state.scenarios) {
    const selected = s.id === state.selectedScenarioId;
    const tags = [];
    if (s.demo_available === true) {
      const turns = numOrNull(s.demo_turns);
      tags.push(h("span", { class: "mini-tag mini-tag-demo", text: turns && turns > 0 ? `demo ×${turns}` : "demo" }));
    }
    if (liveCapable(s)) tags.push(h("span", { class: "mini-tag mini-tag-live", text: "live" }));

    const button = h(
      "button",
      {
        class: `scenario-btn${selected ? " is-selected" : ""}`,
        attrs: {
          type: "button",
          "aria-pressed": selected ? "true" : "false",
          title: selected ? "" : `Load ${s.title || s.id}`,
          ...(locked ? { "aria-disabled": "true" } : {}),
        },
        props: { disabled: locked },
        dataset: { scenarioId: s.id },
      },
      h(
        "span",
        { class: "scenario-btn-row" },
        h("span", { class: "scenario-btn-title", text: s.title || s.id }),
        h("span", { class: "scenario-btn-agent" }, icon("agent"), h("span", { class: "scenario-btn-agent-text", text: s.agent || "agent" }))
      ),
      h(
        "span",
        { class: "scenario-btn-row scenario-btn-meta" },
        h("span", { class: "scenario-btn-id", text: s.id }),
        h("span", { class: "scenario-tags" }, tags)
      )
    );
    button.addEventListener("click", () => {
      if (button.disabled) return;
      const wasFocused = document.activeElement === button;
      selectScenario(s.id);
      if (wasFocused) {
        const next = el.scenarioList.querySelector(".scenario-btn.is-selected");
        if (next) next.focus({ preventScroll: true });
      }
    });
    nodes.push(button);
  }
  el.scenarioList.replaceChildren(...nodes);
}

function renderProvider() {
  const s = selectedScenario();
  const avail = modeAvailability(s);
  const locked = controlsLocked() || state.authRequired;

  el.modeDemo.disabled = locked || !avail.demo;
  el.modeLive.disabled = locked || !avail.live;
  el.modeDemo.classList.toggle("is-active", state.mode === "demo");
  el.modeLive.classList.toggle("is-active", state.mode === "live");
  el.modeDemo.setAttribute("aria-pressed", state.mode === "demo" ? "true" : "false");
  el.modeLive.setAttribute("aria-pressed", state.mode === "live" ? "true" : "false");
  el.modeDemo.title = avail.demo
    ? ""
    : !s
      ? "Select a scenario first."
      : s.demo_available
        ? "Demo mode is disabled by the server."
        : "This scenario has no scripted demo turns.";
  el.modeLive.title = avail.live ? "" : `Live disabled: ${liveUnavailableReason(s)}.`;
  el.providerState.textContent = state.mode === "live" ? "Live" : "Demo";
  el.providerState.classList.toggle("is-live", state.mode === "live");

  const frag = document.createDocumentFragment();
  if (state.authRequired) {
    frag.appendChild(h("p", { class: "note-line", text: "Session locked. Reopen the printed URL to continue." }));
  } else if (!s) {
    frag.appendChild(
      h("p", {
        class: "note-line",
        text: state.scenariosLoading ? "Waiting for a scenario…" : "Select a scenario to configure the provider.",
      })
    );
  } else {
    if (locked) {
      frag.appendChild(h("p", { class: "note-line", text: "Provider is locked while a run is active." }));
    }
    if (avail.demo) {
      frag.appendChild(h("p", { class: "note-line", text: "Scripted demo turns — no API key or model cost." }));
    } else {
      frag.appendChild(
        h("p", {
          class: "note-line note-alert",
          text: s.demo_available === true ? "Demo disabled by the server." : "Demo disabled: this scenario has no scripted demo turns.",
        })
      );
    }
    if (liveCapable(s)) {
      if (!state.health && state.healthLoading) {
        frag.appendChild(h("p", { class: "note-line", text: "Checking live key availability…" }));
      } else if (avail.live) {
        const source = state.health && state.health.live_key_source ? str(state.health.live_key_source) : "server key";
        frag.appendChild(h("p", { class: "note-line note-ok" }, "Live ready · key from ", h("code", { text: source }), "."));
        if (state.mode === "live") {
          frag.appendChild(h("p", { class: "note-line", text: "Live calls are billed by your model provider." }));
        }
      } else if (!state.health) {
        frag.appendChild(h("p", { class: "note-line note-alert", text: "Live disabled: the playground API is unreachable." }));
      } else {
        const reason = liveUnavailableReason(s) || "no live API key found";
        frag.appendChild(h("p", { class: "note-line note-alert" }, `Live disabled: ${reason}`));
        if (state.health.live_key_available !== true) {
          frag.appendChild(
            h(
              "p",
              { class: "note-line" },
              "Add ",
              h("code", { text: "~/.config/rodent/opencode.key" }),
              " (mode 0600) or set ",
              h("code", { text: "$OPENCODE_API_KEY" }),
              "."
            )
          );
        }
      }
    } else {
      frag.appendChild(h("p", { class: "note-line", text: "Live disabled: no live provider is configured for this scenario." }));
    }
  }
  el.providerNote.replaceChildren(frag);
}

function renderSidebarStatus() {
  const health = state.health;
  const auth = state.authRequired;
  let lampClass = "lamp";
  let title = "Checking rodentd";
  let detail = "";
  let errText = "";

  if (auth) {
    lampClass += " is-down";
    title = "Session not authorized";
    detail = "Reopen the printed URL";
  } else if (health && daemonReachable()) {
    lampClass += " is-up";
    if (state.activeRunId) lampClass += " is-busy";
    title = "rodentd connected";
    detail = health.rodentd && health.rodentd.socket ? str(health.rodentd.socket) : "socket ready";
  } else if (health) {
    lampClass += " is-down";
    title = "rodentd unreachable";
    detail = health.rodentd && health.rodentd.socket ? str(health.rodentd.socket) : "";
    errText = health.rodentd && health.rodentd.error ? str(health.rodentd.error) : "";
  } else if (state.healthLoading) {
    lampClass += " is-checking";
    title = "Checking rodentd";
    detail = "";
  } else {
    lampClass += " is-down";
    title = "Playground API unreachable";
    detail = "";
    errText = state.healthError || "";
  }

  el.daemonLamp.className = lampClass;
  el.daemonTitle.textContent = title;
  el.daemonDetail.textContent = detail;
  el.daemonDetail.title = detail;
  el.daemonError.hidden = !errText;
  el.daemonError.textContent = errText;

  const busy = auth || state.healthLoading || state.retrying;
  el.retryHealth.disabled = busy;
  el.retryHealth.setAttribute("aria-busy", state.healthLoading || state.retrying ? "true" : "false");

  const version = health && health.version ? str(health.version) : "";
  el.appVersion.textContent = version ? (version.startsWith("v") ? version : `v${version}`) : "v—";
  el.appVersion.title = "rodent-harness version";
}

function syncTaskTextarea() {
  const s = selectedScenario();
  if (!s) {
    el.taskInput.value = "";
    delete el.taskInput.dataset.scenarioId;
    return;
  }
  if (el.taskInput.dataset.scenarioId !== s.id) {
    el.taskInput.value = taskForScenario(s);
    el.taskInput.dataset.scenarioId = s.id;
  }
}

function renderBrief() {
  if (state.authRequired) return;
  const s = selectedScenario();

  if (state.scenariosLoading && !state.scenarios.length) {
    el.briefLoading.hidden = false;
    el.briefEmpty.hidden = true;
    el.briefBody.hidden = true;
    return;
  }

  if (!s) {
    el.briefLoading.hidden = true;
    el.briefBody.hidden = true;
    el.briefEmpty.hidden = false;
    const hasError = !!state.scenariosError;
    const root = state.health && state.health.scenario_root ? str(state.health.scenario_root) : "";
    const title = hasError ? "Couldn't load scenarios" : "No scenarios found";
    const text = hasError
      ? errorMessage(state.scenariosError)
      : `The scenario registry${root ? ` at ${root}` : ""} is empty. Add a scenario file and retry.`;
    el.briefEmpty.className = "brief-state is-block";
    el.briefEmpty.replaceChildren(
      stateBlock({
        tone: hasError ? "error" : "warn",
        iconName: "folder",
        title,
        text,
        actions: [quietButton({ id: "brief-retry", label: "Retry connection", on: retryConnection })],
      })
    );
    return;
  }

  el.briefLoading.hidden = true;
  el.briefEmpty.hidden = true;
  el.briefEmpty.replaceChildren();
  el.briefEmpty.className = "brief-state is-block";
  el.briefBody.hidden = false;

  el.scenarioTitle.textContent = s.title || s.id;
  el.scenarioBlurb.textContent = s.blurb || "";
  el.scenarioBlurb.hidden = !s.blurb;
  const lesson = s.lesson ? str(s.lesson) : "";
  el.lessonStrip.hidden = !lesson;
  el.scenarioLesson.textContent = lesson;

  const chips = [
    h("span", { class: "meta-chip meta-chip-mono", attrs: { title: "Scenario ID" } }, icon("file"), h("span", { text: s.id })),
    h("span", { class: "meta-chip meta-chip-agent" }, icon("agent"), h("span", { text: `agent ${s.agent || "—"}` })),
    h("span", { class: "meta-chip meta-chip-model" }, icon("cpu"), h("span", { text: s.model || "model" })),
  ];
  el.scenarioMeta.replaceChildren(...chips);

  syncTaskTextarea();

  const tools = Array.isArray(s.tools) ? s.tools.filter((t) => t && typeof t === "object") : [];
  el.toolsCount.textContent = `${tools.length}`;
  if (tools.length) {
    const items = tools.map((tool) => {
      const name = tool.name ? str(tool.name) : "tool";
      const adapter = tool.adapter ? str(tool.adapter) : "adapter";
      return h(
        "li",
        { class: "tool-item", attrs: tool.description ? { title: str(tool.description) } : null },
        h(
          "div",
          { class: "tool-item-head" },
          h("span", { class: "tool-item-name", text: name }),
          h("span", { class: `adapter-badge adapter-${adapterClass(adapter)}`, text: adapter })
        ),
        h("div", { class: "tool-item-service", text: tool.service ? str(tool.service) : "service not listed" })
      );
    });
    el.toolList.replaceChildren(...items);
  } else {
    el.toolList.replaceChildren(h("li", { class: "expected-empty", text: "This scenario exposes no tools." }));
  }

  const expected = Array.isArray(s.expected) ? s.expected.filter((x) => x !== null && x !== undefined && String(x).trim() !== "") : [];
  if (expected.length) {
    el.expectedList.replaceChildren(...expected.map((item) => h("li", { text: str(item) })));
  } else {
    el.expectedList.replaceChildren(h("li", { class: "expected-empty", text: "No scripted outcome — watch the wire." }));
  }

  const limits = s.limits && typeof s.limits === "object" ? s.limits : {};
  const wall = numOrNull(limits.max_wall_seconds);
  const limitRows = [
    ["Turns", limits.max_turns !== undefined ? formatInt(limits.max_turns) : "—"],
    ["Tool calls", limits.max_tool_calls !== undefined ? formatInt(limits.max_tool_calls) : "—"],
    ["Tokens", limits.max_total_tokens !== undefined ? formatInt(limits.max_total_tokens) : "—"],
    ["Allowance", limits.max_allowance_usd !== undefined ? formatUSD(limits.max_allowance_usd) : "—"],
    ["Wall", wall !== null ? `${formatInt(wall)} s` : "—"],
  ];
  el.limitsList.replaceChildren(
    ...limitRows.map(([label, value]) =>
      h("div", { class: "limit-row" }, h("dt", { text: label }), h("dd", { text: value }))
    )
  );

  renderRunControls();
}

function runHintText() {
  if (state.authRequired) return "Session not authorized. Reopen the URL printed by rodent-harness ui.";
  if (state.runActionPending) return "Sending the run request to the harness…";
  if (state.activeRunId) {
    const stopRequested = state.cancelPending || !!(state.viewedRun && state.viewedRun.cancel_requested);
    return stopRequested
      ? "Stop requested. Waiting for the harness to write run_end."
      : "A run is active. Editing and history are locked until it finishes or is canceled.";
  }
  const s = selectedScenario();
  if (!s) return "Select a scenario to run.";
  if (state.healthLoading && !state.health) return "Checking health and rodentd…";
  if (!state.health) {
    return state.healthError
      ? "The playground API is unreachable. Retry the connection."
      : "Health check unavailable. Retry health.";
  }
  if (!daemonReachable()) return "rodentd is unreachable. Start it, then retry health.";
  const avail = modeAvailability(s);
  if (!avail[state.mode]) {
    if (state.mode === "live") return `Live is unavailable: ${liveUnavailableReason(s)}.`;
    return s.demo_available === true ? "Demo mode is disabled by the server." : "This scenario has no scripted demo turns.";
  }
  if (state.mode === "live") return "Live model — the API key stays server-side.";
  return "Scripted demo turns — no API key or model cost.";
}

function renderRunControls() {
  const s = selectedScenario();
  const avail = modeAvailability(s);
  const locked = controlsLocked() || state.authRequired;
  const pending = state.runActionPending;
  const active = !!state.activeRunId;
  const reachable = daemonReachable();
  const canRun = !state.authRequired && !!s && reachable && avail[state.mode] && !active && !pending;

  el.runButton.disabled = !canRun;
  el.runButton.classList.toggle("is-live", state.mode === "live");
  el.runButtonLabel.textContent = pending ? "Starting run…" : `Run ${state.mode}`;
  if (pending) el.runButton.setAttribute("aria-busy", "true");
  else el.runButton.removeAttribute("aria-busy");
  el.runButton.title = canRun ? "" : runHintText();

  el.resetTask.disabled = locked || !s;
  el.taskInput.disabled = locked || !s;

  const showCancel = active && !state.authRequired;
  el.cancelButton.hidden = !showCancel;
  if (showCancel) {
    const stopping = state.cancelPending || !!(state.viewedRun && state.viewedRun.cancel_requested);
    el.cancelButton.disabled = stopping;
    el.cancelButtonLabel.textContent = stopping ? "Stopping…" : "Cancel run";
    el.cancelButton.title = stopping ? "Waiting for the run to stop." : "Request cancellation of the active run.";
  }
  el.runHint.textContent = runHintText();

  const err = state.runActionError;
  if (err && !state.authRequired) {
    el.runActionError.hidden = false;
    el.runActionError.replaceChildren(
      icon("alert"),
      h(
        "div",
        { class: "inline-alert-body" },
        h("strong", { text: err.title || "Run request failed" }),
        ": ",
        h("span", { text: err.message || "" })
      )
    );
  } else {
    el.runActionError.hidden = true;
    el.runActionError.replaceChildren();
  }
}

function renderSidebarAll() {
  renderScenarioList();
  renderProvider();
  renderSidebarStatus();
}

/* ------------------------------------------------------------------ */
/* Notices / auth / topbar                                             */
/* ------------------------------------------------------------------ */

function retryButton(label = "Retry health", onClick = retryConnection, disabled = false) {
  return quietButton({ label, on: onClick, disabled });
}

function buildConnectionErrorBanner() {
  const busy = state.healthLoading || state.retrying;
  return h(
    "div",
    { class: "banner banner-error", attrs: { role: "alert" } },
    h("div", { class: "banner-icon", attrs: { "aria-hidden": "true" } }, icon("alert")),
    h(
      "div",
      { class: "banner-copy" },
      h("div", { class: "banner-title", text: "Playground API unreachable" }),
      h("p", { class: "banner-text", text: asSentence(state.healthError || "The local playground server did not answer") }),
      h(
        "div",
        { class: "banner-actions" },
        retryButton(state.retrying || state.healthLoading ? "Checking…" : "Retry health", retryConnection, busy)
      )
    )
  );
}

function buildDaemonBanner() {
  const rd = state.health && state.health.rodentd && typeof state.health.rodentd === "object" ? state.health.rodentd : {};
  const socket = rd.socket ? str(rd.socket) : "";
  const errText = rd.error
    ? str(rd.error)
    : socket
      ? `No answer from the daemon at ${socket}.`
      : "The daemon did not answer on its socket.";
  const uninitialized = isStateUninitialized();
  const busy = state.healthLoading || state.retrying;

  const commands = [];
  if (uninitialized) {
    commands.push(
      h(
        "span",
        { class: "command-group" },
        h("span", { class: "command-label", text: "Initialize" }),
        commandSnippet("rodent reset")
      )
    );
  }
  commands.push(
    h(
      "span",
      { class: "command-group" },
      h("span", { class: "command-label", text: uninitialized ? "Then start" : "Start daemon" }),
      commandSnippet("rodentd &")
    )
  );

  return h(
    "div",
    { class: "banner banner-warn", attrs: { role: "alert" } },
    h("div", { class: "banner-icon", attrs: { "aria-hidden": "true" } }, icon("terminal")),
    h(
      "div",
      { class: "banner-copy" },
      h("div", { class: "banner-title", text: "rodentd is not reachable" }),
      h(
        "p",
        { class: "banner-text" },
        `${asSentence(errText)} Run the command from the repo root in a terminal — the browser never starts the daemon — then retry health.`
      ),
      h(
        "div",
        { class: "banner-actions" },
        commands,
        retryButton(busy ? "Checking…" : "Retry health", retryConnection, busy)
      )
    )
  );
}

function buildScenariosErrorBanner() {
  const busy = state.healthLoading || state.retrying;
  return h(
    "div",
    { class: "banner banner-error", attrs: { role: "alert" } },
    h("div", { class: "banner-icon", attrs: { "aria-hidden": "true" } }, icon("folder")),
    h(
      "div",
      { class: "banner-copy" },
      h("div", { class: "banner-title", text: "Scenarios unavailable" }),
      h("p", { class: "banner-text", text: asSentence(errorMessage(state.scenariosError)) }),
      h(
        "div",
        { class: "banner-actions" },
        retryButton(busy ? "Checking…" : "Retry connection", retryConnection, busy)
      )
    )
  );
}

function renderNotices() {
  if (state.authRequired) {
    el.notices.hidden = true;
    el.notices.replaceChildren();
    return;
  }
  el.notices.hidden = false;
  const nodes = [];
  if (state.healthError) {
    nodes.push(buildConnectionErrorBanner());
  } else if (state.health && state.health.rodentd && state.health.rodentd.reachable !== true) {
    nodes.push(buildDaemonBanner());
  }
  if (!state.healthError && state.scenariosError) {
    nodes.push(buildScenariosErrorBanner());
  }
  el.notices.replaceChildren(...nodes);
}

function updateDocumentTitle() {
  let title = "rodent playground";
  if (state.authRequired) {
    title = "Session not authorized · rodent playground";
  } else if (state.viewedRun) {
    const run = state.viewedRun;
    const meta = runStatusMeta(run, { canceling: state.cancelPending });
    const scenario = run.scenario_title || (scenarioById(run.scenario_id) && scenarioById(run.scenario_id).title) || run.scenario_id || "Run";
    title = `${meta.label} · ${scenario} · rodent playground`;
  } else {
    const s = selectedScenario();
    if (s) title = `${s.title || s.id} · rodent playground`;
  }
  document.title = title;
}

function renderTopbar() {
  el.runStateStamp.replaceChildren();
  el.runModeTag.hidden = true;
  el.pollIndicator.hidden = true;
  el.pollIndicator.classList.remove("is-error");
  el.topbarLogBtn.disabled = state.authRequired;
  el.topbarCancelBtn.hidden = true;

  if (state.authRequired) {
    el.runStateTitle.textContent = "Session not authorized";
    el.runStateSub.textContent = "Reopen the URL printed by rodent-harness ui to start a new session.";
    updateDocumentTitle();
    return;
  }

  if (state.activeRunId) {
    const stopping = state.cancelPending || !!(state.viewedRun && state.viewedRun.cancel_requested);
    el.topbarCancelBtn.hidden = false;
    el.topbarCancelBtn.disabled = stopping;
    el.topbarCancelLabel.textContent = stopping ? "Stopping…" : "Cancel";
  }

  if (state.viewedRunError) {
    el.runStateTitle.textContent = "Run unavailable";
    el.runStateSub.textContent = `Could not open the run: ${errorMessage(state.viewedRunError)}`;
    updateDocumentTitle();
    return;
  }

  if (state.viewedRunLoading && !state.viewedRun) {
    el.runStateTitle.textContent = "Opening run";
    el.runStateSub.textContent = "Loading the run record and transcript events…";
    updateDocumentTitle();
    return;
  }

  const run = state.viewedRun;
  if (run) {
    const active = state.activeRunId === run.run_id && run.status === "running";
    const meta = runStatusMeta(run, { canceling: state.cancelPending });
    const sc = scenarioById(run.scenario_id);
    el.runStateTitle.textContent = run.scenario_title || (sc && sc.title) || run.scenario_id || "Run";
    el.runStateStamp.appendChild(stamp(meta.kind, meta.label, meta.icon, { small: true }));
    if (run.mode) {
      const m = run.mode === "live" ? "live" : "demo";
      el.runModeTag.hidden = false;
      el.runModeTag.className = `mode-tag mode-tag-${m}`;
      el.runModeTag.textContent = m;
    }
    const who = [run.agent, run.model].filter(Boolean).map(str).join(" · ");
    if (run.status === "running") {
      const bits = [];
      if (who) bits.push(who);
      if (state.cancelPending || run.cancel_requested) bits.push("stop requested, waiting for the harness to close the run");
      else bits.push(active ? "streaming events as the harness records them" : "run in progress");
      el.runStateSub.textContent = bits.join(" · ");
    } else {
      const when = run.ended_at || run.started_at;
      el.runStateSub.textContent = [meta.title, who, when ? formatDateTime(when) : ""].filter(Boolean).join(" · ");
    }
    if (run.status === "running" && (state.polling || state.pollError)) {
      const failing = !!state.pollError;
      el.pollIndicator.hidden = false;
      el.pollIndicator.classList.toggle("is-error", failing);
      el.pollIndicatorText.textContent = failing
        ? "Tail interrupted · retrying"
        : run.cancel_requested
          ? "Live tail · stopping"
          : "Live tail · 400 ms";
    }
    updateDocumentTitle();
    return;
  }

  const s = selectedScenario();
  if (state.healthError) {
    el.runStateTitle.textContent = "Connection lost";
    el.runStateSub.textContent = "Playground API unreachable. Retry the connection from the banner above.";
  } else if (state.scenariosLoading && !state.scenarios.length) {
    el.runStateTitle.textContent = "Opening bench";
    el.runStateSub.textContent = "Loading health and scenarios…";
  } else if (s) {
    el.runStateTitle.textContent = "Bench idle";
    el.runStateSub.textContent = `${s.title || s.id} is loaded. Review the brief, then press Run ${state.mode}.`;
    const m = state.mode === "live" ? "live" : "demo";
    el.runModeTag.hidden = false;
    el.runModeTag.className = `mode-tag mode-tag-${m}`;
    el.runModeTag.textContent = m;
  } else {
    el.runStateTitle.textContent = "Bench idle";
    el.runStateSub.textContent = state.scenariosError
      ? "Scenarios could not be loaded. Retry the connection above."
      : "No scenario is loaded yet.";
  }
  updateDocumentTitle();
}

function renderAuthRequired() {
  el.authPanel.hidden = false;
  el.benchContent.hidden = true;
  el.notices.hidden = true;
  el.notices.replaceChildren();
  renderSidebarAll();
  renderTopbar();
  renderRunControls();
}

/* ------------------------------------------------------------------ */
/* Timeline rendering                                                  */
/* ------------------------------------------------------------------ */

function replaceTimelineContent(...nodes) {
  replacePreserving(el.timelineContent, () => {
    el.timelineContent.replaceChildren(...nodes);
  });
}

function buildRouteNode(kind, iconName, title, sub) {
  return h(
    "div",
    { class: `route-node route-node-${kind}` },
    h("span", { class: "route-node-icon" }, icon(iconName)),
    h("span", { class: "route-node-copy" }, h("span", { class: "route-node-title", text: title }), h("span", { class: "route-node-sub", text: sub }))
  );
}

function buildTimelineEmpty() {
  return h(
    "div",
    { class: "timeline-empty" },
    h(
      "div",
      { class: "route-diagram", attrs: { "aria-hidden": "true" } },
      buildRouteNode("model", "cpu", "Model", "asks for a tool"),
      h("span", { class: "route-arrow" }, icon("arrow-right")),
      buildRouteNode("policy", "shield", "Policy", "allows or blocks"),
      h("span", { class: "route-arrow" }, icon("arrow-right")),
      buildRouteNode("tool", "tool", "Tool", "runs only on allow")
    ),
    h("h3", { class: "empty-title", text: "No packets yet" }),
    h(
      "p",
      { class: "empty-text" },
      "Press ",
      h("strong", { text: `Run ${state.mode}` }),
      " to open a run. Each model turn, verdict stamp, trace layer, and adapter result lands here as it happens."
    ),
    h("p", { class: "empty-caption", text: "Nothing runs until you ask. Past runs stay in the Run log." })
  );
}

function buildTimelineLoading() {
  return h(
    "div",
    { class: "timeline-loading", attrs: { role: "status" } },
    h("span", { class: "spinner", attrs: { "aria-hidden": "true" } }),
    h(
      "div",
      {},
      h("p", { class: "state-title", text: "Opening run…" }),
      h("p", {
        class: "state-text",
        text: state.viewedRunId ? `Loading the transcript record for ${state.viewedRunId}.` : "Waiting for the transcript.",
      })
    )
  );
}

function buildRunStrip(run, start) {
  const startObj = start && typeof start === "object" ? start : {};
  const runObj = run && typeof run === "object" ? run : {};
  const runId = str(runObj.run_id || startObj.run_id || state.viewedRunId || "run");
  const labels = startObj.labels && typeof startObj.labels === "object" ? startObj.labels : {};
  const mode = str(runObj.mode || labels.mode || "demo").toLowerCase() === "live" ? "live" : "demo";
  const agent = str(runObj.agent || startObj.agent);
  const model = str(runObj.model || startObj.model);
  const baseUrl = str(runObj.base_url || startObj.base_url);
  const task = str(runObj.task || startObj.task);
  const startedAt = runObj.started_at || (startObj.user_agent ? "" : "");

  const top = h(
    "div",
    { class: "run-strip-top" },
    h("span", { class: "run-strip-id", attrs: { title: `Run ID: ${runId}` } }, icon("route"), h("span", { text: runId })),
    modeTag(mode, { small: true }),
    h("span", { class: "run-strip-time", text: formatDateTime(startedAt) })
  );
  const sub = h("div", { class: "run-strip-sub" });
  if (agent) sub.appendChild(h("span", { class: "run-strip-item" }, icon("agent"), h("span", { text: agent })));
  if (model) sub.appendChild(h("span", { class: "run-strip-item" }, icon("cpu"), h("span", { text: model })));
  if (baseUrl) sub.appendChild(h("span", { class: "run-strip-item run-strip-url", text: baseUrl }));

  const strip = h("div", { class: "run-strip" }, top);
  if (sub.childNodes.length) strip.appendChild(sub);
  if (task) strip.appendChild(h("p", { class: "run-strip-task", attrs: { title: task }, text: `Task: ${task}` }));
  return strip;
}

function buildTurnCard(turn, run, serviceMap, arrivals) {
  const responses = turn.responses;
  const requestedCount = turn.order.length;
  const isFinal =
    responses.length > 0 &&
    responses.every((r) => !Array.isArray(r.tool_calls) || r.tool_calls.length === 0) &&
    requestedCount === 0;

  let latency = 0;
  let hasLatency = false;
  let prompt = 0;
  let completion = 0;
  let tokens = 0;
  let hasTokens = false;
  let cost = 0;
  let hasCost = false;

  for (const r of responses) {
    const lat = numOrNull(r.latency_ms);
    if (lat !== null) {
      latency += lat;
      hasLatency = true;
    }
    const usage = r.usage && typeof r.usage === "object" ? r.usage : null;
    if (usage) {
      const pt = numOrNull(usage.prompt_tokens);
      const ct = numOrNull(usage.completion_tokens);
      const tt = numOrNull(usage.total_tokens);
      if (pt !== null || ct !== null || tt !== null) {
        hasTokens = true;
        prompt += pt || 0;
        completion += ct || 0;
        tokens += tt !== null ? tt : (pt || 0) + (ct || 0);
      }
      const c = numOrNull(usage.cost);
      if (c !== null) {
        cost += c;
        hasCost = true;
      }
    }
  }

  const contentParts = responses
    .map((r) => (typeof r.content === "string" ? r.content : r.content !== null && r.content !== undefined ? str(r.content) : ""))
    .filter((s) => s.trim() !== "");
  const contentText = contentParts.join("\n\n");
  const modelName = str((run && run.model) || "model");

  const metaItems = [];
  if (hasLatency) {
    metaItems.push(
      h("span", { class: "turn-meta-item", attrs: { title: "Model latency" } }, icon("clock"), h("span", { text: `${formatInt(latency)} ms` }))
    );
  }
  if (hasTokens) {
    metaItems.push(
      h(
        "span",
        { class: "turn-meta-item", attrs: { title: `Prompt ${formatInt(prompt)} · completion ${formatInt(completion)} tokens` } },
        icon("activity"),
        h("span", { text: `${formatInt(tokens)} tok` })
      )
    );
  }
  if (hasCost) {
    metaItems.push(
      h("span", { class: "turn-meta-item", attrs: { title: "Model cost for this turn" } }, icon("info"), h("span", { text: formatUSD(cost) }))
    );
  }

  const classes = ["turn-card"];
  if (isFinal) classes.push("is-final");
  if (arrivals.turnKeys.has(turn.key)) classes.push("is-new");

  const title = isFinal ? "Final answer" : turn.turn > 0 ? `Turn ${turn.turn}` : "Model turn";
  const card = h(
    "article",
    { class: classes.join(" ") },
    h(
      "div",
      { class: "turn-head" },
      h(
        "div",
        { class: "turn-head-left" },
        h("span", { class: `turn-icon${isFinal ? " is-final" : ""}`, attrs: { "aria-hidden": "true" } }, icon(isFinal ? "check" : "cpu")),
        h("h3", { class: "turn-title", text: title }),
        h("span", { class: "model-badge", attrs: { title: `Model: ${modelName}` } }, icon("cpu"), h("span", { text: modelName }))
      ),
      metaItems.length ? h("div", { class: "turn-meta" }, metaItems) : null
    )
  );

  if (contentText) {
    card.appendChild(h("div", { class: "turn-text", text: contentText }));
  }

  if (requestedCount > 0) {
    card.appendChild(
      h(
        "div",
        { class: "calls-summary" },
        icon("tool"),
        h("span", { text: `${requestedCount} tool call${requestedCount === 1 ? "" : "s"} requested` })
      )
    );
    const list = h("div", { class: "call-list" });
    for (const id of turn.order) {
      const call = turn.calls.get(id);
      if (call) list.appendChild(buildCallCard(call, serviceMap, arrivals));
    }
    card.appendChild(list);
  }

  return card;
}

function buildLayerChip(step) {
  const layer = layerMeta(step && step.layer);
  const status = normalizeStepStatus(step && step.status);
  const classes = ["layer-chip", `layer-${layer.cls}`];
  if (status === "deny") classes.push("is-deny");
  else if (status === "info") classes.push("is-info");
  const iconName = status === "ok" ? "check" : status === "deny" ? "x" : "info";
  return h(
    "span",
    { class: classes.join(" "), attrs: { role: "listitem", title: step && step.title ? str(step.title) : layer.label } },
    icon(iconName),
    h("span", { text: layer.label }),
    h("span", { class: "sr-only", text: `: ${status}` })
  );
}

function endpointLabel(ep) {
  if (!ep || typeof ep !== "object") return "endpoint";
  const name = str(ep.name || ep.fqdn || ep.id || "endpoint");
  const ip = str(ep.ip);
  const port = numOrNull(ep.port);
  if (ip) return `${name} (${ip}${port !== null && port > 0 ? `:${port}` : ""})`;
  return name;
}

function buildTraceStep(step) {
  const layer = layerMeta(step && step.layer);
  const status = normalizeStepStatus(step && step.status);
  const statusWord = status === "ok" ? "ok" : status === "deny" ? "deny" : "info";
  const statusIcon = status === "ok" ? "check" : status === "deny" ? "x" : "info";
  const head = h(
    "div",
    { class: "trace-step-head" },
    h("span", { class: `layer-tag layer-${layer.cls}`, text: layer.label }),
    h("span", { class: `step-status is-${statusWord}` }, icon(statusIcon), h("span", { text: statusWord })),
    h("span", { class: "step-title", text: step && step.title ? str(step.title) : layer.label })
  );
  const item = h("li", { class: "trace-step" }, head);
  if (step && step.detail) item.appendChild(h("p", { class: "step-detail", text: str(step.detail) }));

  const metaItems = [];
  if (step && step.chain) metaItems.push(["chain", str(step.chain)]);
  if (step && step.lan_id) metaItems.push(["lan", str(step.lan_id)]);
  if (step && step.rule_id) metaItems.push(["rule", str(step.rule_id)]);
  if (step && step.default_deny) metaItems.push(["policy", "default deny"]);
  if (metaItems.length) {
    item.appendChild(
      h(
        "div",
        { class: "step-meta" },
        metaItems.map(([label, value]) =>
          h("span", { class: "step-meta-item" }, h("span", { text: `${label}:` }), h("span", { class: "mono", text: value }))
        )
      )
    );
  }

  if (step && Array.isArray(step.eval) && step.eval.length) {
    const block = h("div", { class: "eval-block" }, h("div", { class: "eval-title", text: `Rule evaluations · ${step.eval.length}` }));
    const list = h("ol", { class: "eval-list" });
    for (const rawEv of step.eval) {
      const ev = rawEv && typeof rawEv === "object" ? rawEv : {};
      const resultRaw = str(ev.result || "unknown").toLowerCase();
      const resultCls = resultRaw === "match" ? "eval-match" : resultRaw === "disabled" ? "eval-disabled" : "eval-no-match";
      const main = h("span", { class: "eval-main" });
      if (ev.rule_id) main.appendChild(h("span", { class: "eval-rule", text: str(ev.rule_id) }));
      if (ev.action) main.appendChild(h("span", { class: "eval-action", text: str(ev.action) }));
      if (ev.match) main.appendChild(h("span", { class: "eval-match-text", text: str(ev.match) }));
      const asideText = ev.note ? `${str(ev.note)}${ev.reason ? ` · ${str(ev.reason)}` : ""}` : ev.reason ? `reason: ${str(ev.reason)}` : "";
      list.appendChild(
        h(
          "li",
          { class: "eval-row" },
          h("span", { class: `eval-verdict ${resultCls}`, text: resultRaw }),
          main,
          asideText ? h("span", { class: "eval-aside", text: asideText }) : null
        )
      );
    }
    block.appendChild(list);
    item.appendChild(block);
  }
  return item;
}

function buildTraceDetails(call, trace, steps) {
  const key = `trace:${call.key}`;
  const details = h("details", { class: "disclosure trace-details", dataset: { detailKey: key } });
  details.appendChild(
    h(
      "summary",
      { class: "disclosure-summary", dataset: { focusKey: key } },
      h("span", { class: "disclosure-chev", attrs: { "aria-hidden": "true" } }, icon("chevron")),
      h("span", { text: "Trace detail" }),
      h("span", { class: "summary-meta", text: `${steps.length} step${steps.length === 1 ? "" : "s"}` })
    )
  );
  const body = h("div", { class: "disclosure-body" });
  const src = trace.src && typeof trace.src === "object" ? trace.src : {};
  const dst = trace.dst && typeof trace.dst === "object" ? trace.dst : {};
  body.appendChild(
    h(
      "div",
      { class: "trace-route" },
      h("span", { text: endpointLabel(src) }),
      icon("arrow-right"),
      h("span", { text: endpointLabel(dst) })
    )
  );

  const facts = h("div", { class: "trace-facts" });
  const addFact = (label, value) => {
    if (value === null || value === undefined || value === "") return;
    facts.appendChild(h("span", { class: "fact-pill", text: `${label} ${str(value)}` }));
  };
  addFact("proto", trace.protocol);
  addFact("link", trace.link_id);
  addFact("path", trace.path);
  addFact("pkts", numOrNull(trace.packets) !== null ? formatInt(trace.packets) : null);
  addFact("req", numOrNull(trace.bytes_req) !== null ? formatBytes(trace.bytes_req) : null);
  addFact("resp", numOrNull(trace.bytes_resp) !== null ? formatBytes(trace.bytes_resp) : null);
  if (numOrNull(trace.ttl_start) !== null || numOrNull(trace.ttl_end) !== null) {
    addFact("ttl", `${trace.ttl_start !== undefined ? str(trace.ttl_start) : "?"} → ${trace.ttl_end !== undefined ? str(trace.ttl_end) : "?"}`);
  }
  if (facts.childNodes.length) body.appendChild(facts);

  if (steps.length) {
    const list = h("ol", { class: "trace-steps" });
    for (const step of steps) list.appendChild(buildTraceStep(step && typeof step === "object" ? step : {}));
    body.appendChild(list);
  }
  details.appendChild(body);
  return details;
}

function buildRejectedStage(call, arrivals) {
  const ie = call.inputError || {};
  const code = ie.error ? str(ie.error) : "input_error";
  const message = ie.message ? str(ie.message) : "The arguments could not be accepted.";
  const animated = arrivals.stampKeys.has(`${call.key}:policy`);
  return h(
    "div",
    { class: "stage" },
    h("span", { class: "stage-node is-warn", attrs: { "aria-hidden": "true" } }, icon("alert")),
    h(
      "div",
      { class: "stage-body" },
      h("div", { class: "line-row" }, stamp("warn", "INPUT REJECTED", "alert", { animate: animated })),
      h("p", { class: "stage-line is-warn", text: "Input rejected · no network request" }),
      h("p", {
        class: "stage-detail",
        text: "The harness rejected this call before policy evaluation, so there is no trace and the adapter never ran.",
      }),
      h("div", { class: "policy-meta" }, codeChip(code, "warn")),
      h("p", { class: "policy-summary", text: message })
    )
  );
}

function buildPolicyStage(call, verdict, arrivals, serviceMap) {
  const policy = call.policy;
  const complete = call.complete;
  const body = h("div", { class: "stage-body" });
  let nodeClass = "is-pending";
  let nodeIcon = "shield";

  if (policy) {
    const allowed = verdict === "allow";
    nodeClass = allowed ? "is-ok" : "is-deny";
    nodeIcon = allowed ? "shield" : "ban";
    const animated = arrivals.stampKeys.has(`${call.key}:policy`);
    body.appendChild(
      h("div", { class: "line-row" }, stamp(allowed ? "allow" : "deny", allowed ? "ALLOW" : "DENY", allowed ? "check" : "x", { animate: animated }))
    );
    const metaRow = h("div", { class: "policy-meta" });
    if (policy.code) metaRow.appendChild(codeChip(str(policy.code), allowed ? "allow" : "deny"));
    else if (policy.verdict) metaRow.appendChild(metaKV("verdict", policy.verdict));
    if (policy.flow_id) metaRow.appendChild(metaKV("flow", policy.flow_id));
    const rules = deriveRules((complete && complete.trace) || policy.trace || null);
    if (rules.length) metaRow.appendChild(metaKV(rules.length === 1 ? "rule" : "rules", rules.map(formatRuleLabel).join(" → ")));
    const latency = numOrNull(policy.latency_ms);
    if (latency !== null) metaRow.appendChild(metaKV("latency", `${formatInt(latency)} ms`));
    if (metaRow.childNodes.length) body.appendChild(metaRow);

    const toolName = str(
      (call.requested && call.requested.name) || policy.tool || (call.result && call.result.tool) || (call.inputError && call.inputError.tool) || "The tool"
    );
    const service = str(policy.service || (call.result && call.result.service) || (call.complete && call.complete.service) || serviceMap.get(toolName) || "");
    const summary =
      policy.trace && policy.trace.summary
        ? str(policy.trace.summary)
        : allowed
          ? `${toolName} was authorized${service ? ` to reach ${service}` : ""}.`
          : `${toolName} was blocked before any adapter ran.`;
    body.appendChild(h("p", { class: "policy-summary", text: summary }));

    if (complete) {
      if (complete.ok === false) {
        body.appendChild(
          h(
            "span",
            { class: "complete-line is-error" },
            icon("alert"),
            h("span", { text: "Flow completion failed" }),
            complete.error ? h("code", { text: truncateText(oneLine(complete.error), 120) }) : null
          )
        );
      } else {
        const t = complete.trace && typeof complete.trace === "object" ? complete.trace : null;
        const v = t && t.verdict ? str(t.verdict) : complete.verdict ? str(complete.verdict) : "delivered";
        const c = t && t.code ? str(t.code) : complete.code ? str(complete.code) : "DELIVERED";
        const lat = numOrNull(complete.latency_ms);
        body.appendChild(
          h(
            "span",
            { class: "complete-line" },
            icon("check"),
            h("span", { text: "Flow completed" }),
            h("code", { text: `${v} · ${c}` }),
            lat !== null ? h("span", { class: "mono", text: `· ${formatInt(lat)} ms` }) : null
          )
        );
      }
    }
  } else if (call.result) {
    const allowed = call.result.allowed !== false;
    nodeClass = allowed ? "is-ok" : "is-deny";
    nodeIcon = allowed ? "shield" : "ban";
    body.appendChild(
      h("div", { class: "line-row" }, stamp(allowed ? "allow" : "deny", allowed ? "ALLOW" : "DENY", allowed ? "check" : "x"))
    );
    const metaRow = h("div", { class: "policy-meta" });
    metaRow.appendChild(codeChip(call.result.code ? str(call.result.code) : allowed ? "AUTHORIZED" : "DENIED", allowed ? "allow" : "deny"));
    if (call.result.flow_id) metaRow.appendChild(metaKV("flow", call.result.flow_id));
    body.appendChild(metaRow);
    body.appendChild(h("p", { class: "policy-summary", text: "Decision inferred from the tool result; no policy_decision event was recorded." }));
  } else {
    body.appendChild(h("p", { class: "stage-line is-muted", text: "Awaiting policy decision…" }));
    body.appendChild(h("p", { class: "stage-detail", text: "The network checks the route and rules before any adapter can run." }));
  }

  return h(
    "div",
    { class: "stage" },
    h("span", { class: `stage-node ${nodeClass}`, attrs: { "aria-hidden": "true" } }, icon(nodeIcon)),
    body
  );
}

function buildTraceStage(call, verdict, trace) {
  const body = h("div", { class: "stage-body" });
  let nodeClass = verdict === "deny" ? "is-deny" : "is-ok";
  if (trace) {
    const steps = Array.isArray(trace.steps) ? trace.steps.filter((s) => s && typeof s === "object") : [];
    if (steps.length) {
      const chips = h("div", { class: "layer-chips", attrs: { role: "list", "aria-label": "Trace layers in order" } });
      for (const step of steps) chips.appendChild(buildLayerChip(step));
      body.appendChild(chips);
      body.appendChild(buildTraceDetails(call, trace, steps));
    } else {
      body.appendChild(h("p", { class: "stage-detail", text: "The trace payload has no layer steps." }));
      nodeClass = "is-info";
    }
  } else if (call.policy) {
    nodeClass = "is-info";
    body.appendChild(h("p", { class: "stage-detail", text: "The decision is recorded, but no network trace payload is attached to this event." }));
  } else {
    nodeClass = "is-info";
    body.appendChild(h("p", { class: "stage-detail", text: "No network trace payload was recorded." }));
  }
  return h(
    "div",
    { class: "stage" },
    h("span", { class: `stage-node ${nodeClass}`, attrs: { "aria-hidden": "true" } }, icon("layers")),
    body
  );
}

function buildOutputDetails(call, output, outputBytes, label) {
  const key = `output:${call.key}`;
  let text;
  if (typeof output === "string") text = output;
  else if (output === null || output === undefined) text = "(no output recorded)";
  else {
    try {
      text = JSON.stringify(output, null, 2);
    } catch {
      text = String(output);
    }
  }
  if (!text) text = "(no output recorded)";
  const empty = text === "(no output recorded)";
  const meta = numOrNull(outputBytes) !== null ? formatBytes(outputBytes) : `${text.length} chars`;
  return h(
    "details",
    { class: "disclosure output-details", dataset: { detailKey: key } },
    h(
      "summary",
      { class: "disclosure-summary", dataset: { focusKey: key } },
      h("span", { class: "disclosure-chev", attrs: { "aria-hidden": "true" } }, icon("chevron")),
      h("span", { text: label }),
      h("span", { class: "summary-meta", text: meta })
    ),
    h("div", { class: "disclosure-body" }, h("pre", { class: `output-pre${empty ? " empty" : ""}`, text }))
  );
}

function buildAdapterStage(call, verdict) {
  const result = call.result;
  const complete = call.complete;
  const body = h("div", { class: "stage-body" });
  let nodeClass = "is-pending";
  let nodeIcon = "tool";

  if (result) {
    const notExecuted = result.allowed === false || result.executed === false;
    if (notExecuted) {
      nodeClass = "is-deny";
      nodeIcon = "ban";
      body.appendChild(h("p", { class: "stage-line is-deny" }, h("strong", { text: "Blocked before adapter" }), " · not executed"));
      body.appendChild(
        h("p", {
          class: "stage-detail",
          text: "The adapter never ran. Policy stopped this call, so there was no tool side effect.",
        })
      );
      const meta = h("div", { class: "policy-meta" });
      if (result.code) meta.appendChild(codeChip(str(result.code), "deny"));
      meta.appendChild(metaKV("executed", "false"));
      if (result.flow_id) meta.appendChild(metaKV("flow", result.flow_id));
      body.appendChild(meta);
    } else {
      const toolOk = result.tool_ok === true ? true : result.tool_ok === false ? false : null;
      const isErr = toolOk === false;
      nodeClass = isErr ? "is-deny" : toolOk === true ? "is-ok" : "is-info";
      nodeIcon = isErr ? "alert" : toolOk === true ? "check" : "tool";
      const first = `executed · ${toolOk === true ? "ok" : toolOk === false ? "tool error" : "outcome unknown"}`;
      const extras = [];
      if (numOrNull(result.output_bytes) !== null) extras.push(formatBytes(result.output_bytes));
      if (numOrNull(result.exec_ms) !== null) extras.push(`${formatInt(result.exec_ms)} ms`);
      body.appendChild(
        h(
          "p",
          { class: `stage-line ${isErr ? "is-deny" : "is-allow"}` },
          h("strong", { text: first }),
          extras.length ? ` · ${extras.join(" · ")}` : ""
        )
      );
      if (result.summary) body.appendChild(h("p", { class: "adapter-detail", text: str(result.summary) }));
      if (result.error) {
        body.appendChild(buildInlineAlert({ tone: "danger", iconName: "alert", strong: "Adapter error", text: str(result.error) }));
      }
      if (result.completion_error) {
        body.appendChild(
          buildInlineAlert({
            tone: "danger",
            iconName: "alert",
            strong: "Completion failed after the adapter ran",
            text: `/v1/complete failed: ${str(result.completion_error)}. The adapter already executed, so a tool side effect may exist.`,
          })
        );
      } else if (complete && complete.ok === false && complete.error && !result.error) {
        body.appendChild(
          buildInlineAlert({
            tone: "danger",
            iconName: "alert",
            strong: "Completion failed after the adapter ran",
            text: `/v1/complete failed: ${str(complete.error)}. The adapter already executed, so a tool side effect may exist.`,
          })
        );
      }
    }

    if (result.output !== undefined || result.output_bytes !== undefined) {
      const label = notExecuted
        ? "Denial payload returned to the model"
        : result.tool_ok === false || result.completion_error
          ? "Adapter output"
          : "Output preview";
      body.appendChild(buildOutputDetails(call, result.output, result.output_bytes, label));
    }
  } else if (verdict === "deny") {
    nodeClass = "is-deny";
    nodeIcon = "ban";
    body.appendChild(h("p", { class: "stage-line is-deny", text: "Blocked by policy · not executed" }));
    body.appendChild(h("p", { class: "stage-detail", text: "Waiting for the denial result record. The adapter never runs after a DENY." }));
  } else if (verdict === "allow") {
    body.appendChild(h("p", { class: "stage-line is-muted", text: "Policy allowed the call · awaiting adapter result…" }));
    body.appendChild(h("p", { class: "stage-detail", text: "The adapter runs only after an ALLOW decision." }));
  } else if (verdict === "input_error") {
    body.appendChild(h("p", { class: "stage-line is-muted", text: "Adapter never ran · input rejected." }));
  } else {
    body.appendChild(h("p", { class: "stage-line is-muted", text: "Adapter idle" }));
    body.appendChild(h("p", { class: "stage-detail", text: "It will run only if policy allows this call." }));
  }

  return h(
    "div",
    { class: "stage" },
    h("span", { class: `stage-node ${nodeClass}`, attrs: { "aria-hidden": "true" } }, icon(nodeIcon)),
    body
  );
}

function buildCallCard(call, serviceMap, arrivals) {
  const toolName = str(
    (call.requested && call.requested.name) ||
      (call.policy && call.policy.tool) ||
      (call.result && call.result.tool) ||
      (call.inputError && call.inputError.tool) ||
      "unknown_tool"
  );
  const service = str(
    (call.policy && call.policy.service) ||
      (call.result && call.result.service) ||
      (call.complete && call.complete.service) ||
      serviceMap.get(toolName) ||
      ""
  );
  const verdict = deriveCallVerdict(call);
  const effectiveTrace =
    (call.complete && call.complete.trace && typeof call.complete.trace === "object" ? call.complete.trace : null) ||
    (call.policy && call.policy.trace && typeof call.policy.trace === "object" ? call.policy.trace : null) ||
    null;
  const isInputError = verdict === "input_error";
  const callClass =
    verdict === "allow" ? "is-allow" : verdict === "deny" ? "is-deny" : verdict === "input_error" ? "is-rejected" : "is-pending";

  const card = h("article", { class: `call-card ${callClass}` });
  card.appendChild(
    h(
      "div",
      { class: "call-head" },
      h(
        "div",
        { class: "call-head-left" },
        h("span", { class: "call-glyph", attrs: { "aria-hidden": "true" } }, icon(isInputError ? "alert" : verdict === "deny" ? "ban" : "tool")),
        h("h4", { class: "call-name", text: toolName }),
        service ? h("span", { class: "call-service", text: service }) : null
      ),
      h("span", { class: "call-id", attrs: { title: `Tool call ID: ${call.id}` }, text: `call ${call.id}` })
    )
  );

  card.appendChild(
    h(
      "div",
      { class: "args-block" },
      h("span", { class: "args-label", text: "Arguments" }),
      h("pre", { class: "args-preview", text: formatArgsPreview(call.requested ? call.requested.arguments : null) })
    )
  );

  const route = h("div", { class: "call-route" });
  if (isInputError) {
    route.appendChild(buildRejectedStage(call, arrivals));
  } else {
    route.appendChild(buildPolicyStage(call, verdict, arrivals, serviceMap));
    if (call.policy || call.complete || effectiveTrace) {
      route.appendChild(buildTraceStage(call, verdict, effectiveTrace));
    }
    route.appendChild(buildAdapterStage(call, verdict));
  }
  card.appendChild(route);
  return card;
}

function buildRunEndCard(data, run, opts = {}) {
  const endData = data && typeof data === "object" ? data : {};
  const runObj = run && typeof run === "object" ? run : {};
  const rawStatus = str(endData.status || runObj.status || "error").toLowerCase();
  let statusKey = rawStatus;
  if (runObj.status === "canceled" && rawStatus === "error") statusKey = "canceled";
  const meta = runStatusMeta({ status: statusKey });
  const tone = meta.tone === "allow" || meta.tone === "deny" || meta.tone === "warn" ? meta.tone : "";
  const fields = {
    ...(runObj.summary && typeof runObj.summary === "object" ? runObj.summary : {}),
    ...endData,
  };
  const finalMessage = fields.final_message !== null && fields.final_message !== undefined ? str(fields.final_message) : "";
  const errorText = fields.error !== null && fields.error !== undefined ? str(fields.error) : "";
  const transcriptPath = str(fields.transcript_path || runObj.transcript_path || (runObj.summary && runObj.summary.transcript_path) || "");
  const workspace = str(fields.workspace || "");
  const runId = str(fields.run_id || runObj.run_id || state.viewedRunId || "");
  const hasSummary =
    !!opts.fromEvent ||
    !!(runObj.summary && typeof runObj.summary === "object") ||
    ["turns", "tool_calls", "total_tokens", "duration_ms", "allowance_usd"].some((k) => fields[k] !== undefined && fields[k] !== null);

  const card = h("article", {
    class: `run-end-card${tone ? ` tone-${tone}` : ""}${opts.animate ? " is-new" : ""}`,
    attrs: { "aria-label": meta.title },
  });

  const timeValue = runObj.ended_at || runObj.started_at;
  card.appendChild(
    h(
      "div",
      { class: "run-end-head" },
      h(
        "div",
        { class: "run-end-title-wrap" },
        h("span", { class: "run-end-icon", attrs: { "aria-hidden": "true" } }, icon(meta.icon)),
        h(
          "div",
          {},
          h("h3", { class: "run-end-title", text: meta.title }),
          h("div", { class: "run-end-stamp-line" }, stamp(meta.kind, meta.label, meta.icon))
        )
      ),
      timeValue ? h("span", { class: "run-end-time", text: formatDateTime(timeValue) }) : null
    )
  );

  if (statusKey === "interrupted") {
    card.appendChild(
      h("p", {
        class: "run-end-note",
        text: "This transcript does not contain a run_end record. The run was interrupted before the harness could close it; any counts below may be incomplete.",
      })
    );
  }

  if (errorText) {
    if (statusKey === "error") {
      card.appendChild(
        h("div", { class: "run-end-section" }, buildInlineAlert({ tone: "danger", iconName: "alert", strong: "Error", text: errorText }))
      );
    } else if (statusKey === "limit_exceeded" || statusKey === "interrupted") {
      card.appendChild(
        h("div", { class: "run-end-section" }, buildInlineAlert({ tone: "warn", iconName: "alert", strong: "Recorded detail", text: errorText }))
      );
    } else {
      card.appendChild(h("p", { class: "run-end-note" }, h("strong", { text: "Recorded detail: " }), asSentence(errorText)));
    }
  }

  if (finalMessage.trim()) {
    card.appendChild(
      h(
        "div",
        { class: "run-end-section" },
        h("span", { class: "run-end-label", text: "Final message" }),
        h("div", { class: "run-end-message", text: finalMessage })
      )
    );
  }

  if (hasSummary) {
    const stats = [
      ["Turns", formatInt(fields.turns !== undefined ? fields.turns : 0)],
      ["Tool calls", formatInt(fields.tool_calls !== undefined ? fields.tool_calls : 0)],
      ["Allowed", formatInt(fields.allowed_calls !== undefined ? fields.allowed_calls : 0)],
      ["Denied", formatInt(fields.denied_calls !== undefined ? fields.denied_calls : 0)],
      ["Tool errors", formatInt(fields.tool_errors !== undefined ? fields.tool_errors : 0)],
      ["Total tokens", formatInt(fields.total_tokens !== undefined ? fields.total_tokens : 0)],
      ["Allowance", formatUSD(fields.allowance_usd !== undefined ? fields.allowance_usd : 0)],
      ["Duration", formatDuration(fields.duration_ms !== undefined ? fields.duration_ms : 0)],
    ];
    const grid = h("dl", { class: "run-stats" });
    for (const [label, value] of stats) {
      grid.appendChild(h("div", { class: "stat" }, h("dt", { text: label }), h("dd", { text: value })));
    }
    card.appendChild(grid);
  }

  const foot = h("div", { class: "run-end-foot" });
  if (runId) {
    foot.appendChild(
      h("div", { class: "end-meta-line" }, h("span", { class: "meta-k", text: "run" }), h("span", { class: "mono", text: runId }))
    );
  }
  foot.appendChild(
    h(
      "div",
      { class: "end-meta-line" },
      h("span", { class: "meta-k", text: "transcript" }),
      h("span", { class: "transcript-path", text: transcriptPath || "—" })
    )
  );
  if (workspace) {
    foot.appendChild(
      h(
        "div",
        { class: "end-meta-line" },
        h("span", { class: "meta-k", text: "workspace" }),
        h("span", { class: "transcript-path", text: workspace })
      )
    );
  }
  if (!opts.fromEvent && statusKey !== "interrupted" && hasSummary) {
    foot.appendChild(
      h("p", {
        class: "run-end-note",
        text: "Summary reconstructed from the run registry because no run_end event is present in the loaded records.",
      })
    );
  }
  card.appendChild(foot);
  return card;
}

function updateTimelineMeta() {
  el.timelineMeta.replaceChildren();
  if (state.authRequired) return;
  const run = state.viewedRun;
  if (!run) return;
  const meta = runStatusMeta(run, { canceling: state.cancelPending });
  el.timelineMeta.appendChild(stamp(meta.kind, meta.label, meta.icon));
}

function renderTimelineAlert() {
  if (state.authRequired || !state.pollError || !state.viewedRunId) {
    el.timelineAlert.hidden = true;
    el.timelineAlert.replaceChildren();
    return;
  }
  const err = state.pollError;
  const runId = state.viewedRunId;
  const action = quietButton({
    label: err.fatal ? "Reload run" : "Retry now",
    iconName: "refresh",
    on: () => {
      if (err.fatal) {
        openRun(runId, { origin: state.viewOrigin || "history" });
        return;
      }
      state.pollError = null;
      renderTimelineAlert();
      renderTopbar();
      if (state.activeRunId && state.viewedRunId === state.activeRunId) {
        startPolling(runId);
      }
    },
  });
  el.timelineAlert.hidden = false;
  el.timelineAlert.replaceChildren(
    buildInlineAlert({
      tone: "danger",
      iconName: "alert",
      strong: "Live updates interrupted",
      text: `${err.message}${err.fatal ? "" : " The timeline will keep retrying automatically."}`,
      action,
    })
  );
}

function renderTimeline() {
  if (state.authRequired) return;
  updateTimelineMeta();

  if (state.viewedRunError) {
    const runId = state.viewedRunId;
    replaceTimelineContent(
      stateBlock({
        tone: "error",
        iconName: "alert",
        title: "Could not open run",
        text: errorMessage(state.viewedRunError),
        actions: [
          quietButton({
            label: "Retry",
            iconName: "refresh",
            on: () => openRun(runId, { origin: state.viewOrigin || "history" }),
          }),
        ],
      })
    );
    clearArrivals();
    return;
  }

  if (!state.viewedRunId) {
    replaceTimelineContent(buildTimelineEmpty());
    clearArrivals();
    return;
  }

  if (state.viewedRunLoading && !state.events.length) {
    replaceTimelineContent(buildTimelineLoading());
    clearArrivals();
    return;
  }

  const run = state.viewedRun;
  const model = buildTimelineModel(state.events);
  if (!run && !state.events.length) {
    replaceTimelineContent(buildTimelineLoading());
    clearArrivals();
    return;
  }

  const serviceMap = new Map();
  if (model.start && Array.isArray(model.start.tools)) {
    for (const tool of model.start.tools) {
      if (tool && tool.name) serviceMap.set(str(tool.name), str(tool.service || ""));
    }
  }
  const arrivals = state.arrivals;
  const stack = h("div", { class: "tl-stack" });
  stack.appendChild(buildRunStrip(run, model.start));

  for (const turn of model.turns) {
    stack.appendChild(buildTurnCard(turn, run, serviceMap, arrivals));
  }

  if (!model.turns.length) {
    stack.appendChild(
      h(
        "div",
        { class: "waiting-line" },
        h("span", { class: "waiting-dot", attrs: { "aria-hidden": "true" } }),
        h("span", {
          text:
            run && run.status === "running"
              ? "Run opened. Waiting for the model’s first turn…"
              : "No model turns were recorded in this run.",
        })
      )
    );
  }

  const terminal = !!(run && isTerminalStatus(run.status));
  if (model.end) {
    stack.appendChild(buildRunEndCard(model.end, run, { fromEvent: true, animate: arrivals.runEnd }));
  } else if (terminal) {
    const summary = run.summary && typeof run.summary === "object" ? run.summary : null;
    const fallback = summary
      ? {
          ...summary,
          transcript_path: summary.transcript_path || run.transcript_path,
          error: summary.error || run.error || "",
          final_message: summary.final_message,
        }
      : {
          status: run.status,
          error: run.error || "",
          transcript_path: run.transcript_path,
          workspace: "",
        };
    stack.appendChild(buildRunEndCard(fallback, run, { fromEvent: false, animate: false }));
  }

  replaceTimelineContent(stack);
  clearArrivals();
}

function announceEvents(fresh, run, runChanged) {
  const parts = [];
  for (const ev of fresh) {
    const d = ev.data || {};
    if (ev.type === "model_response") {
      const calls = Array.isArray(d.tool_calls) ? d.tool_calls : [];
      if (calls.length) {
        parts.push(`Turn ${turnNumber(d.turn)}: model requested ${calls.map((c) => str(c && c.name)).filter(Boolean).join(", ")}.`);
      } else {
        parts.push(`Turn ${turnNumber(d.turn)}: final answer received.`);
      }
    } else if (ev.type === "policy_decision") {
      parts.push(`${str(d.tool || "Tool call")}: ${d.allowed === false ? "denied" : "allowed"}${d.code ? ` (${str(d.code)})` : ""}.`);
    } else if (ev.type === "tool_error") {
      parts.push(`${str(d.tool || "Tool call")}: input rejected, no network request.`);
    } else if (ev.type === "tool_result") {
      if (d.allowed === false || d.executed === false) parts.push(`${str(d.tool || "Tool call")}: blocked before adapter, not executed.`);
      else if (d.tool_ok === false) parts.push(`${str(d.tool || "Tool call")}: adapter error.`);
      else parts.push(`${str(d.tool || "Tool call")}: adapter completed.`);
    } else if (ev.type === "run_end") {
      const statusKey = run && run.status === "canceled" && d.status === "error" ? "canceled" : d.status;
      parts.push(`Run ${runStatusMeta({ status: statusKey }).label}.`);
    }
  }
  if (!parts.length && runChanged && run) {
    parts.push(`Run status: ${runStatusMeta(run).label}.`);
  }
  if (!parts.length) return;
  let message = parts.slice(0, 4).join(" ");
  if (parts.length > 4) message += ` Plus ${parts.length - 4} more updates.`;
  el.timelineLive.textContent = message;
}

/* ------------------------------------------------------------------ */
/* Observatory: network                                                */
/* ------------------------------------------------------------------ */

function renderNetwork() {
  const hl = getViewHighlights();
  replacePreserving(el.panelNetwork, () => {
    const nodes = [];
    const loading = state.stateLoading;
    const metaText = loading && !state.stateData
      ? "Reading lab state…"
      : state.stateUpdatedAt
        ? `Read ${formatClock(state.stateUpdatedAt)} · last applied state`
        : "Network state not loaded";
    nodes.push(obsToolbar({ metaText, onRefresh: () => loadState(), loading, id: "network-refresh" }));

    const data = state.stateData;
    const err = state.stateError;

    if (loading && !data) {
      nodes.push(
        h(
          "div",
          { class: "timeline-loading", attrs: { role: "status" } },
          h("span", { class: "spinner", attrs: { "aria-hidden": "true" } }),
          h(
            "div",
            {},
            h("p", { class: "state-title", text: "Reading lab state…" }),
            h("p", { class: "state-text", text: "Loading topology, WAN links, and counters." })
          )
        )
      );
      el.panelNetwork.replaceChildren(...nodes);
      return;
    }

    if (err && !data) {
      const unavailable = err.type === "state_unavailable" || err.status === 503;
      nodes.push(
        stateBlock({
          tone: unavailable ? "warn" : "error",
          iconName: unavailable ? "terminal" : "alert",
          title: unavailable ? "Lab state unavailable" : "Couldn't load network state",
          text: unavailable
            ? `No state file is available for the lab. ${asSentence(errorMessage(err))} Initialize it from the repo root, then refresh.`
            : asSentence(errorMessage(err)),
          actions: [
            ...(unavailable ? [commandSnippet("rodent reset")] : []),
            quietButton({ label: "Refresh", on: () => loadState() }),
          ],
        })
      );
      el.panelNetwork.replaceChildren(...nodes);
      return;
    }

    if (data && data.initialized !== true) {
      nodes.push(
        stateBlock({
          tone: "warn",
          iconName: "terminal",
          title: "Lab state is not initialized",
          text: "The state file exists, but the lab has not been initialized. Run this from the repo root, then refresh.",
          actions: [commandSnippet("rodent reset"), quietButton({ label: "Refresh", on: () => loadState() })],
        })
      );
      el.panelNetwork.replaceChildren(...nodes);
      return;
    }

    if (!data) {
      nodes.push(
        stateBlock({
          iconName: "network",
          title: "No network state",
          text: "The server returned no state payload. Refresh to try again.",
          actions: [quietButton({ label: "Refresh", on: () => loadState() })],
        })
      );
      el.panelNetwork.replaceChildren(...nodes);
      return;
    }

    if (err) {
      nodes.push(
        h(
          "div",
          { class: "obs-error-strip" },
          buildInlineAlert({
            tone: "warn",
            iconName: "alert",
            strong: "Refresh failed",
            text: `${errorMessage(err)} Showing the last loaded state.`,
          })
        )
      );
    }
    if (data.error) {
      nodes.push(
        h(
          "div",
          { class: "obs-error-strip" },
          buildInlineAlert({ tone: "warn", iconName: "alert", strong: "State note", text: str(data.error) })
        )
      );
    }

    const sites = Array.isArray(data.sites) ? data.sites.filter((x) => x && typeof x === "object") : [];
    const lans = Array.isArray(data.lans) ? data.lans.filter((x) => x && typeof x === "object") : [];
    const agents = Array.isArray(data.agents) ? data.agents.filter((x) => x && typeof x === "object") : [];
    const tools = Array.isArray(data.tools) ? data.tools.filter((x) => x && typeof x === "object") : [];
    const links = Array.isArray(data.wan_links) ? data.wan_links.filter((x) => x && typeof x === "object") : [];
    const flows = Array.isArray(data.flows) ? data.flows : [];
    const events = Array.isArray(data.events) ? data.events.filter((x) => x && typeof x === "object") : [];
    const counts = data.counts && typeof data.counts === "object" ? data.counts : {};
    const siteName = (id) => {
      const s = sites.find((x) => str(x.id) === str(id));
      return s && s.name ? str(s.name) : str(id);
    };

    const metaLine = h("div", { class: "state-meta-line" });
    if (data.manifest_name) {
      metaLine.appendChild(h("span", {}, h("span", { class: "meta-k", text: "manifest" }), " ", h("span", { class: "mono", text: str(data.manifest_name) })));
    }
    if (data.applied_at) {
      metaLine.appendChild(h("span", {}, h("span", { class: "meta-k", text: "applied" }), " ", h("span", { class: "mono", text: formatDateTime(data.applied_at) })));
    }
    if (metaLine.childNodes.length) nodes.push(metaLine);

    const wanUp = numOrNull(counts.wan_up) !== null
      ? numOrNull(counts.wan_up)
      : links.filter((l) => str(l.status).toLowerCase() === "up").length;
    const wanTotal = numOrNull(counts.wan_links) !== null ? numOrNull(counts.wan_links) : links.length;
    const countSpecs = [
      [counts.sites !== undefined ? counts.sites : sites.length, "sites"],
      [counts.lans !== undefined ? counts.lans : lans.length, "LANs"],
      [counts.agents !== undefined ? counts.agents : agents.length, "agents"],
      [counts.tools !== undefined ? counts.tools : tools.length, "tools"],
      [`${wanUp}/${wanTotal}`, "WAN up"],
      [counts.flows !== undefined ? counts.flows : flows.length, "flows"],
      [counts.events !== undefined ? counts.events : events.length, "events"],
    ];
    const countsStrip = h("div", { class: "counts-strip", attrs: { "aria-label": "State counts" } });
    for (const [value, label] of countSpecs) {
      countsStrip.appendChild(
        h("span", { class: "count-chip" }, h("strong", { text: str(value) }), h("span", { text: label }))
      );
    }
    nodes.push(countsStrip);

    // WAN links
    const wanSection = h("section", { class: "obs-section", attrs: { "aria-label": "WAN links" } });
    wanSection.appendChild(
      h(
        "div",
        { class: "obs-section-head" },
        h("h3", { class: "obs-section-title" }, icon("wan"), h("span", { text: "WAN links" })),
        h("span", { class: "obs-section-count", text: `${wanUp} up · ${links.length} total` })
      )
    );
    if (links.length) {
      const list = h("div", { class: "wan-list" });
      for (const link of links) {
        const status = str(link.status).toLowerCase();
        const up = status === "up";
        const kind = up ? "allow" : status === "down" ? "deny" : "neutral";
        const label = status ? status.toUpperCase() : "UNKNOWN";
        const stIcon = up ? "check" : status === "down" ? "x" : "info";
        const card = h(
          "div",
          { class: `wan-card${up ? "" : " is-down"}` },
          h(
            "div",
            { class: "wan-top" },
            h(
              "div",
              { class: "wan-title" },
              h("span", { class: "wan-name", text: str(link.name || link.id || "WAN link") }),
              h("span", { class: "wan-id", text: str(link.id || "") })
            ),
            stamp(kind, label, stIcon, { small: true })
          )
        );
        const meta = h("div", { class: "wan-meta" });
        meta.appendChild(h("span", {}, `${siteName(link.a_site)} ↔ ${siteName(link.b_site)}`));
        if (link.overlay_cidr) meta.appendChild(h("span", {}, "overlay ", h("span", { class: "mono", text: str(link.overlay_cidr) })));
        if (link.a_ip || link.b_ip) {
          meta.appendChild(h("span", {}, h("span", { class: "mono", text: `${str(link.a_ip)} → ${str(link.b_ip)}` })));
        }
        if (link.cost !== undefined && link.cost !== null) meta.appendChild(h("span", {}, `cost ${str(link.cost)}`));
        card.appendChild(meta);
        if (link.note) card.appendChild(h("p", { class: "wan-note", text: str(link.note) }));
        list.appendChild(card);
      }
      wanSection.appendChild(list);
    } else {
      wanSection.appendChild(h("p", { class: "obs-empty-inline", text: "No WAN links in the lab state." }));
    }
    nodes.push(wanSection);

    // Sites and VLAN LANs
    const sitesSection = h("section", { class: "obs-section", attrs: { "aria-label": "Sites and VLANs" } });
    sitesSection.appendChild(
      h(
        "div",
        { class: "obs-section-head" },
        h("h3", { class: "obs-section-title" }, icon("network"), h("span", { text: "Sites & VLANs" })),
        h("span", { class: "obs-section-count", text: `${sites.length} site${sites.length === 1 ? "" : "s"} · ${lans.length} LAN${lans.length === 1 ? "" : "s"}` })
      )
    );
    if (!sites.length) {
      sitesSection.appendChild(h("p", { class: "obs-empty-inline", text: "The lab state has no sites yet." }));
    } else {
      for (const site of sites) {
        const siteId = str(site.id);
        const siteLans = lans.filter((l) => str(l.site) === siteId);
        const group = h("div", { class: "site-group" });
        const siteMeta = h("div", { class: "site-meta" });
        if (site.asn !== undefined && site.asn !== null && str(site.asn) !== "") {
          const asnText = str(site.asn);
          siteMeta.appendChild(
            h("span", {}, /^as/i.test(asnText) ? h("span", { class: "mono", text: asnText }) : ["AS", h("span", { class: "mono", text: asnText })])
          );
        }
        if (site.domain) siteMeta.appendChild(h("span", { class: "mono", text: str(site.domain) }));
        group.appendChild(
          h(
            "div",
            { class: "site-head" },
            h("h4", { class: "site-name", text: str(site.name || site.id || "Site") }),
            h("span", { class: "site-id", text: siteId }),
            siteMeta.childNodes.length ? siteMeta : null
          )
        );
        if (!siteLans.length) {
          group.appendChild(h("p", { class: "obs-empty-inline", text: "No VLANs defined at this site." }));
        } else {
          const lanList = h("div", { class: "lan-list" });
          for (const lan of siteLans) {
            const lanId = str(lan.id);
            const lanAgents = agents.filter((a) => str(a.lan) === lanId);
            const lanTools = tools.filter((t) => str(t.lan) === lanId);
            const panel = h("div", { class: "lan-panel" });
            const head = h(
              "div",
              { class: "lan-head" },
              h("h5", { class: "lan-name", text: str(lan.name || lan.id || "LAN") }),
              h("span", { class: "vlan-badge", text: `VLAN ${lan.vlan !== undefined ? str(lan.vlan) : "—"}` }),
              h("span", { class: "lan-id", text: lanId })
            );
            panel.appendChild(head);
            const addr = h("div", { class: "lan-addr" });
            if (lan.cidr) addr.appendChild(h("span", { text: str(lan.cidr) }));
            if (lan.gateway) addr.appendChild(h("span", { text: `gw ${str(lan.gateway)}` }));
            if (lan.note) addr.appendChild(h("span", { text: str(lan.note) }));
            if (addr.childNodes.length) panel.appendChild(addr);

            const nodeList = h("div", { class: "node-list" });
            for (const agent of lanAgents) {
              const active = agentMatchesRun(agent, hl);
              const top = h(
                "div",
                { class: "net-node-top" },
                h("span", { class: "net-icon", attrs: { "aria-hidden": "true" } }, icon("agent")),
                h("span", { class: "net-name", text: str(agent.name || agent.id || "agent") }),
                agent.role ? h("span", { class: "net-role", text: str(agent.role) }) : null,
                active ? h("span", { class: "node-flag" }, icon("check"), h("span", { text: "active agent" })) : null,
                h("span", { class: "node-kind", text: "agent" })
              );
              const addrBits = [str(agent.id), str(agent.ip), str(agent.fqdn)].filter(Boolean).join(" · ");
              nodeList.appendChild(
                h(
                  "div",
                  { class: `net-node is-agent${active ? " is-active" : ""}` },
                  top,
                  h("div", { class: "net-node-addr", text: addrBits || "no address recorded" })
                )
              );
            }
            for (const tool of lanTools) {
              const used = toolMatchesRun(tool, hl);
              const risk = str(tool.risk).toLowerCase();
              const riskCls = risk === "low" || risk === "medium" || risk === "high" ? `risk-${risk}` : "";
              const headBits = [
                h("span", { class: "net-icon", attrs: { "aria-hidden": "true" } }, icon("tool")),
                h("span", { class: "net-name", text: str(tool.name || tool.id || "tool") }),
              ];
              if (risk) headBits.push(h("span", { class: `risk ${riskCls}`, text: `${risk} risk` }));
              if (used) headBits.push(h("span", { class: "node-flag" }, icon("check"), h("span", { text: "used in viewed run" })));
              headBits.push(h("span", { class: "node-kind", text: "tool" }));
              const addrBits = [str(tool.id), `${str(tool.ip)}${tool.port !== undefined ? `:${str(tool.port)}` : ""}`, tool.protocol ? str(tool.protocol) : "", str(tool.fqdn)]
                .filter(Boolean)
                .join(" · ");
              const node = h(
                "div",
                { class: `net-node is-tool${used ? " is-used" : ""}` },
                h("div", { class: "net-node-top" }, headBits),
                h("div", { class: "net-node-addr", text: addrBits || "no address recorded" })
              );
              if (tool.description) node.appendChild(h("p", { class: "net-desc", text: str(tool.description) }));
              nodeList.appendChild(node);
            }
            if (!lanAgents.length && !lanTools.length) {
              panel.appendChild(h("p", { class: "lan-empty", text: "No agents or tools on this VLAN." }));
            } else {
              panel.appendChild(nodeList);
            }
            lanList.appendChild(panel);
          }
          group.appendChild(lanList);
        }
        sitesSection.appendChild(group);
      }
    }
    nodes.push(sitesSection);

    // Recent lab events
    const eventsSection = h("section", { class: "obs-section", attrs: { "aria-label": "Recent lab events" } });
    eventsSection.appendChild(
      h(
        "div",
        { class: "obs-section-head" },
        h("h3", { class: "obs-section-title" }, icon("activity"), h("span", { text: "Recent lab events" })),
        h("span", { class: "obs-section-count", text: `${events.length}` })
      )
    );
    if (!events.length) {
      eventsSection.appendChild(h("p", { class: "obs-empty-inline", text: "No lab events recorded yet." }));
    } else {
      const eventList = h("div", { class: "events-list" });
      const recent = events.slice(-5).reverse();
      for (const ev of recent) {
        const v = str(ev.verdict).toLowerCase();
        let kind = "neutral";
        let label = v ? v.toUpperCase() : "EVENT";
        let stIcon = "info";
        if (v === "delivered" || v === "allowed" || v === "authorized" || v === "allow") {
          kind = "allow";
          label = "ALLOW";
          stIcon = "check";
        } else if (v === "blocked" || v === "denied" || v === "deny") {
          kind = "deny";
          label = "DENY";
          stIcon = "x";
        }
        const row = h("div", { class: "lab-event" });
        const top = h(
          "div",
          { class: "lab-event-top" },
          stamp(kind, label, stIcon, { small: true }),
          str(ev.code) ? codeChip(ev.code, kind === "allow" ? "allow" : kind === "deny" ? "deny" : "") : null,
          ev.kind ? h("span", { class: "meta-kv" }, h("span", { class: "meta-k", text: "kind" }), h("span", { class: "meta-v", text: str(ev.kind) })) : null
        );
        row.appendChild(top);
        if (ev.summary) row.appendChild(h("p", { class: "lab-event-summary", text: str(ev.summary) }));
        const bits = [];
        if (ev.time) bits.push(formatClock(ev.time));
        if (ev.flow_id) bits.push(`flow ${str(ev.flow_id)}`);
        if (ev.agent_id) bits.push(`agent ${str(ev.agent_id)}`);
        if (ev.target) bits.push(`target ${str(ev.target)}`);
        if (ev.rule_id) bits.push(`rule ${str(ev.rule_id)}`);
        if (ev.link_id) bits.push(`link ${str(ev.link_id)}`);
        if (bits.length) row.appendChild(h("div", { class: "lab-event-meta", text: bits.join(" · ") }));
        eventList.appendChild(row);
      }
      eventsSection.appendChild(eventList);
    }
    nodes.push(eventsSection);

    el.panelNetwork.replaceChildren(...nodes);
  });
  state.networkHighlightSig = hl.signature;
}

/* ------------------------------------------------------------------ */
/* Observatory: reach                                                  */
/* ------------------------------------------------------------------ */

function explainReachDenial(target) {
  const code = str(target && target.code).toUpperCase();
  switch (code) {
    case "EGRESS_DENY":
      return target.egress_rule ? "egress rule denies" : "egress default deny";
    case "INGRESS_DENY":
      return target.ingress_rule ? "ingress rule denies" : "ingress default deny";
    case "LINK_DOWN":
      return target.link_id ? `WAN link ${str(target.link_id)} is down` : "WAN link is down";
    case "TTL_EXCEEDED":
      return "TTL expired before delivery";
    case "PORT_UNREACHABLE":
      return "no service listened on the destination port";
    case "NO_ROUTE":
      return "no route to the destination";
    case "DNS_NXDOMAIN":
      return "destination name did not resolve";
    default:
      return "blocked by network policy";
  }
}

function buildReachRow(target) {
  const allowed = target.verdict === "delivered";
  const row = h("li", { class: `reach-row ${allowed ? "is-allow" : "is-deny"}` });
  const top = h(
    "div",
    { class: "reach-row-top" },
    stamp(allowed ? "allow" : "deny", allowed ? "ALLOW" : "DENY", allowed ? "check" : "x", { small: true }),
    h("span", { class: "reach-target-name", text: str(target.target || "target") }),
    h("span", { class: "reach-kind", text: target.kind === "agent" ? "agent" : "tool" }),
    h("span", { class: "reach-where", text: `${str(target.lan || "lan")}@${str(target.site || "site")}` })
  );
  row.appendChild(top);
  if (target.fqdn) row.appendChild(h("div", { class: "reach-fqdn", text: str(target.fqdn) }));

  const route = h("div", { class: "reach-route" });
  if (allowed) {
    if (target.egress_rule) route.appendChild(ruleChip("egress", target.egress_rule));
    if (target.ingress_rule) {
      if (target.egress_rule) route.appendChild(icon("arrow-right"));
      route.appendChild(ruleChip("ingress", target.ingress_rule));
    }
    if (target.link_id) {
      route.appendChild(h("span", { class: "via-text" }, icon("wan"), h("span", { text: "via" }), h("span", { class: "mono", text: str(target.link_id) })));
    }
    if (!route.childNodes.length) {
      route.appendChild(h("span", { class: "via-text", text: "delivered on the local VLAN" }));
    }
  } else {
    const code = target.code ? str(target.code) : "DENIED";
    route.appendChild(h("span", { class: "deny-code", text: code }));
    route.appendChild(h("span", { class: "deny-explain", text: `(${explainReachDenial(target)})` }));
    if (target.egress_rule) route.appendChild(ruleChip("egress", target.egress_rule));
    if (target.ingress_rule) route.appendChild(ruleChip("ingress", target.ingress_rule));
    if (target.link_id) {
      route.appendChild(h("span", { class: "via-text" }, icon("wan"), h("span", { text: "link" }), h("span", { class: "mono", text: str(target.link_id) })));
    }
  }
  row.appendChild(route);
  return row;
}

function renderReach() {
  replacePreserving(el.panelReach, () => {
    const nodes = [];
    const loading = state.reachLoading;
    const data = state.reachData;
    const err = state.reachError;
    const generated = data && data.generated_at ? data.generated_at : null;
    const metaText = generated
      ? `Dry run generated ${formatDateTime(generated)}`
      : state.reachUpdatedAt
        ? `Dry run loaded ${formatClock(state.reachUpdatedAt)}`
        : "Read-only reachability dry run";
    nodes.push(obsToolbar({ metaText, onRefresh: () => loadReach(), loading, id: "reach-refresh" }));

    if (loading && !data) {
      nodes.push(
        h(
          "div",
          { class: "timeline-loading", attrs: { role: "status" } },
          h("span", { class: "spinner", attrs: { "aria-hidden": "true" } }),
          h(
            "div",
            {},
            h("p", { class: "state-title", text: "Probing reachability…" }),
            h("p", { class: "state-text", text: "Dry-running every agent against every tool and agent in the lab." })
          )
        )
      );
      el.panelReach.replaceChildren(...nodes);
      return;
    }

    if (err && !data) {
      const unavailable = err.type === "state_unavailable" || err.status === 503;
      nodes.push(
        stateBlock({
          tone: unavailable ? "warn" : "error",
          iconName: unavailable ? "terminal" : "alert",
          title: unavailable ? "Reachability unavailable" : "Couldn't compute reachability",
          text: unavailable
            ? `No lab state is available for a dry run. ${asSentence(errorMessage(err))} Initialize it from the repo root, then refresh.`
            : asSentence(errorMessage(err)),
          actions: [
            ...(unavailable ? [commandSnippet("rodent reset")] : []),
            quietButton({ label: "Retry", on: () => loadReach() }),
          ],
        })
      );
      el.panelReach.replaceChildren(...nodes);
      return;
    }

    if (!data) {
      nodes.push(
        stateBlock({
          iconName: "reach",
          title: "Reachability not loaded",
          text: "Open this tab to run the read-only reachability probe.",
          actions: [quietButton({ label: "Load reachability", on: () => loadReach() })],
        })
      );
      el.panelReach.replaceChildren(...nodes);
      return;
    }

    if (err) {
      nodes.push(
        h(
          "div",
          { class: "obs-error-strip" },
          buildInlineAlert({
            tone: "warn",
            iconName: "alert",
            strong: "Refresh failed",
            text: `${errorMessage(err)} Showing the last loaded reachability matrix.`,
          })
        )
      );
    }

    const agents = Array.isArray(data.agents) ? data.agents.filter((a) => a && typeof a === "object") : [];
    if (!agents.length) {
      nodes.push(
        stateBlock({
          tone: "warn",
          iconName: "reach",
          title: "No agents to probe",
          text: "The lab state has no agents. Initialize the lab from the repo root, then refresh.",
          actions: [commandSnippet("rodent reset"), quietButton({ label: "Refresh", on: () => loadReach() })],
        })
      );
      el.panelReach.replaceChildren(...nodes);
      return;
    }

    if (!state.reachAgent || !agents.some((a) => str(a.agent) === state.reachAgent)) {
      state.reachAgent = str(agents[0].agent || "");
    }
    const agentData = agents.find((a) => str(a.agent) === state.reachAgent) || agents[0];
    const targets = Array.isArray(agentData.targets) ? agentData.targets.filter((t) => t && typeof t === "object") : [];
    const reachable = numOrNull(agentData.reachable) !== null ? numOrNull(agentData.reachable) : targets.filter((t) => t.verdict === "delivered").length;
    const total = numOrNull(agentData.total) !== null ? numOrNull(agentData.total) : targets.length;
    const blocked = Math.max(0, total - reachable);

    const controls = h("div", { class: "reach-controls" });
    const select = h("select", {
      class: "select-input",
      attrs: { id: "reach-agent", "aria-label": "Agent to probe" },
      dataset: { focusKey: "reach-agent" },
      on: {
        change: (event) => {
          state.reachAgent = str(event.target.value);
          state.reachAgentTouched = true;
          renderReach();
        },
      },
    });
    for (const a of agents) {
      const id = str(a.agent);
      select.appendChild(
        h("option", {
          props: { value: id, selected: id === state.reachAgent },
          text: `${str(a.name || id)} · ${id}`,
        })
      );
    }
    controls.appendChild(
      h("div", { class: "field-inline" }, h("label", { attrs: { for: "reach-agent" }, text: "Agent" }), select)
    );
    const checkbox = h("input", {
      attrs: { id: "reach-show-denied", type: "checkbox" },
      dataset: { focusKey: "reach-show-denied" },
      props: { checked: state.reachShowDenied },
      on: {
        change: (event) => {
          state.reachShowDenied = !!event.target.checked;
          renderReach();
        },
      },
    });
    controls.appendChild(
      h("label", { class: "check-label", attrs: { for: "reach-show-denied" } }, checkbox, h("span", { text: "Show denied rows" }))
    );
    nodes.push(controls);

    const summary = h(
      "div",
      { class: "reach-summary" },
      h(
        "div",
        {},
        h(
          "div",
          { class: "reach-agent-name" },
          h("span", { text: str(agentData.name || agentData.agent || "Agent") }),
          h("span", { class: "mono", text: str(agentData.agent || "") })
        ),
        h("div", { class: "reach-agent-meta", text: `${str(agentData.lan || "lan")}@${str(agentData.site || "site")}` })
      ),
      h(
        "div",
        { class: "reach-counts" },
        h("span", { class: "count-chip" }, h("strong", { text: formatInt(reachable) }), h("span", { text: "reachable" })),
        h("span", { class: "count-chip" }, h("strong", { text: formatInt(blocked) }), h("span", { text: "blocked" })),
        h("span", { class: "count-chip" }, h("strong", { text: formatInt(total) }), h("span", { text: "total" }))
      )
    );
    nodes.push(summary);

    const visible = state.reachShowDenied ? targets : targets.filter((t) => t.verdict === "delivered");
    if (!targets.length) {
      nodes.push(h("p", { class: "reach-empty-inline", text: "This agent has no targets in the reachability matrix." }));
    } else if (!visible.length) {
      nodes.push(
        h("p", {
          class: "reach-empty-inline",
          text: "No allowed targets for this agent. Check “Show denied rows” to inspect what policy blocks.",
        })
      );
    } else {
      const list = h("ul", { class: "reach-list", attrs: { "aria-label": `Reachability from ${str(agentData.name || agentData.agent)}` } });
      for (const target of visible) list.appendChild(buildReachRow(target));
      nodes.push(list);
    }

    el.panelReach.replaceChildren(...nodes);
  });
}

/* ------------------------------------------------------------------ */
/* Observatory: run log                                                */
/* ------------------------------------------------------------------ */

function buildRunButton(run) {
  const active = state.activeRunId === run.run_id;
  const viewing = state.viewedRunId === run.run_id;
  const disabled = !!state.activeRunId;
  const meta = runStatusMeta(run, { canceling: state.cancelPending && active });
  const summary = run.summary && typeof run.summary === "object" ? run.summary : null;
  const scenarioTitle = str(
    run.scenario_title || (scenarioById(run.scenario_id) && scenarioById(run.scenario_id).title) || run.scenario_id || "Untitled scenario"
  );

  const top = h(
    "div",
    { class: "run-btn-top" },
    h("span", { class: "run-id", text: str(run.run_id || "") }),
    modeTag(run.mode, { small: true }),
    stamp(meta.kind, meta.label, meta.icon, { small: true }),
    viewing ? h("span", { class: "viewing-tag", text: "Viewing" }) : null
  );
  const metaBits = [];
  if (run.agent) metaBits.push(`agent ${str(run.agent)}`);
  if (summary) {
    metaBits.push(`${formatInt(summary.turns !== undefined ? summary.turns : 0)} turns`);
    metaBits.push(`${formatInt(summary.tool_calls !== undefined ? summary.tool_calls : 0)} tool calls`);
  } else if (run.status === "running") {
    metaBits.push("in progress");
  }
  if (run.started_at) metaBits.push(formatDateTime(run.started_at));

  const btn = h(
    "button",
    {
      class: `run-btn${viewing ? " is-viewing" : ""}`,
      attrs: {
        type: "button",
        "aria-current": viewing ? "true" : null,
        title: disabled
          ? active
            ? "This run is active and already open in the timeline."
            : "Finish or cancel the active run before opening history."
          : `Open run ${str(run.run_id)}`,
      },
      dataset: { runId: str(run.run_id || ""), focusKey: `run:${str(run.run_id || "")}` },
      props: { disabled },
    },
    top,
    h("div", { class: "run-btn-title", text: scenarioTitle }),
    metaBits.length ? h("div", { class: "run-btn-meta" }, metaBits.map((bit) => h("span", { text: bit }))) : null
  );

  if (run.status === "interrupted") {
    btn.appendChild(h("div", { class: "run-btn-note is-warn", text: "Interrupted · no run_end record in the transcript." }));
  } else if (run.status === "error" && run.error) {
    btn.appendChild(h("div", { class: "run-btn-note", text: `Error: ${truncateText(oneLine(run.error), 140)}` }));
  } else if (run.status === "running" && run.cancel_requested) {
    btn.appendChild(h("div", { class: "run-btn-note is-warn", text: "Stop requested — waiting for run_end." }));
  } else if (run.status === "running" && active) {
    btn.appendChild(h("div", { class: "run-btn-note is-warn", text: "Active run · timeline is tailing this transcript." }));
  } else if (run.status === "canceled") {
    btn.appendChild(h("div", { class: "run-btn-note is-warn", text: "Stopped by operator." }));
  }

  btn.addEventListener("click", () => {
    if (btn.disabled) return;
    openRun(str(run.run_id), { origin: "history" });
  });
  return btn;
}

function buildRawBlock() {
  const block = h("section", { class: "raw-block", attrs: { "aria-label": "Viewed run raw records" } });
  const head = h("div", { class: "raw-head" });
  const titleRow = h("div", { class: "raw-title-row" }, h("h3", { class: "raw-title", text: "Raw event record" }));
  head.appendChild(titleRow);
  block.appendChild(head);

  if (!state.viewedRunId) {
    block.appendChild(
      h("p", {
        class: "raw-empty",
        text: "No run selected. Start a run or open one from the list to inspect its raw transcript records.",
      })
    );
    return block;
  }

  const run = state.viewedRun;
  const transcript = run
    ? str(run.transcript_path || (run.summary && run.summary.transcript_path) || "")
    : "";
  titleRow.appendChild(h("span", { class: "raw-run-id", text: str(state.viewedRunId) }));
  head.appendChild(
    h(
      "div",
      { class: "transcript-line" },
      h("span", { class: "transcript-label", text: "Transcript" }),
      h("span", { class: "transcript-path", text: transcript || "—" })
    )
  );

  if (state.viewedRunLoading) {
    block.appendChild(h("p", { class: "raw-empty", text: "Loading raw records…" }));
  } else if (state.viewedRunError) {
    block.appendChild(h("p", { class: "raw-empty", text: `Records unavailable: ${errorMessage(state.viewedRunError)}` }));
  } else if (!state.events.length) {
    block.appendChild(
      h("p", {
        class: "raw-empty",
        text: run && run.status === "running" ? "No records yet. Waiting for the first event…" : "No event records were returned for this run.",
      })
    );
  } else {
    const log = h("div", {
      class: "raw-log",
      attrs: { tabindex: "0", "aria-label": "Raw event log" },
      dataset: { scrollKey: "raw-log" },
    });
    for (const ev of state.events) {
      const key = `raw:${state.viewedRunId}:${ev.seq}`;
      let json = "";
      try {
        json = JSON.stringify(ev, null, 2);
      } catch {
        json = "(record could not be serialized)";
      }
      log.appendChild(
        h(
          "details",
          { class: "raw-event", dataset: { detailKey: key } },
          h(
            "summary",
            { class: "raw-summary", dataset: { focusKey: key } },
            h("span", { class: "disclosure-chev", attrs: { "aria-hidden": "true" } }, icon("chevron")),
            h("span", { class: "raw-seq", text: `#${ev.seq}` }),
            h("span", { class: "raw-type", text: ev.type }),
            h("span", { class: "raw-time", text: formatClock(ev.time) })
          ),
          h("pre", { class: "raw-json", text: json })
        )
      );
    }
    block.appendChild(log);
  }
  return block;
}

function renderRunLog() {
  replacePreserving(el.panelRuns, () => {
    const nodes = [];
    const loading = state.runsLoading;
    const metaText = state.runs.length
      ? `${state.runs.length} run${state.runs.length === 1 ? "" : "s"} in transcript history`
      : "Run history";
    nodes.push(obsToolbar({ metaText, onRefresh: () => loadRuns(), loading, id: "runs-refresh" }));

    if (state.runsError && state.runs.length) {
      nodes.push(
        h(
          "div",
          { class: "obs-error-strip" },
          buildInlineAlert({
            tone: "warn",
            iconName: "alert",
            strong: "Refresh failed",
            text: `${errorMessage(state.runsError)} Showing the last loaded history.`,
          })
        )
      );
    }

    if (loading && !state.runs.length) {
      nodes.push(
        h(
          "div",
          { class: "timeline-loading", attrs: { role: "status" } },
          h("span", { class: "spinner", attrs: { "aria-hidden": "true" } }),
          h(
            "div",
            {},
            h("p", { class: "state-title", text: "Loading run history…" }),
            h("p", { class: "state-text", text: "Reading transcripts from the configured transcript directory." })
          )
        )
      );
    } else if (state.runsError && !state.runs.length) {
      nodes.push(
        stateBlock({
          tone: "error",
          iconName: "alert",
          title: "Couldn't load run history",
          text: errorMessage(state.runsError),
          actions: [quietButton({ id: "runs-retry", label: "Retry", on: () => loadRuns() })],
        })
      );
    } else if (!state.runs.length) {
      nodes.push(
        stateBlock({
          iconName: "list",
          title: "No runs yet",
          text: "Start a run from the brief. Each transcript will appear here, ready to reopen.",
        })
      );
    } else {
      if (state.activeRunId) {
        nodes.push(
          h(
            "div",
            { class: "run-lock-note" },
            icon("lock"),
            h("span", { text: "A run is active. Finish or cancel it before opening older runs from history." })
          )
        );
      }
      const list = h("div", { class: "run-list", attrs: { "aria-label": "Recent runs, newest first" } });
      for (const run of state.runs) list.appendChild(buildRunButton(run));
      nodes.push(list);
    }

    nodes.push(buildRawBlock());
    el.panelRuns.replaceChildren(...nodes);
  });
}

/* ------------------------------------------------------------------ */
/* Tabs                                                                */
/* ------------------------------------------------------------------ */

function renderTabs() {
  for (const name of TAB_ORDER) {
    const tab = byId(TAB_IDS[name].tab);
    const panel = byId(TAB_IDS[name].panel);
    const active = state.activeTab === name;
    tab.classList.toggle("is-active", active);
    tab.setAttribute("aria-selected", active ? "true" : "false");
    tab.tabIndex = active ? 0 : -1;
    panel.hidden = !active;
  }
  const count = state.runs.length;
  el.runsTabCount.hidden = count === 0;
  el.runsTabCount.textContent = count ? String(count) : "";
}

function setActiveTab(name) {
  if (state.authRequired || !TAB_ORDER.includes(name)) return;
  if (state.activeTab === name) {
    renderTabs();
    if (name === "network") renderNetwork();
    else if (name === "reach") {
      if (!state.reachData && !state.reachLoading && !state.reachError) loadReach();
      else renderReach();
    } else renderRunLog();
    return;
  }
  state.activeTab = name;
  renderTabs();
  if (name === "network") {
    renderNetwork();
    if (!state.stateData && !state.stateLoading && !state.stateError) loadState();
  } else if (name === "reach") {
    if (!state.reachData && !state.reachLoading && !state.reachError) loadReach();
    else renderReach();
  } else if (name === "runs") {
    renderRunLog();
  }
}

/* ------------------------------------------------------------------ */
/* Loading / run lifecycle                                             */
/* ------------------------------------------------------------------ */

function markUnauthorized() {
  if (state.authRequired) return;
  state.authRequired = true;
  state.healthLoading = false;
  state.scenariosLoading = false;
  state.runsLoading = false;
  state.stateLoading = false;
  state.reachLoading = false;
  state.runActionPending = false;
  state.cancelPending = false;
  state.retrying = false;
  stopPolling();
  renderAuthRequired();
}

async function loadHealth() {
  state.healthLoading = true;
  state.healthError = null;
  renderSidebarStatus();
  renderNotices();
  renderRunControls();
  renderTopbar();
  let ok = false;
  try {
    const data = await api("/health");
    if (!data || typeof data !== "object") {
      throw new ApiError(502, "bad_response", "Health check returned an unexpected response.");
    }
    state.health = data;
    state.healthError = null;
    state.mode = resolveModeFor(selectedScenario(), state.mode);
    ok = true;
  } catch (err) {
    if (isUnauthorized(err)) {
      state.health = null;
      state.healthError = null;
      ok = false;
    } else {
      state.health = null;
      state.healthError = errorMessage(err);
      ok = false;
    }
  } finally {
    state.healthLoading = false;
    if (!state.authRequired) {
      state.mode = resolveModeFor(selectedScenario(), state.mode);
    }
    renderSidebarStatus();
    renderProvider();
    renderNotices();
    renderBrief();
    renderTopbar();
  }
  return ok;
}

function syncReachAgentToScenario(force = false) {
  if (!state.reachData) return;
  const agents = Array.isArray(state.reachData.agents) ? state.reachData.agents.filter((a) => a && typeof a === "object") : [];
  if (!agents.length) {
    state.reachAgent = "";
    state.reachAgentTouched = false;
    return;
  }
  if (!force && state.reachAgentTouched && agents.some((a) => str(a.agent) === state.reachAgent)) return;
  const s = selectedScenario();
  const wanted = s && s.agent ? looseKey(s.agent) : "";
  let match = wanted
    ? agents.find((a) => looseKey(a.agent) === wanted || looseKey(a.name) === wanted)
    : null;
  if (!match) match = agents.find((a) => str(a.agent) === state.reachAgent) || agents[0];
  state.reachAgent = str(match.agent || "");
  state.reachAgentTouched = false;
}

async function loadScenarios() {
  state.scenariosLoading = true;
  state.scenariosError = null;
  if (!state.scenarios.length) {
    renderScenarioList();
    renderBrief();
  }
  try {
    const data = await api("/scenarios");
    const rawList = data && Array.isArray(data.scenarios) ? data.scenarios : [];
    const list = rawList
      .filter((s) => s && typeof s === "object" && s.id !== null && s.id !== undefined && s.id !== "")
      .map((s) => (typeof s.id === "string" ? s : { ...s, id: String(s.id) }));
    state.scenarios = list;
    state.scenariosError = null;
    state.scenariosLoading = false;
    if (!state.selectedScenarioId || !list.some((s) => s.id === state.selectedScenarioId)) {
      state.selectedScenarioId = list.length ? list[0].id : null;
      delete el.taskInput.dataset.scenarioId;
    }
    state.mode = resolveModeFor(selectedScenario(), state.mode);
    syncReachAgentToScenario();
    renderScenarioList();
    renderProvider();
    renderBrief();
    renderTopbar();
    renderNotices();
    if (state.reachData) renderReach();
    return true;
  } catch (err) {
    if (isUnauthorized(err)) return false;
    state.scenarios = [];
    state.selectedScenarioId = null;
    state.scenariosError = err;
    state.scenariosLoading = false;
    renderScenarioList();
    renderProvider();
    renderBrief();
    renderTopbar();
    renderNotices();
    return false;
  }
}

function selectScenario(id) {
  if (controlsLocked() || state.authRequired) return;
  const s = state.scenarios.find((x) => x.id === id);
  if (!s || state.selectedScenarioId === id) return;
  state.selectedScenarioId = id;
  state.mode = resolveModeFor(s, state.mode);
  state.runActionError = null;
  syncReachAgentToScenario(true);
  renderScenarioList();
  renderProvider();
  renderBrief();
  renderTopbar();
  renderNotices();
  if (state.reachData) renderReach();
}

function setMode(mode) {
  if (state.authRequired || controlsLocked()) return;
  if (mode !== "demo" && mode !== "live") return;
  const avail = modeAvailability(selectedScenario());
  if (!avail[mode] || state.mode === mode) return;
  state.mode = mode;
  state.runActionError = null;
  renderProvider();
  renderRunControls();
  renderTopbar();
}

async function loadRuns(opts = {}) {
  const silent = !!opts.silent;
  if (!silent) {
    state.runsLoading = true;
    state.runsError = null;
    renderRunLog();
  }
  try {
    const data = await api("/runs");
    if (state.authRequired) return false;
    const runs = data && Array.isArray(data.runs) ? data.runs.filter((r) => r && typeof r === "object" && r.run_id) : [];
    const activeId = data && data.active_run_id !== null && data.active_run_id !== undefined && data.active_run_id !== ""
      ? String(data.active_run_id)
      : null;
    state.runs = runs;
    state.runsError = null;
    state.runsLoading = false;
    state.activeRunId = activeId;
    const attach = !!activeId && state.viewedRunId !== activeId;
    renderTabs();
    renderRunLog();
    renderSidebarStatus();
    renderScenarioList();
    renderProvider();
    renderBrief();
    renderTopbar();
    if (attach) {
      openRun(activeId, { origin: "active" });
    }
    return true;
  } catch (err) {
    if (isUnauthorized(err)) {
      state.runsLoading = false;
      return false;
    }
    state.runsError = err;
    state.runsLoading = false;
    renderRunLog();
    renderTopbar();
    return false;
  }
}

async function loadState(opts = {}) {
  const silent = !!opts.silent;
  const seq = ++state.stateReqSeq;
  state.stateLoading = true;
  state.stateError = null;
  if (!silent) {
    if (state.activeTab === "network") renderNetwork();
  } else if (state.activeTab === "network") {
    renderNetwork();
  }
  try {
    const data = await api("/state");
    if (seq !== state.stateReqSeq) return;
    state.stateData = data && typeof data === "object" ? data : null;
    state.stateError = null;
    state.stateLoading = false;
    state.stateUpdatedAt = new Date();
    renderNotices();
    if (state.activeTab === "network") renderNetwork();
  } catch (err) {
    if (isUnauthorized(err)) return;
    if (seq !== state.stateReqSeq) return;
    state.stateError = err;
    state.stateLoading = false;
    renderNotices();
    if (state.activeTab === "network") renderNetwork();
  }
}

async function loadReach() {
  const seq = ++state.reachReqSeq;
  state.reachLoading = true;
  state.reachError = null;
  renderReach();
  try {
    const data = await api("/reach");
    if (seq !== state.reachReqSeq) return;
    state.reachData = data && typeof data === "object" ? data : { agents: [] };
    state.reachError = null;
    state.reachLoading = false;
    state.reachUpdatedAt = new Date();
    const agents = Array.isArray(state.reachData.agents) ? state.reachData.agents : [];
    if (!state.reachAgent || !agents.some((a) => str(a.agent) === state.reachAgent)) {
      syncReachAgentToScenario();
      const refreshed = Array.isArray(state.reachData.agents) ? state.reachData.agents : [];
      if (!state.reachAgent && refreshed.length) state.reachAgent = str(refreshed[0].agent || "");
    }
    renderReach();
  } catch (err) {
    if (isUnauthorized(err)) return;
    if (seq !== state.reachReqSeq) return;
    state.reachError = err;
    state.reachLoading = false;
    renderReach();
  }
}

function stopPolling() {
  state.pollGeneration += 1;
  if (pollTimer !== null) {
    window.clearTimeout(pollTimer);
    pollTimer = null;
  }
  state.polling = false;
}

function announceEventsSafe(fresh, run, runChanged) {
  announceEvents(fresh, run, runChanged);
}

function startPolling(runId) {
  stopPolling();
  const gen = state.pollGeneration;
  state.polling = true;
  state.drainTries = 0;

  const schedule = (delay) => {
    if (gen !== state.pollGeneration || !state.polling) return;
    pollTimer = window.setTimeout(tick, delay);
  };

  const tick = async () => {
    if (gen !== state.pollGeneration || !state.polling || state.viewedRunId !== runId) return;
    let delay = POLL_MS;
    try {
      const data = await api(`/runs/${encodeURIComponent(runId)}/events?after=${state.lastSeq}`);
      if (gen !== state.pollGeneration || state.viewedRunId !== runId) return;

      const incoming = normalizeEvents(data && data.events);
      const fresh = incoming.filter((ev) => ev.seq > state.lastSeq);
      if (fresh.length) {
        state.events = state.events.concat(fresh).sort((a, b) => a.seq - b.seq);
        state.lastSeq = state.events[state.events.length - 1].seq;
        markArrivals(fresh);
      }

      let runChanged = false;
      if (data && data.run && typeof data.run === "object") {
        const nextJson = JSON.stringify(data.run);
        if (nextJson !== JSON.stringify(state.viewedRun)) {
          state.viewedRun = data.run;
          runChanged = true;
        }
      }
      const hadPollError = !!state.pollError;
      state.pollError = null;

      const run = state.viewedRun;
      const terminal = !!(run && isTerminalStatus(run.status));
      let drain = false;
      if (terminal) {
        const targetSeq = numOrNull(run.last_event_seq);
        if (targetSeq !== null && targetSeq > state.lastSeq && state.drainTries < 8) {
          state.drainTries += 1;
          drain = true;
        }
      }

      const shouldRender = fresh.length > 0 || runChanged || hadPollError;

      if (drain) {
        if (shouldRender) {
          renderTopbar();
          renderTimeline();
          renderTimelineAlert();
          if (state.activeTab === "runs") renderRunLog();
          if (state.activeTab === "network" && getViewHighlights().signature !== state.networkHighlightSig) renderNetwork();
        }
        schedule(140);
        return;
      }

      if (terminal) {
        state.drainTries = 0;
        state.polling = false;
        const wasActive = state.activeRunId === runId;
        if (wasActive) {
          state.activeRunId = null;
          state.cancelPending = false;
        }
        renderSidebarStatus();
        renderScenarioList();
        renderProvider();
        renderBrief();
        renderTopbar();
        renderTimeline();
        renderTimelineAlert();
        renderRunLog();
        if (state.activeTab === "network") renderNetwork();
        announceEventsSafe(fresh, run, runChanged);
        loadRuns({ silent: true });
        loadState({ silent: true });
        return;
      }

      state.drainTries = 0;
      if (shouldRender) {
        renderTopbar();
        renderTimeline();
        renderTimelineAlert();
        if (state.activeTab === "runs") renderRunLog();
        if (state.activeTab === "network" && getViewHighlights().signature !== state.networkHighlightSig) renderNetwork();
      }
      announceEventsSafe(fresh, run, runChanged);
      delay = POLL_MS;
    } catch (err) {
      if (gen !== state.pollGeneration || state.viewedRunId !== runId) return;
      if (isUnauthorized(err)) {
        state.polling = false;
        return;
      }
      const fatal = err instanceof ApiError && err.status === 404;
      state.pollError = {
        message: errorMessage(err),
        status: err instanceof ApiError ? err.status : 0,
        fatal,
      };
      renderTimelineAlert();
      renderTopbar();
      if (fatal) {
        state.polling = false;
        renderTimeline();
        return;
      }
      delay = POLL_RETRY_MS;
    }
    schedule(delay);
  };

  schedule(POLL_MS);
}

async function openRun(runId, opts = {}) {
  if (!runId || state.authRequired) return;
  const id = String(runId);
  if (state.activeRunId && id !== state.activeRunId) return;
  if (state.openingRunId === id) return;

  stopPolling();
  state.viewedRunId = id;
  state.openingRunId = id;
  state.viewOrigin = opts.origin || "history";
  state.viewedRun = opts.seedRun || null;
  state.viewedRunLoading = true;
  state.viewedRunError = null;
  state.events = [];
  state.lastSeq = 0;
  state.pollError = null;
  state.cancelPending = false;
  clearArrivals();

  renderTopbar();
  renderTimeline();
  renderTimelineAlert();
  renderRunLog();
  renderBrief();
  renderProvider();
  renderSidebarStatus();

  let runData = null;
  let eventsData = null;
  try {
    const encoded = encodeURIComponent(id);
    const [runResp, eventsResp] = await Promise.all([
      api(`/runs/${encoded}`),
      api(`/runs/${encoded}/events?after=0`),
    ]);
    runData = runResp && runResp.run && typeof runResp.run === "object" ? runResp.run : null;
    eventsData = eventsResp && typeof eventsResp === "object" ? eventsResp : {};
  } catch (err) {
    if (state.viewedRunId !== id) return;
    state.openingRunId = null;
    state.viewedRunLoading = false;
    if (isUnauthorized(err)) return;
    state.viewedRunError = err;
    renderTopbar();
    renderTimeline();
    renderRunLog();
    renderBrief();
    return;
  }

  if (state.viewedRunId !== id) return;
  state.openingRunId = null;
  state.viewedRunLoading = false;

  const run = (eventsData && eventsData.run && typeof eventsData.run === "object" ? eventsData.run : null) || runData || opts.seedRun || null;
  state.viewedRun = run;
  state.events = normalizeEvents(eventsData && eventsData.events);
  state.lastSeq = state.events.length ? state.events[state.events.length - 1].seq : 0;
  state.viewedRunError = null;

  if (run && isTerminalStatus(run.status)) {
    if (state.activeRunId === id) {
      state.activeRunId = null;
      state.cancelPending = false;
    }
  } else if (run && run.status === "running") {
    state.activeRunId = id;
  }

  renderSidebarStatus();
  renderScenarioList();
  renderProvider();
  renderBrief();
  renderTopbar();
  renderTimeline();
  renderTimelineAlert();
  renderRunLog();
  if (state.activeTab === "network") renderNetwork();

  if (run && run.status === "running") {
    startPolling(id);
    loadRuns({ silent: true });
  } else if (run && opts.origin === "active") {
    loadRuns({ silent: true });
    loadState({ silent: true });
  }
}

async function startRun() {
  if (state.authRequired || controlsLocked()) return;
  const scenario = selectedScenario();
  if (!scenario) return;
  const avail = modeAvailability(scenario);
  if (!daemonReachable() || !avail[state.mode]) return;

  const mode = state.mode;
  const rawTask = state.taskDrafts.has(scenario.id) ? state.taskDrafts.get(scenario.id) : el.taskInput.value || scenario.task || "";
  const task = str(rawTask).trim();
  const body = { scenario_id: scenario.id, mode };
  if (task) body.task = task;

  state.runActionPending = true;
  state.runActionError = null;
  renderScenarioList();
  renderProvider();
  renderRunControls();
  renderTopbar();

  try {
    const data = await api("/runs", { method: "POST", body });
    const run = data && data.run && typeof data.run === "object" ? data.run : null;
    if (!run || !run.run_id) {
      throw new ApiError(502, "bad_response", "The server accepted the run but returned no run record.");
    }
    state.runActionPending = false;
    state.activeRunId = String(run.run_id);
    state.cancelPending = false;
    renderScenarioList();
    renderProvider();
    renderRunControls();
    renderSidebarStatus();
    await openRun(String(run.run_id), { origin: "active", seedRun: run });
    if (!state.authRequired && window.matchMedia && window.matchMedia("(max-width: 1239px)").matches) {
      el.timelineSection.scrollIntoView({ behavior: prefersReducedMotion() ? "auto" : "smooth", block: "start" });
    }
  } catch (err) {
    state.runActionPending = false;
    if (isUnauthorized(err)) return;
    let title = "Run request failed";
    let message = errorMessage(err);
    if (err instanceof ApiError && err.type === "run_active") {
      title = "A run is already active";
      message = `Finish or cancel the active run before starting another.${err.message ? ` (${err.message})` : ""}`;
    } else if (err instanceof ApiError && err.type === "daemon_unavailable") {
      title = "rodentd is unavailable";
      message = `The run could not start because the daemon is not reachable. Start rodentd and retry health.${err.message ? ` (${err.message})` : ""}`;
    } else if (err instanceof ApiError && err.type === "key_unavailable") {
      title = "Live key unavailable";
      message = `${err.message} Check the key setup hint under Provider.`;
    } else if (err instanceof ApiError && err.type === "scenario_not_found") {
      title = "Scenario not found";
      message = `${err.message} Refresh scenarios and choose another one.`;
    }
    state.runActionError = { title, message };
    renderScenarioList();
    renderProvider();
    renderRunControls();
    renderTopbar();
    if (err instanceof ApiError && err.type === "run_active") {
      await loadRuns({ silent: true });
    }
    if (err instanceof ApiError && (err.type === "daemon_unavailable" || err.type === "key_unavailable")) {
      await loadHealth();
    }
    renderNotices();
    renderBrief();
  }
}

async function cancelRun() {
  const runId = state.activeRunId || (state.viewedRun && state.viewedRun.status === "running" ? str(state.viewedRun.run_id) : "");
  if (!runId || state.cancelPending || state.authRequired) return;
  state.cancelPending = true;
  state.runActionError = null;
  renderRunControls();
  renderTopbar();
  updateTimelineMeta();
  try {
    const data = await api(`/runs/${encodeURIComponent(runId)}/cancel`, { method: "POST", body: {} });
    state.cancelPending = false;
    const run = data && data.run && typeof data.run === "object" ? data.run : null;
    if (run && state.viewedRunId === runId) {
      state.viewedRun = run;
      if (isTerminalStatus(run.status) && state.activeRunId === runId) {
        state.activeRunId = null;
      }
      if (state.activeRunId !== runId && state.polling) {
        stopPolling();
      }
    }
    renderRunControls();
    renderTopbar();
    updateTimelineMeta();
    renderRunLog();
    if (run && isTerminalStatus(run.status)) {
      renderTimeline();
      loadRuns({ silent: true });
      loadState({ silent: true });
    }
  } catch (err) {
    state.cancelPending = false;
    if (isUnauthorized(err)) return;
    const title = "Cancel failed";
    let message;
    if (err instanceof ApiError && err.status === 409) {
      message = "That run is no longer active. Refreshing the bench.";
      await loadRuns({ silent: true });
      if (state.viewedRunId === runId && !state.activeRunId && state.viewedRun && state.viewedRun.status === "running") {
        openRun(runId, { origin: "history" });
      }
    } else {
      message = `Could not cancel the run: ${errorMessage(err)}`;
    }
    state.runActionError = { title, message };
    renderBrief();
    renderRunControls();
    renderTopbar();
    updateTimelineMeta();
  }
}

async function retryConnection() {
  if (state.retrying || state.authRequired) return;
  state.retrying = true;
  state.runActionError = null;
  renderSidebarStatus();
  renderNotices();
  renderRunControls();
  await loadHealth();
  if (state.authRequired) {
    state.retrying = false;
    return;
  }
  await loadScenarios();
  if (state.authRequired) {
    state.retrying = false;
    return;
  }
  await loadRuns();
  if (state.authRequired) {
    state.retrying = false;
    return;
  }
  state.retrying = false;
  renderSidebarStatus();
  renderNotices();
  renderProvider();
  renderBrief();
  renderRunControls();
  renderTopbar();
  loadState({ silent: !!state.stateData });
  if (state.activeTab === "reach" && (state.reachError || !state.reachData)) loadReach();
  else if (state.reachData) renderReach();
  if (state.activeTab === "network") renderNetwork();
}

/* ------------------------------------------------------------------ */
/* Events + init                                                       */
/* ------------------------------------------------------------------ */

function bindEvents() {
  el.modeDemo.addEventListener("click", () => setMode("demo"));
  el.modeLive.addEventListener("click", () => setMode("live"));
  el.retryHealth.addEventListener("click", () => retryConnection());
  el.runButton.addEventListener("click", () => startRun());
  el.cancelButton.addEventListener("click", () => cancelRun());
  el.topbarCancelBtn.addEventListener("click", () => cancelRun());

  el.resetTask.addEventListener("click", () => {
    if (state.authRequired || controlsLocked()) return;
    const s = selectedScenario();
    if (!s) return;
    state.taskDrafts.delete(s.id);
    el.taskInput.value = s.task ? String(s.task) : "";
    el.taskInput.focus();
  });

  el.taskInput.addEventListener("input", () => {
    const s = selectedScenario();
    if (!s) return;
    state.taskDrafts.set(s.id, el.taskInput.value);
  });

  el.topbarLogBtn.addEventListener("click", () => {
    if (state.authRequired) return;
    setActiveTab("runs");
    if (el.observatorySection.scrollIntoView) {
      el.observatorySection.scrollIntoView({ behavior: prefersReducedMotion() ? "auto" : "smooth", block: "start" });
    }
    const tab = byId(TAB_IDS.runs.tab);
    if (tab) tab.focus({ preventScroll: true });
  });

  el.tabsContainer.addEventListener("click", (event) => {
    const target = event.target && event.target.closest ? event.target.closest('[role="tab"]') : null;
    if (!target || !el.tabsContainer.contains(target)) return;
    const name = TAB_ORDER.find((n) => TAB_IDS[n].tab === target.id);
    if (name) setActiveTab(name);
  });

  el.tabsContainer.addEventListener("keydown", (event) => {
    const target = event.target && event.target.closest ? event.target.closest('[role="tab"]') : null;
    if (!target || !el.tabsContainer.contains(target)) return;
    const idx = TAB_ORDER.findIndex((n) => TAB_IDS[n].tab === target.id);
    if (idx < 0) return;
    let next = idx;
    if (event.key === "ArrowRight") next = (idx + 1) % TAB_ORDER.length;
    else if (event.key === "ArrowLeft") next = (idx - 1 + TAB_ORDER.length) % TAB_ORDER.length;
    else if (event.key === "Home") next = 0;
    else if (event.key === "End") next = TAB_ORDER.length - 1;
    else return;
    event.preventDefault();
    const name = TAB_ORDER[next];
    setActiveTab(name);
    const nextTab = byId(TAB_IDS[name].tab);
    if (nextTab) nextTab.focus();
  });
}

async function init() {
  hydrateIcons(document);
  bindEvents();
  renderTabs();
  renderSidebarAll();
  renderBrief();
  renderTopbar();
  renderTimeline();
  renderTimelineAlert();
  renderNetwork();
  renderRunLog();

  await loadHealth();
  if (state.authRequired) return;

  await loadScenarios();
  if (state.authRequired) return;

  await loadRuns();
  if (state.authRequired) return;

  loadState();
}

init();
