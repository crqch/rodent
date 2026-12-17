package engine

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/crqch/rodent/internal/model"
	"github.com/crqch/rodent/internal/netstack"
)

const (
	maxPayloadBytes = 1024
	defaultTTL      = 64
	tcpFlowPackets  = 8
	udpFlowPackets  = 2
)

// TraceOptions tune a single emulated flow.
type TraceOptions struct {
	Payload    string
	Port       int    // 0 = destination's configured port
	Protocol   string // "" = destination's configured protocol (agents are TCP)
	TTL        int    // 0 = 64
	MaxPayload int    // 0 => existing default 1024; when >0 use that limit
}

// Completion supplies the result of executing an authorized flow on the
// destination host.
type Completion struct {
	Response  string
	BytesResp int    // if < 0, use len(Response)
	Summary   string // optional override for the SVC step detail
	Synthetic bool   // adds " (synthetic)" to the SVC step title when true
}

// Authorization is the outcome of Authorize. An allowed authorization can be
// completed later by any Engine holding the same state.
type Authorization struct {
	FlowID  string `json:"flow_id"`
	Allowed bool   `json:"allowed"`
	Trace   *Trace `json:"trace"`
}

// ErrPendingNotFound is returned when completing a flow whose pending
// authorization is missing or expired.
var ErrPendingNotFound = errors.New("pending flow not found")

// Endpoint is the decoded view of a flow's source or destination host.
type Endpoint struct {
	Kind     string `json:"kind,omitempty"`
	ID       string `json:"id,omitempty"`
	Name     string `json:"name"`
	FQDN     string `json:"fqdn,omitempty"`
	IP       string `json:"ip,omitempty"`
	MAC      string `json:"mac,omitempty"`
	Port     int    `json:"port,omitempty"`
	Protocol string `json:"protocol,omitempty"`
	LanID    string `json:"lan,omitempty"`
	LanName  string `json:"lan_name,omitempty"`
	VLAN     int    `json:"vlan,omitempty"`
	SiteID   string `json:"site,omitempty"`
	SiteName string `json:"site_name,omitempty"`
	Role     string `json:"role,omitempty"`
	Risk     string `json:"risk,omitempty"`
}

// Step is one hop or protocol event in a flow trace.
type Step struct {
	Layer       string     `json:"layer"`  // dns, fw, arp, l2, l3, wan, tcp, udp, svc, ct, l4
	Status      string     `json:"status"` // ok | deny | info
	Title       string     `json:"title"`
	Detail      string     `json:"detail,omitempty"`
	Chain       string     `json:"chain,omitempty"`
	LanID       string     `json:"lan_id,omitempty"`
	RuleID      string     `json:"rule_id,omitempty"`
	DefaultDeny bool       `json:"default_deny,omitempty"`
	Eval        []RuleEval `json:"eval,omitempty"`
}

// Trace is the complete result of routing one request through the emulator.
type Trace struct {
	FlowID        string     `json:"flow_id"`
	At            time.Time  `json:"at"`
	Verdict       string     `json:"verdict"` // delivered | blocked
	Code          string     `json:"code"`
	Summary       string     `json:"summary"`
	Src           Endpoint   `json:"src"`
	Dst           Endpoint   `json:"dst"`
	Protocol      string     `json:"protocol,omitempty"`
	SrcPort       int        `json:"src_port,omitempty"`
	DstPort       int        `json:"dst_port,omitempty"`
	TTLStart      int        `json:"ttl_start,omitempty"`
	TTLEnd        int        `json:"ttl_end,omitempty"`
	Payload       string     `json:"payload"`
	DNS           *DNSAnswer `json:"dns,omitempty"`
	Steps         []Step     `json:"steps"`
	Response      string     `json:"response,omitempty"`
	Packets       int        `json:"packets"`
	BytesReq      int        `json:"bytes_req"`
	BytesResp     int        `json:"bytes_resp"`
	EgressRuleID  string     `json:"egress_rule_id,omitempty"`
	IngressRuleID string     `json:"ingress_rule_id,omitempty"`
	LinkID        string     `json:"link_id,omitempty"`
	Seq           uint32     `json:"seq"`
	Path          string     `json:"path,omitempty"`
}

func hostEndpoint(h *model.Host, lan *model.Lan, site *model.Site, port int, protocol string) Endpoint {
	return Endpoint{
		Kind: h.Kind, ID: h.ID, Name: h.Name, FQDN: h.FQDN, IP: h.IP, MAC: h.MAC,
		Port: port, Protocol: protocol, LanID: lan.ID, LanName: lan.Name, VLAN: lan.VLAN,
		SiteID: site.ID, SiteName: site.Name, Role: h.Role, Risk: h.Risk,
	}
}

func hostByFQDN(t *model.Topology, fqdn string) *model.Host {
	for i := range t.Agents {
		if t.Agents[i].FQDN == fqdn {
			return t.AgentHost(&t.Agents[i])
		}
	}
	for i := range t.Tools {
		if t.Tools[i].FQDN == fqdn {
			h := t.ToolHost(&t.Tools[i])
			return h
		}
	}
	return nil
}

// hostByIPForSite finds the host that owns an IP literal. Sites may reuse
// private address space, so a host in the source site wins; otherwise the
// match must be unique across all other sites.
func hostByIPForSite(t *model.Topology, ip, preferSiteID string) (*model.Host, error) {
	var matches []*model.Host
	for i := range t.Agents {
		if t.Agents[i].IP == ip {
			h := t.AgentHost(&t.Agents[i])
			if h.SiteID == preferSiteID {
				return h, nil
			}
			matches = append(matches, h)
		}
	}
	for i := range t.Tools {
		if t.Tools[i].IP == ip {
			h := t.ToolHost(&t.Tools[i])
			if h.SiteID == preferSiteID {
				return h, nil
			}
			matches = append(matches, h)
		}
	}
	if len(matches) == 1 {
		return matches[0], nil
	}
	if len(matches) > 1 {
		var where []string
		for _, h := range matches {
			where = append(where, h.SiteID)
		}
		return nil, fmt.Errorf("IP %s is ambiguous across sites (%s); use a hostname instead", ip, strings.Join(where, ", "))
	}
	return nil, nil
}

func term(proto string, port int) string {
	if port == 0 {
		return proto
	}
	return fmt.Sprintf("%s/%d", proto, port)
}

func dnsStep(ans DNSAnswer) Step {
	step := Step{Layer: "dns", Status: "ok"}
	prefix := ""
	if len(ans.CNAMEs) > 0 {
		prefix = strings.Join(ans.CNAMEs, " · ") + " = "
	}
	if ans.Literal {
		step.Title = fmt.Sprintf("literal %s", ans.IP)
		step.Detail = "no DNS query"
		return step
	}
	if ans.RCode != "NOERROR" {
		step.Status = "deny"
		name := ans.FQDN
		if name == "" {
			name = ans.Query
		}
		step.Title = fmt.Sprintf("%s %s", ans.RCode, name)
		step.Detail = ans.Detail
		if len(ans.Attempts) > 1 {
			step.Detail += fmt.Sprintf(" · tried %s", strings.Join(ans.Attempts, ", "))
		}
		return step
	}
	step.Title = fmt.Sprintf("%s%s = %s", prefix, ans.FQDN, ans.IP)
	parts := []string{"zone " + ans.Zone, fmt.Sprintf("ttl %ds", ans.TTL)}
	if ans.Cached {
		parts = append(parts, "cache hit")
	} else {
		parts = append(parts, "cache miss")
	}
	if ans.Remote {
		if ans.ViaLink != "" {
			parts = append(parts, fmt.Sprintf("remote via %s (%s)", ans.ViaLink, ans.ViaStatus))
		} else {
			parts = append(parts, "remote, no WAN peering")
		}
	}
	step.Detail = strings.Join(parts, " · ")
	return step
}

func firewallStep(res ChainResult) Step {
	step := Step{
		Layer: "fw", Chain: res.Chain, LanID: res.LanID,
		DefaultDeny: res.DefaultDeny, Eval: res.Evaluated,
	}
	where := res.Chain + "@" + res.LanID
	if res.Matched != nil {
		r := res.Matched
		step.RuleID = r.ID
		step.Status = "ok"
		if r.Action == "deny" {
			step.Status = "deny"
		}
		step.Title = fmt.Sprintf("%s %s · %s", strings.ToUpper(r.Action), r.ID, where)
		step.Detail = model.RuleSummary(*r)
		if r.Note != "" {
			step.Detail += " — " + r.Note
		}
		return step
	}
	step.Status = "deny"
	step.Title = fmt.Sprintf("DENY default · %s", where)
	step.Detail = fmt.Sprintf("no matching rule after %d evaluated (default deny)", len(res.Evaluated))
	return step
}

// FDBEntry returns a learned forwarding entry for inspection and tests.
func (e *Engine) FDBEntry(siteID string, vlan int, mac string) *FDBEntry {
	return e.findFDB(siteID, vlan, mac)
}

func (e *Engine) findFDB(siteID string, vlan int, mac string) *FDBEntry {
	for i := range e.State.Runtime.FDB {
		f := &e.State.Runtime.FDB[i]
		if f.SiteID == siteID && f.VLAN == vlan && f.MAC == mac {
			return f
		}
	}
	return nil
}

func (e *Engine) learnFDB(siteID string, vlan int, mac, port, device string) bool {
	if f := e.findFDB(siteID, vlan, mac); f != nil {
		f.Port, f.Device, f.Frames = port, device, f.Frames+1
		f.UpdatedAt = e.now()
		return false
	}
	e.State.Runtime.FDB = append(e.State.Runtime.FDB, FDBEntry{
		SiteID: siteID, VLAN: vlan, MAC: mac, Port: port, Device: device,
		Frames: 1, UpdatedAt: e.now(),
	})
	return true
}

func (e *Engine) arpLearn(device string, lan *model.Lan, ip string) (mac string, learned bool) {
	mac = model.MACForIP(ip)
	for i := range e.State.Runtime.ARP {
		a := &e.State.Runtime.ARP[i]
		if a.Device == device && a.LanID == lan.ID && a.IP == ip {
			a.MAC = mac
			return mac, false
		}
	}
	e.State.Runtime.ARP = append(e.State.Runtime.ARP, ARPEntry{
		Device: device, LanID: lan.ID, IP: ip, MAC: mac, LearnedAt: e.now(),
	})
	return mac, true
}

func portDevice(siteID, port string) string {
	if port == "trunk" {
		return "edge-" + siteID
	}
	return port
}

// SwitchOutcome is the result of forwarding one frame through a site switch.
type SwitchOutcome struct {
	SiteID      string
	VLAN        int
	IngressPort string
	EgressPort  string
	Flood       bool
	FDBKnown    bool
}

// switchForward emulates an 802.1Q-aware L2 switch: it validates the frame,
// enforces the access/trunk VLAN, learns the source MAC in the FDB for that
// VLAN, and either unicasts to a known port or floods the VLAN.
func (e *Engine) switchForward(siteID string, vlan int, ingressPort string, frame []byte, intendedEgress string) (SwitchOutcome, error) {
	out := SwitchOutcome{SiteID: siteID, VLAN: vlan, IngressPort: ingressPort}
	eth, err := netstack.ParseEthernet(frame)
	if err != nil {
		return out, fmt.Errorf("switch: %w", err)
	}
	if int(eth.VLAN) != vlan {
		return out, fmt.Errorf("switch: frame vlan %d rejected on vlan %d port %q", eth.VLAN, vlan, ingressPort)
	}
	if _, err := netstack.InspectFrame(frame); err != nil {
		return out, fmt.Errorf("switch: %w", err)
	}
	e.learnFDB(siteID, vlan, eth.Src.String(), ingressPort, portDevice(siteID, ingressPort))
	if dst := e.findFDB(siteID, vlan, eth.Dst.String()); dst != nil && dst.Port != ingressPort {
		out.EgressPort, out.FDBKnown = dst.Port, true
		return out, nil
	}
	out.EgressPort, out.Flood = intendedEgress, true
	return out, nil
}

func l2Step(siteID string, out SwitchOutcome, acceptedBy string) Step {
	title := fmt.Sprintf("sw-%s vlan %d · %s → %s", siteID, out.VLAN, out.IngressPort, out.EgressPort)
	detail := "unicast, FDB hit"
	if out.Flood {
		if out.EgressPort == "trunk" {
			detail = fmt.Sprintf("FDB miss, flooded to VLAN %d ports + trunk; accepted by edge-%s", out.VLAN, siteID)
		} else {
			detail = fmt.Sprintf("FDB miss, flooded in VLAN %d; accepted by %s", out.VLAN, acceptedBy)
		}
	}
	return Step{Layer: "l2", Status: "ok", Title: title, Detail: detail}
}

func (e *Engine) recordLinkTransit(linkID string, flows, packets, bytes int) {
	stats := e.State.Runtime.LinkStats[linkID]
	stats.Flows += flows
	stats.Packets += packets
	stats.Bytes += bytes
	e.State.Runtime.LinkStats[linkID] = stats
}

func renderReply(tpl string, payload, srcID, dstID string, dstPort int, seq uint32, bytes int) string {
	repl := strings.NewReplacer(
		"{payload}", payload,
		"{src}", srcID,
		"{dst}", dstID,
		"{bytes}", strconv.Itoa(bytes),
		"{seq}", strconv.FormatUint(uint64(seq), 10),
		"{port}", strconv.Itoa(dstPort),
	)
	return repl.Replace(tpl)
}

func oneLine(s string) string {
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	return strings.TrimSpace(s)
}

func listenerAccepts(h *model.Host, protocol string, port int) bool {
	if h.Kind == "agent" {
		return protocol == "tcp" && port == h.Port
	}
	return protocol == h.Protocol && port == h.Port
}

// Trace routes one request through the emulated network and commits all of
// its effects: rule hit counters, FDB/ARP learning, DNS cache, conntrack,
// WAN counters, and the event log.
func (e *Engine) Trace(srcRef, target string, opts TraceOptions) (*Trace, error) {
	auth, err := e.Authorize(srcRef, target, opts)
	if err != nil {
		return nil, err
	}
	if !auth.Allowed {
		return auth.Trace, nil
	}
	tr := auth.Trace
	tpl := "{dst} inbox accepted {bytes} B from {src} (seq {seq})."
	if tr.Dst.Kind == "tool" {
		if tool := e.State.Topology.Tool(tr.Dst.ID); tool != nil {
			tpl = tool.Reply
		}
	}
	reply := renderReply(tpl, tr.Payload, tr.Src.ID, tr.Dst.ID, tr.DstPort, tr.Seq, len(tr.Payload))
	return e.Complete(auth, Completion{Response: reply, BytesResp: len(reply), Synthetic: true})
}

// Authorize runs the network path for one request up to delivery and, for
// allowed flows, records a pending authorization for later completion. Blocked
// flows are fully finalized immediately.
func (e *Engine) Authorize(srcRef, target string, opts TraceOptions) (*Authorization, error) {
	e.Prune()
	topo := &e.State.Topology
	srcAgent, err := e.ResolveAgent(srcRef)
	if err != nil {
		return nil, err
	}
	srcLan := topo.Lan(srcAgent.LanID)
	srcSite := topo.Site(srcLan.SiteID)
	srcHost := topo.AgentHost(srcAgent)
	srcIP := srcHost.Addr()

	if opts.TTL == 0 {
		opts.TTL = defaultTTL
	}
	if opts.TTL < 1 || opts.TTL > 255 {
		return nil, fmt.Errorf("ttl must be between 1 and 255")
	}
	if opts.Port < 0 || opts.Port > 65535 {
		return nil, fmt.Errorf("port must be between 1 and 65535")
	}
	maxPayload := maxPayloadBytes
	if opts.MaxPayload > 0 {
		maxPayload = opts.MaxPayload
	}
	if len(opts.Payload) > maxPayload {
		return nil, fmt.Errorf("payload is %d bytes; the emulator accepts at most %d", len(opts.Payload), maxPayload)
	}
	if strings.TrimSpace(target) == "" {
		return nil, fmt.Errorf("destination is empty")
	}
	opts.Protocol = strings.ToLower(strings.TrimSpace(opts.Protocol))
	if opts.Protocol != "" && opts.Protocol != "tcp" && opts.Protocol != "udp" {
		return nil, fmt.Errorf("protocol must be tcp or udp")
	}
	now := e.now()

	// ---- 1. DNS -----------------------------------------------------------
	dnsAns, err := e.resolveName(srcAgent, target)
	if err != nil {
		return nil, err
	}
	if dnsAns.RCode != "NOERROR" {
		flowNum := e.State.Runtime.NextFlowID
		e.State.Runtime.NextFlowID++
		flowID := fmt.Sprintf("fl-%06d", flowNum)
		srcPort := 49152 + int((flowNum-1)%16384)
		tr := &Trace{
			FlowID: flowID, At: now, Verdict: "blocked", Code: "DNS_" + dnsAns.RCode,
			Src:      hostEndpoint(srcHost, srcLan, srcSite, srcPort, opts.Protocol),
			Dst:      Endpoint{Name: target, FQDN: dnsAns.FQDN},
			TTLStart: opts.TTL, TTLEnd: opts.TTL, Payload: opts.Payload,
			DNS: dnsAns, Seq: uint32(flowNum), SrcPort: srcPort,
			Path: fmt.Sprintf("%s (DNS)", srcLan.ID),
		}
		tr.Steps = append(tr.Steps, dnsStep(*dnsAns))
		tr.Summary = fmt.Sprintf("%s → %s blocked: %s (%s)", srcHost.ID, target, tr.Code, dnsAns.Detail)
		e.appendEvent(Event{Kind: "flow", Verdict: "blocked", Code: tr.Code, Summary: tr.Summary,
			FlowID: flowID, AgentID: srcHost.ID, Target: target})
		return &Authorization{FlowID: tr.FlowID, Allowed: false, Trace: tr}, nil
	}

	var dstHost *model.Host
	if dnsAns.Literal {
		dstHost, err = hostByIPForSite(topo, dnsAns.IP, srcSite.ID)
		if err != nil {
			return nil, err
		}
		if dstHost == nil {
			return nil, fmt.Errorf("no agent or tool owns literal address %s (use a hostname or a host IP from `rodent map`)", dnsAns.IP)
		}
	} else {
		dstHost = hostByFQDN(topo, dnsAns.Canonical)
		if dstHost == nil {
			return nil, fmt.Errorf("DNS answer %s does not map to a host in this topology", dnsAns.Canonical)
		}
	}
	dstLan := topo.Lan(dstHost.LanID)
	dstSite := topo.Site(dstLan.SiteID)
	dstIP := dstHost.Addr()

	protocol := opts.Protocol
	if protocol == "" {
		protocol = dstHost.Protocol
	}
	if protocol == "" {
		protocol = "tcp"
	}
	dstPort := dstHost.Port
	if opts.Port != 0 {
		dstPort = opts.Port
	}
	if dstPort < 1 || dstPort > 65535 {
		return nil, fmt.Errorf("destination port must be between 1 and 65535")
	}

	flowNum := e.State.Runtime.NextFlowID
	e.State.Runtime.NextFlowID++
	flowID := fmt.Sprintf("fl-%06d", flowNum)
	srcPort := 49152 + int((flowNum-1)%16384)
	seq := uint32(flowNum)
	tr := &Trace{
		FlowID: flowID, At: now, Src: hostEndpoint(srcHost, srcLan, srcSite, srcPort, protocol),
		Dst:      hostEndpoint(dstHost, dstLan, dstSite, dstPort, protocol),
		Protocol: protocol, SrcPort: srcPort, DstPort: dstPort,
		TTLStart: opts.TTL, TTLEnd: opts.TTL, Payload: opts.Payload,
		DNS: dnsAns, Seq: seq, Verdict: "blocked",
		Steps: []Step{dnsStep(*dnsAns)},
	}
	ttlCur := opts.TTL
	synWireLen := 0
	linkID := ""
	crossedWAN := false
	linkCharged := false
	routedPath := ""

	finishBlocked := func(code, summary, ruleID string) *Trace {
		tr.Verdict, tr.Code, tr.Summary, tr.TTLEnd = "blocked", code, summary, ttlCur
		tr.LinkID = linkID
		e.appendEvent(Event{Kind: "flow", Verdict: "blocked", Code: code, Summary: summary,
			FlowID: flowID, AgentID: srcHost.ID, Target: dstHost.FQDN, RuleID: ruleID, LinkID: linkID})
		return tr
	}
	blocked := func(t *Trace) (*Authorization, error) {
		return &Authorization{FlowID: t.FlowID, Allowed: false, Trace: t}, nil
	}
	// A SYN that reached the far router but never got delivered still consumed
	// one packet on the WAN circuit.
	chargeBlockedWAN := func() {
		if crossedWAN && !linkCharged {
			e.recordLinkTransit(linkID, 0, 1, synWireLen)
			linkCharged = true
		}
	}

	// ---- 2. Source egress firewall ---------------------------------------
	pk := PacketKey{Protocol: protocol, DstPort: dstPort}
	egress := EvaluateChain(srcLan, "egress", pk, srcHost, dstHost, true)
	tr.Steps = append(tr.Steps, firewallStep(egress))
	if !egress.Allowed {
		code := "EGRESS_DENY"
		var summary, ruleID string
		if egress.Matched != nil {
			ruleID = egress.Matched.ID
			tr.EgressRuleID = ruleID
			summary = fmt.Sprintf("%s → %s blocked: %s by %s", srcHost.ID, dstHost.FQDN, code, ruleID)
		} else {
			summary = fmt.Sprintf("%s → %s blocked: %s at egress@%s (default deny)", srcHost.ID, dstHost.FQDN, code, srcLan.ID)
		}
		tr.Path = fmt.Sprintf("%s (egress)", srcLan.ID)
		return blocked(finishBlocked(code, summary, ruleID))
	}
	if egress.Matched != nil {
		tr.EgressRuleID = egress.Matched.ID
	}

	// ---- 3. Source NIC: ARP, frame construction, L2 switch ----------------
	local := dstLan.ID == srcLan.ID
	firstHopIP := srcLan.Gateway
	if local {
		firstHopIP = dstHost.IP
	}
	hopMACStr, arpLearned := e.arpLearn(srcHost.ID, srcLan, firstHopIP)
	if arpLearned {
		tr.Steps = append(tr.Steps, Step{Layer: "arp", Status: "info",
			Title:  fmt.Sprintf("%s: %s is-at %s", srcHost.ID, firstHopIP, hopMACStr),
			Detail: "ARP miss, resolved and cached"})
	}
	srcMAC, err := netstack.ParseMAC(srcHost.MAC)
	if err != nil {
		return nil, err
	}
	hopMAC, err := netstack.ParseMAC(hopMACStr)
	if err != nil {
		return nil, err
	}
	var frame []byte
	if protocol == "tcp" {
		frame, err = netstack.BuildTCPSYNFrame(srcMAC, hopMAC, uint16(srcLan.VLAN), srcIP, dstIP,
			uint16(srcPort), uint16(dstPort), seq, uint8(opts.TTL), uint16(flowNum))
	} else {
		frame, err = netstack.BuildUDPFrame(srcMAC, hopMAC, uint16(srcLan.VLAN), srcIP, dstIP,
			uint16(srcPort), uint16(dstPort), uint8(opts.TTL), uint16(flowNum), []byte(opts.Payload))
	}
	if err != nil {
		return nil, err
	}
	initialInfo, err := netstack.InspectFrame(frame)
	if err != nil {
		return nil, fmt.Errorf("source frame failed validation: %w", err)
	}
	synWireLen = initialInfo.WireLen

	intended := dstHost.ID
	if !local {
		intended = "trunk"
	}
	sw1, err := e.switchForward(srcSite.ID, srcLan.VLAN, srcHost.ID, frame, intended)
	if err != nil {
		return nil, err
	}
	tr.Steps = append(tr.Steps, l2Step(srcSite.ID, sw1, dstHost.ID))

	// ---- 4. Local (intra-VLAN) delivery -----------------------------------
	if local {
		if !listenerAccepts(dstHost, protocol, dstPort) {
			tr.Steps = append(tr.Steps, Step{Layer: "l4", Status: "deny",
				Title:  fmt.Sprintf("RST from %s (%s:%d)", dstHost.ID, dstHost.IP, dstPort),
				Detail: fmt.Sprintf("no %s listener on %s:%d", protocol, dstHost.IP, dstPort)})
			tr.Path = fmt.Sprintf("%s vlan %d (L2)", srcLan.ID, srcLan.VLAN)
			return blocked(finishBlocked("PORT_UNREACHABLE",
				fmt.Sprintf("%s → %s blocked: PORT_UNREACHABLE at %s:%d/%s", srcHost.ID, dstHost.FQDN, dstHost.IP, dstPort, protocol),
				tr.EgressRuleID))
		}
		path := fmt.Sprintf("%s vlan %d (L2)", srcLan.ID, srcLan.VLAN)
		return e.authorizeAllowed(tr, srcHost, srcLan, srcSite, dstHost, dstLan, dstSite,
			protocol, dstPort, seq, synWireLen, ttlCur, false, path, ""), nil
	}

	// ---- 5. Routing at the source edge router -----------------------------
	rib := BuildRIB(topo, srcSite.ID)
	route := LookupRoute(rib, dstIP)
	if route == nil {
		link := topo.LinkBetween(srcSite.ID, dstSite.ID)
		var code, summary, detail, ruleID string
		if link != nil && link.Status == "down" {
			code = "LINK_DOWN"
			linkID = link.ID
			linkLabel := link.Name
			if linkLabel == "" {
				linkLabel = link.ID
			}
			summary = fmt.Sprintf("%s → %s blocked: LINK_DOWN (%s is down)", srcHost.ID, dstHost.FQDN, linkLabel)
			detail = fmt.Sprintf("peering %s (%s) is DOWN; peer routes withdrawn from RIB", linkLabel, link.ID)
			tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "deny",
				Title:  fmt.Sprintf("edge-%s: no route to %s", srcSite.ID, dstHost.IP),
				Detail: detail})
		} else {
			code = "NO_ROUTE"
			summary = fmt.Sprintf("%s → %s blocked: NO_ROUTE (no peering %s ↔ %s)", srcHost.ID, dstHost.FQDN, srcSite.ID, dstSite.ID)
			tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "deny",
				Title:  fmt.Sprintf("edge-%s: no route to %s", srcSite.ID, dstHost.IP),
				Detail: fmt.Sprintf("no active WAN peering between %s and %s", srcSite.ID, dstSite.ID)})
		}
		tr.Path = fmt.Sprintf("%s → edge-%s (no route)", srcLan.ID, srcSite.ID)
		return blocked(finishBlocked(code, summary, ruleID))
	}

	// ---- 6a. Same-site inter-VLAN (connected route) -----------------------
	if route.Kind == "connected" {
		ingress := EvaluateChain(dstLan, "ingress", pk, srcHost, dstHost, true)
		tr.Steps = append(tr.Steps, firewallStep(ingress))
		if !ingress.Allowed {
			code := "INGRESS_DENY"
			var summary, ruleID string
			if ingress.Matched != nil {
				ruleID = ingress.Matched.ID
				tr.IngressRuleID = ruleID
				summary = fmt.Sprintf("%s → %s blocked: %s by %s", srcHost.ID, dstHost.FQDN, code, ruleID)
			} else {
				summary = fmt.Sprintf("%s → %s blocked: %s at ingress@%s (default deny)", srcHost.ID, dstHost.FQDN, code, dstLan.ID)
			}
			tr.Path = fmt.Sprintf("%s → edge-%s (ingress drop) → %s", srcLan.ID, srcSite.ID, dstLan.ID)
			return blocked(finishBlocked(code, summary, ruleID))
		}
		if ingress.Matched != nil {
			tr.IngressRuleID = ingress.Matched.ID
		}

		gwMAC, _ := netstack.ParseMAC(model.MACForIP(dstLan.Gateway))
		dstMAC, _ := netstack.ParseMAC(dstHost.MAC)
		fwd, info, ferr := netstack.NextHopFrame(frame, gwMAC, dstMAC, uint16(dstLan.VLAN), true)
		if ferr != nil {
			if errors.Is(ferr, netstack.ErrTTLExpired) {
				tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "deny",
					Title:  fmt.Sprintf("edge-%s: forwarding %s to vlan%d", srcSite.ID, dstHost.IP, dstLan.VLAN),
					Detail: fmt.Sprintf("TTL expired in transit at ttl=%d", ttlCur)})
				ttlCur = 0
				return blocked(finishBlocked("TTL_EXCEEDED",
					fmt.Sprintf("%s → %s blocked: TTL_EXCEEDED at edge-%s", srcHost.ID, dstHost.FQDN, srcSite.ID), tr.IngressRuleID))
			}
			return nil, ferr
		}
		oldTTL := ttlCur
		ttlCur = int(info.TTL)
		tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "ok",
			Title:  fmt.Sprintf("edge-%s: %s via vlan%d", srcSite.ID, dstHost.IP, dstLan.VLAN),
			Detail: fmt.Sprintf("connected %s · ttl %d→%d", dstLan.CIDR, oldTTL, ttlCur)})

		sw2, err := e.switchForward(dstSite.ID, dstLan.VLAN, "trunk", fwd, dstHost.ID)
		if err != nil {
			return nil, err
		}
		tr.Steps = append(tr.Steps, l2Step(dstSite.ID, sw2, dstHost.ID))
		routedPath = fmt.Sprintf("%s → edge-%s → %s", srcLan.ID, srcSite.ID, dstLan.ID)

		if !listenerAccepts(dstHost, protocol, dstPort) {
			tr.Steps = append(tr.Steps, Step{Layer: "l4", Status: "deny",
				Title:  fmt.Sprintf("RST from %s (%s:%d)", dstHost.ID, dstHost.IP, dstPort),
				Detail: fmt.Sprintf("no %s listener on %s:%d", protocol, dstHost.IP, dstPort)})
			tr.Path = routedPath
			return blocked(finishBlocked("PORT_UNREACHABLE",
				fmt.Sprintf("%s → %s blocked: PORT_UNREACHABLE at %s:%d/%s", srcHost.ID, dstHost.FQDN, dstHost.IP, dstPort, protocol),
				tr.IngressRuleID))
		}
		return e.authorizeAllowed(tr, srcHost, srcLan, srcSite, dstHost, dstLan, dstSite,
			protocol, dstPort, seq, synWireLen, ttlCur, false, routedPath, ""), nil
	}

	// ---- 6b. Cross-site over a WAN peering --------------------------------
	link := topo.WanLink(route.LinkID)
	if link == nil || link.Status != "up" {
		// Should be impossible because the RIB is derived from active links.
		tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "deny",
			Title:  fmt.Sprintf("edge-%s: no route to %s", srcSite.ID, dstHost.IP),
			Detail: "rib entry vanished while forwarding"})
		tr.Path = fmt.Sprintf("%s → edge-%s (no route)", srcLan.ID, srcSite.ID)
		return blocked(finishBlocked("NO_ROUTE",
			fmt.Sprintf("%s → %s blocked: NO_ROUTE at edge-%s", srcHost.ID, dstHost.FQDN, srcSite.ID), tr.EgressRuleID))
	}
	srcEdgeOverlay, peerOverlay := link.PeerIP(srcSite.ID)
	srcOverlayMAC, _ := netstack.ParseMAC(model.MACForIP(srcEdgeOverlay))
	peerOverlayMAC, _ := netstack.ParseMAC(model.MACForIP(peerOverlay))

	wanFrame, info, ferr := netstack.NextHopFrame(frame, srcOverlayMAC, peerOverlayMAC, 0, true)
	if ferr != nil {
		if errors.Is(ferr, netstack.ErrTTLExpired) {
			tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "deny",
				Title:  fmt.Sprintf("edge-%s: %s via wan:%s", srcSite.ID, dstHost.IP, link.ID),
				Detail: fmt.Sprintf("TTL expired before the WAN circuit at ttl=%d", ttlCur)})
			ttlCur = 0
			tr.Path = fmt.Sprintf("%s → edge-%s (ttl expired)", srcLan.ID, srcSite.ID)
			return blocked(finishBlocked("TTL_EXCEEDED",
				fmt.Sprintf("%s → %s blocked: TTL_EXCEEDED at edge-%s", srcHost.ID, dstHost.FQDN, srcSite.ID), tr.EgressRuleID))
		}
		return nil, ferr
	}
	oldTTL := ttlCur
	ttlCur = int(info.TTL)
	tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "ok",
		Title:  fmt.Sprintf("edge-%s: %s via wan:%s", srcSite.ID, dstHost.IP, link.ID),
		Detail: fmt.Sprintf("peer %s AS%d · next hop %s · ttl %d→%d", dstSite.ID, dstSite.ASN, peerOverlay, oldTTL, ttlCur)})
	tr.Steps = append(tr.Steps, Step{Layer: "wan", Status: "ok",
		Title:  fmt.Sprintf("%s · UP", link.ID),
		Detail: fmt.Sprintf("edge-%s %s → edge-%s %s · overlay %s · ttl %d", srcSite.ID, srcEdgeOverlay, dstSite.ID, peerOverlay, link.OverlayCIDR, ttlCur)})
	linkID = link.ID
	crossedWAN = true
	tr.LinkID = link.ID

	// Destination edge router: ingress firewall, then connected forwarding.
	ingress := EvaluateChain(dstLan, "ingress", pk, srcHost, dstHost, true)
	tr.Steps = append(tr.Steps, firewallStep(ingress))
	if !ingress.Allowed {
		code := "INGRESS_DENY"
		var summary, ruleID string
		if ingress.Matched != nil {
			ruleID = ingress.Matched.ID
			tr.IngressRuleID = ruleID
			summary = fmt.Sprintf("%s → %s blocked: %s by %s", srcHost.ID, dstHost.FQDN, code, ruleID)
		} else {
			summary = fmt.Sprintf("%s → %s blocked: %s at ingress@%s (default deny)", srcHost.ID, dstHost.FQDN, code, dstLan.ID)
		}
		chargeBlockedWAN()
		tr.Path = fmt.Sprintf("%s → edge-%s → %s → edge-%s (ingress drop) → %s", srcLan.ID, srcSite.ID, link.ID, dstSite.ID, dstLan.ID)
		return blocked(finishBlocked(code, summary, ruleID))
	}
	if ingress.Matched != nil {
		tr.IngressRuleID = ingress.Matched.ID
	}

	destGwMAC, _ := netstack.ParseMAC(model.MACForIP(dstLan.Gateway))
	destHostMAC, _ := netstack.ParseMAC(dstHost.MAC)
	lanFrame, info, ferr := netstack.NextHopFrame(wanFrame, destGwMAC, destHostMAC, uint16(dstLan.VLAN), true)
	if ferr != nil {
		if errors.Is(ferr, netstack.ErrTTLExpired) {
			tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "deny",
				Title:  fmt.Sprintf("edge-%s: forwarding %s to vlan%d", dstSite.ID, dstHost.IP, dstLan.VLAN),
				Detail: fmt.Sprintf("TTL expired in transit at ttl=%d", ttlCur)})
			ttlCur = 0
			chargeBlockedWAN()
			tr.Path = fmt.Sprintf("%s → edge-%s → %s → edge-%s (ttl expired)", srcLan.ID, srcSite.ID, link.ID, dstSite.ID)
			return blocked(finishBlocked("TTL_EXCEEDED",
				fmt.Sprintf("%s → %s blocked: TTL_EXCEEDED at edge-%s", srcHost.ID, dstHost.FQDN, dstSite.ID), tr.IngressRuleID))
		}
		return nil, ferr
	}
	oldTTL = ttlCur
	ttlCur = int(info.TTL)
	tr.Steps = append(tr.Steps, Step{Layer: "l3", Status: "ok",
		Title:  fmt.Sprintf("edge-%s: %s via vlan%d", dstSite.ID, dstHost.IP, dstLan.VLAN),
		Detail: fmt.Sprintf("connected %s · ttl %d→%d", dstLan.CIDR, oldTTL, ttlCur)})

	sw2, err := e.switchForward(dstSite.ID, dstLan.VLAN, "trunk", lanFrame, dstHost.ID)
	if err != nil {
		return nil, err
	}
	tr.Steps = append(tr.Steps, l2Step(dstSite.ID, sw2, dstHost.ID))
	routedPath = fmt.Sprintf("%s → edge-%s → %s → edge-%s → %s", srcLan.ID, srcSite.ID, link.ID, dstSite.ID, dstLan.ID)

	if !listenerAccepts(dstHost, protocol, dstPort) {
		tr.Steps = append(tr.Steps, Step{Layer: "l4", Status: "deny",
			Title:  fmt.Sprintf("RST from %s (%s:%d)", dstHost.ID, dstHost.IP, dstPort),
			Detail: fmt.Sprintf("no %s listener on %s:%d", protocol, dstHost.IP, dstPort)})
		chargeBlockedWAN()
		tr.Path = routedPath
		return blocked(finishBlocked("PORT_UNREACHABLE",
			fmt.Sprintf("%s → %s blocked: PORT_UNREACHABLE at %s:%d/%s", srcHost.ID, dstHost.FQDN, dstHost.IP, dstPort, protocol),
			tr.IngressRuleID))
	}
	return e.authorizeAllowed(tr, srcHost, srcLan, srcSite, dstHost, dstLan, dstSite,
		protocol, dstPort, seq, synWireLen, ttlCur, true, routedPath, link.ID), nil
}

// authorizeAllowed records a pending authorization for an allowed flow and
// returns its initial authorized trace. Delivery effects are deferred until
// Complete.
func (e *Engine) authorizeAllowed(tr *Trace, srcHost *model.Host, srcLan *model.Lan, srcSite *model.Site,
	dstHost *model.Host, dstLan *model.Lan, dstSite *model.Site, protocol string, dstPort int,
	seq uint32, synWireLen, ttlCur int, crossedWAN bool, path, linkID string) *Authorization {
	tr.Verdict, tr.Code, tr.TTLEnd = "authorized", "AUTHORIZED", ttlCur
	tr.Path, tr.LinkID = path, linkID
	tr.Summary = fmt.Sprintf("%s → %s authorized via %s", srcHost.ID, dstHost.FQDN, tr.EgressRuleID)
	pending := PendingFlow{
		FlowID:     tr.FlowID,
		ExpiresAt:  e.now().Add(PendingTimeout),
		Trace:      cloneTrace(tr),
		SrcHost:    *srcHost,
		SrcLan:     *srcLan,
		SrcSite:    *srcSite,
		DstHost:    *dstHost,
		DstLan:     *dstLan,
		DstSite:    *dstSite,
		Protocol:   protocol,
		DstPort:    dstPort,
		Seq:        seq,
		SynWireLen: synWireLen,
		TTLCur:     ttlCur,
		CrossedWAN: crossedWAN,
		Path:       path,
		LinkID:     linkID,
	}
	e.State.Runtime.Pending = append(e.State.Runtime.Pending, pending)
	if len(e.State.Runtime.Pending) > MaxPending {
		// Evict the oldest pending authorizations; callers must complete flows
		// promptly and expired entries are already pruned at Authorize start.
		e.State.Runtime.Pending = append([]PendingFlow(nil), e.State.Runtime.Pending[len(e.State.Runtime.Pending)-MaxPending:]...)
	}
	return &Authorization{FlowID: tr.FlowID, Allowed: true, Trace: tr}
}

// cloneTrace deep-copies the mutable slices and pointers in a trace so the
// pending record does not alias the trace returned to the caller.
func cloneTrace(tr *Trace) *Trace {
	if tr == nil {
		return nil
	}
	cp := *tr
	if tr.Steps != nil {
		cp.Steps = make([]Step, len(tr.Steps))
		copy(cp.Steps, tr.Steps)
		for i := range cp.Steps {
			if tr.Steps[i].Eval != nil {
				cp.Steps[i].Eval = append([]RuleEval(nil), tr.Steps[i].Eval...)
			}
		}
	}
	if tr.DNS != nil {
		dns := *tr.DNS
		if tr.DNS.CNAMEs != nil {
			dns.CNAMEs = append([]string(nil), tr.DNS.CNAMEs...)
		}
		if tr.DNS.Attempts != nil {
			dns.Attempts = append([]string(nil), tr.DNS.Attempts...)
		}
		cp.DNS = &dns
	}
	return &cp
}

// Complete finishes an allowed flow recorded by Authorize, charging WAN stats,
// creating the conntrack entry, and logging the delivered event.
func (e *Engine) Complete(auth *Authorization, comp Completion) (*Trace, error) {
	if auth == nil {
		return nil, fmt.Errorf("authorization is nil")
	}
	if !auth.Allowed {
		return nil, fmt.Errorf("authorization %s is not allowed", auth.FlowID)
	}
	e.Prune()
	idx := -1
	for i := range e.State.Runtime.Pending {
		if e.State.Runtime.Pending[i].FlowID == auth.FlowID {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, fmt.Errorf("%w: %s", ErrPendingNotFound, auth.FlowID)
	}
	p := e.State.Runtime.Pending[idx]
	e.State.Runtime.Pending = append(e.State.Runtime.Pending[:idx], e.State.Runtime.Pending[idx+1:]...)
	if !p.ExpiresAt.After(e.now()) {
		return nil, fmt.Errorf("%w: %s", ErrPendingNotFound, auth.FlowID)
	}
	e.learnReturn(p.SrcSite.ID, &p.SrcLan, &p.DstLan, &p.SrcHost, &p.DstHost)
	return e.finishDelivered(&p, comp), nil
}

// learnReturn updates FDB and ARP tables for the reply direction. It mirrors
// what a real switch/router would learn from the SYN-ACK and response.
func (e *Engine) learnReturn(srcSiteID string, srcLan, dstLan *model.Lan, srcHost *model.Host, dst *model.Host) {
	if dstLan == nil {
		return
	}
	// The destination host transmits replies, so the switch learns its MAC.
	e.learnFDB(dstLan.SiteID, dstLan.VLAN, dst.MAC, dst.ID, dst.ID)
	if dstLan.ID == srcLan.ID {
		e.arpLearn(dst.ID, dstLan, srcHost.IP)
		return
	}
	// Routed reply: the source site's gateway MAC is seen from the trunk.
	gwMAC := model.MACForIP(srcLan.Gateway)
	e.learnFDB(srcSiteID, srcLan.VLAN, gwMAC, "trunk", "edge-"+srcSiteID)
	e.arpLearn(dst.ID, dstLan, dstLan.Gateway)
}

// finishDelivered appends transport/service/conntrack steps, records the flow,
// and writes the flow event using the host-supplied completion.
func (e *Engine) finishDelivered(p *PendingFlow, comp Completion) *Trace {
	tr := p.Trace
	if tr == nil {
		tr = &Trace{FlowID: p.FlowID}
	}
	now := e.now()
	srcHost, srcLan, srcSite := &p.SrcHost, &p.SrcLan, &p.SrcSite
	dstHost, dstLan, dstSite := &p.DstHost, &p.DstLan, &p.DstSite
	protocol, dstPort, seq := p.Protocol, p.DstPort, p.Seq
	synWireLen, ttlCur := p.SynWireLen, p.TTLCur
	crossedWAN, path, linkID := p.CrossedWAN, p.Path, p.LinkID

	response := comp.Response
	respBytes := comp.BytesResp
	if respBytes < 0 {
		respBytes = len(response)
	}
	packets := tcpFlowPackets
	if protocol == "udp" {
		packets = udpFlowPackets
	}
	reqBytes := len(tr.Payload)
	wireBytes := synWireLen*packets + reqBytes + respBytes

	if protocol == "tcp" {
		tr.Steps = append(tr.Steps, Step{Layer: "tcp", Status: "ok",
			Title:  "3-way handshake · request · reply · 4-way close",
			Detail: fmt.Sprintf("8 packets · SYN, SYN-ACK, ACK, PSH, PSH, FIN-ACK, FIN-ACK, ACK · seq %d", seq)})
	} else {
		tr.Steps = append(tr.Steps, Step{Layer: "udp", Status: "ok",
			Title:  "request → reply",
			Detail: fmt.Sprintf("2 datagrams · seq %d", seq)})
	}
	svcTitle := fmt.Sprintf("%s executed", dstHost.ID)
	if dstHost.Kind == "agent" {
		svcTitle = fmt.Sprintf("%s inbox accepted the message", dstHost.ID)
	}
	if comp.Synthetic {
		svcTitle += " (synthetic)"
	}
	svcDetail := "reply: " + oneLine(response)
	if comp.Summary != "" {
		svcDetail = comp.Summary
	}
	tr.Steps = append(tr.Steps, Step{Layer: "svc", Status: "ok",
		Title:  svcTitle,
		Detail: svcDetail})
	ctDetail := "return traffic matched as ESTABLISHED for 5m"
	if linkID != "" {
		ctDetail += " · path uses wan:" + linkID
	}
	tr.Steps = append(tr.Steps, Step{Layer: "ct", Status: "ok",
		Title: fmt.Sprintf("flow %s ESTABLISHED", tr.FlowID), Detail: ctDetail})

	tr.Verdict, tr.Code, tr.TTLEnd = "delivered", "DELIVERED", ttlCur
	tr.Response, tr.Packets, tr.BytesReq, tr.BytesResp = response, packets, reqBytes, respBytes
	tr.Path, tr.LinkID = path, linkID
	tr.Summary = fmt.Sprintf("%s → %s delivered via %s (%d pkt)", srcHost.ID, dstHost.FQDN, tr.EgressRuleID, packets)

	flow := Flow{
		ID: tr.FlowID, State: "ESTABLISHED", Protocol: protocol,
		SrcAgentID: srcHost.ID, SrcName: srcHost.Name, SrcFQDN: srcHost.FQDN, SrcIP: srcHost.IP, SrcPort: tr.SrcPort,
		SrcLanID: srcLan.ID, SrcSiteID: srcSite.ID,
		DstKind: dstHost.Kind, DstID: dstHost.ID, DstName: dstHost.Name, DstFQDN: dstHost.FQDN, DstIP: dstHost.IP, DstPort: dstPort,
		DstLanID: dstLan.ID, DstSiteID: dstSite.ID,
		DNSName: dstHost.FQDN, LinkID: linkID, Path: path,
		EgressRule: tr.EgressRuleID, IngressRule: tr.IngressRuleID,
		Packets: packets, BytesReq: reqBytes, BytesResp: respBytes, Seq: seq,
		CreatedAt: now, LastSeenAt: now, ExpiresAt: now.Add(FlowTimeout),
	}
	e.State.Runtime.Flows = append([]Flow{flow}, e.State.Runtime.Flows...)
	if len(e.State.Runtime.Flows) > MaxFlows {
		e.State.Runtime.Flows = e.State.Runtime.Flows[:MaxFlows]
	}
	if crossedWAN && linkID != "" {
		e.recordLinkTransit(linkID, 1, packets, wireBytes)
	}
	e.appendEvent(Event{Kind: "flow", Verdict: "delivered", Code: "DELIVERED", Summary: tr.Summary,
		FlowID: tr.FlowID, AgentID: srcHost.ID, Target: dstHost.FQDN, RuleID: tr.EgressRuleID, LinkID: linkID})
	return tr
}
