// Package manifest compiles the line-oriented .net topology language into a
// validated model.Topology.
package manifest

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/crqch/rodent/internal/model"
)

// Parse reads a manifest, assigns deterministic rule IDs, and validates the
// resulting topology. Errors carry source line numbers wherever possible.
func Parse(src string) (*model.Topology, error) {
	p := &parser{
		src:     src,
		topo:    &model.Topology{},
		fwRules: map[string]map[string][]model.Rule{},
		fwSeen:  map[string]int{},
		ruleSeq: map[string]int{},
	}
	if err := p.run(); err != nil {
		return nil, err
	}
	// Apply firewall blocks. An unknown LAN is a hard error instead of being
	// silently dropped.
	for lanID, line := range p.fwSeen {
		lan := p.topo.Lan(lanID)
		if lan == nil {
			return nil, fmt.Errorf("line %d: firewall refers to unknown lan %q", line, lanID)
		}
		if r := p.fwRules[lanID]["egress"]; r != nil {
			lan.Egress = r
		}
		if r := p.fwRules[lanID]["ingress"]; r != nil {
			lan.Ingress = r
		}
	}
	if err := model.NormalizeAndValidate(p.topo); err != nil {
		return nil, fmt.Errorf("invalid topology:\n%w", err)
	}
	return p.topo, nil
}

type pendingSite struct {
	m model.Site
}
type pendingLan struct {
	m model.Lan
}
type pendingWan struct {
	m       model.WanLink
	costSet bool
}
type frame struct {
	kind  string // site | lan | agent | tool | wan | firewall | chain
	id    string
	chain string
	line  int
	site  *pendingSite
	lan   *pendingLan
	agent *model.Agent
	tool  *model.Tool
	wan   *pendingWan
}

type parser struct {
	src     string
	topo    *model.Topology
	stack   []*frame
	fwRules map[string]map[string][]model.Rule
	fwSeen  map[string]int
	ruleSeq map[string]int
}

type token struct {
	val    string
	quoted bool
}

func tokenize(line string) ([]token, error) {
	var out []token
	runes := []rune(line)
	for i := 0; i < len(runes); {
		r := runes[i]
		if unicode.IsSpace(r) {
			i++
			continue
		}
		if r == '#' {
			break
		}
		if r == '{' || r == '}' {
			out = append(out, token{val: string(r)})
			i++
			continue
		}
		if r == '"' {
			i++
			var sb strings.Builder
			closed := false
			for i < len(runes) {
				c := runes[i]
				if c == '\\' && i+1 < len(runes) {
					next := runes[i+1]
					switch next {
					case 'n':
						sb.WriteRune('\n')
					case 't':
						sb.WriteRune('\t')
					case '"', '\\':
						sb.WriteRune(next)
					default:
						sb.WriteRune(next)
					}
					i += 2
					continue
				}
				if c == '"' {
					i++
					closed = true
					break
				}
				sb.WriteRune(c)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("unterminated quoted string")
			}
			if i < len(runes) && !unicode.IsSpace(runes[i]) && runes[i] != '#' && runes[i] != '{' && runes[i] != '}' {
				return nil, fmt.Errorf("unexpected character after closing quote")
			}
			out = append(out, token{val: sb.String(), quoted: true})
			continue
		}
		start := i
		for i < len(runes) {
			c := runes[i]
			if unicode.IsSpace(c) || c == '{' || c == '}' || c == '#' {
				break
			}
			if c == '"' {
				return nil, fmt.Errorf("unexpected quote inside token")
			}
			i++
		}
		out = append(out, token{val: string(runes[start:i])})
	}
	return out, nil
}

func (p *parser) errf(line int, format string, args ...any) error {
	return fmt.Errorf("line %d: %s", line, fmt.Sprintf(format, args...))
}

func (p *parser) top() *frame {
	if len(p.stack) == 0 {
		return nil
	}
	return p.stack[len(p.stack)-1]
}

func (p *parser) run() error {
	lines := strings.Split(p.src, "\n")
	for idx, raw := range lines {
		lineNo := idx + 1
		raw = strings.TrimSuffix(raw, "\r")
		toks, err := tokenize(raw)
		if err != nil {
			return p.errf(lineNo, "%v", err)
		}
		if len(toks) == 0 {
			continue
		}
		if len(toks) == 1 && toks[0].val == "}" {
			if err := p.closeBlock(lineNo); err != nil {
				return err
			}
			continue
		}
		cur := p.top()
		if cur == nil {
			if err := p.openTop(lineNo, toks); err != nil {
				return err
			}
			continue
		}
		// Inside a block: braces only appear as block openers or closers.
		if toks[len(toks)-1].val == "{" {
			if err := p.openNested(lineNo, cur, toks); err != nil {
				return err
			}
			continue
		}
		for _, t := range toks {
			if !t.quoted && (t.val == "{" || t.val == "}") {
				return p.errf(lineNo, "unexpected %q (braces must delimit blocks on their own lines)", t.val)
			}
		}
		if err := p.property(lineNo, cur, toks); err != nil {
			return err
		}
	}
	if len(p.stack) > 0 {
		f := p.stack[len(p.stack)-1]
		return p.errf(f.line, "block %q is not closed (missing '}')", f.kind+" "+f.id)
	}
	return nil
}

func expectHeader(toks []token) (keyword, id, name string, err error) {
	if len(toks) < 3 || toks[len(toks)-1].val != "{" {
		return "", "", "", fmt.Errorf("expected a block header like: keyword id [\"name\"] {")
	}
	keyword = toks[0].val
	id = toks[1].val
	if keyword == "firewall" {
		if len(toks) != 3 {
			return "", "", "", fmt.Errorf("firewall header must be: firewall <lan> {")
		}
		return keyword, id, "", nil
	}
	switch len(toks) {
	case 3:
		return keyword, id, "", nil
	case 4:
		return keyword, id, toks[2].val, nil
	default:
		return "", "", "", fmt.Errorf("unexpected tokens in block header")
	}
}

func (p *parser) openTop(line int, toks []token) error {
	kw, id, name, err := expectHeader(toks)
	if err != nil {
		return p.errf(line, "%v", err)
	}
	if tokensContainBrace(toks[:len(toks)-1]) {
		return p.errf(line, "unexpected '{' in header")
	}
	f := &frame{kind: kw, id: id, line: line}
	switch kw {
	case "site":
		s := &pendingSite{m: model.Site{ID: id, Name: name}}
		f.site = s
	case "lan":
		l := &pendingLan{m: model.Lan{ID: id, Name: name}}
		f.lan = l
	case "agent":
		f.agent = &model.Agent{ID: id, Name: name, Port: 0}
	case "tool":
		f.tool = &model.Tool{ID: id, Name: name}
	case "wan":
		f.wan = &pendingWan{m: model.WanLink{ID: id, Name: name, Status: "up", Cost: 10}}
	case "firewall":
		if prev, dup := p.fwSeen[id]; dup {
			return p.errf(line, "duplicate firewall block for lan %q (first at line %d)", id, prev)
		}
		p.fwSeen[id] = line
	default:
		return p.errf(line, "unknown block %q (expected site, lan, agent, tool, firewall, or wan)", kw)
	}
	p.stack = append(p.stack, f)
	return nil
}

func tokensContainBrace(toks []token) bool {
	for _, t := range toks {
		if !t.quoted && (t.val == "{" || t.val == "}") {
			return true
		}
	}
	return false
}

func (p *parser) openNested(line int, cur *frame, toks []token) error {
	if len(toks) != 2 || toks[1].val != "{" {
		return p.errf(line, "unexpected block opener %q", toks[0].val)
	}
	kind := toks[0].val
	switch cur.kind {
	case "firewall":
		if kind != "egress" && kind != "ingress" {
			return p.errf(line, "firewall blocks contain only 'egress {' and 'ingress {'")
		}
		p.stack = append(p.stack, &frame{kind: "chain", id: cur.id, chain: kind, line: line})
		return nil
	case "site", "lan", "agent", "tool", "wan", "chain":
		return p.errf(line, "unexpected nested block %q inside %s %q", kind, cur.kind, cur.id)
	default:
		return p.errf(line, "unexpected block opener")
	}
}

func (p *parser) closeBlock(line int) error {
	if len(p.stack) == 0 {
		return p.errf(line, "unexpected '}' with no open block")
	}
	f := p.stack[len(p.stack)-1]
	p.stack = p.stack[:len(p.stack)-1]
	switch f.kind {
	case "chain", "firewall":
		return nil
	case "site":
		p.topo.Sites = append(p.topo.Sites, f.site.m)
	case "lan":
		p.topo.Lans = append(p.topo.Lans, f.lan.m)
	case "agent":
		p.topo.Agents = append(p.topo.Agents, *f.agent)
	case "tool":
		p.topo.Tools = append(p.topo.Tools, *f.tool)
	case "wan":
		w := f.wan.m
		if w.Status == "" {
			w.Status = "up"
		}
		if !f.wan.costSet && w.Cost == 0 {
			w.Cost = 10
		}
		p.topo.WanLinks = append(p.topo.WanLinks, w)
	}
	return nil
}

func (p *parser) property(line int, f *frame, toks []token) error {
	key := toks[0].val
	if toks[0].quoted {
		return p.errf(line, "unexpected string %q at start of line", key)
	}
	args := toks[1:]
	need := func(n int) error {
		if len(args) != n {
			return p.errf(line, "%s expects %d argument(s), got %d", key, n, len(args))
		}
		return nil
	}
	intArg := func(pos int) (int, error) {
		v, err := strconv.Atoi(args[pos].val)
		if err != nil {
			return 0, p.errf(line, "%s expects an integer, got %q", key, args[pos].val)
		}
		return v, nil
	}

	switch f.kind {
	case "site":
		s := &f.site.m
		switch key {
		case "asn":
			if err := need(1); err != nil {
				return err
			}
			v, err := intArg(0)
			if err != nil {
				return err
			}
			s.ASN = v
		case "domain":
			if err := need(1); err != nil {
				return err
			}
			s.Domain = args[0].val
		case "name":
			if err := need(1); err != nil {
				return err
			}
			s.Name = args[0].val
		case "alias":
			if len(args) != 3 || args[1].val != "=" || args[1].quoted {
				return p.errf(line, "alias syntax is: alias <name> = <local-agent-or-tool>")
			}
			s.Aliases = append(s.Aliases, model.Alias{Name: args[0].val, Target: args[2].val})
		default:
			return p.errf(line, "unknown site property %q", key)
		}
	case "lan":
		l := &f.lan.m
		switch key {
		case "site":
			if err := need(1); err != nil {
				return err
			}
			l.SiteID = args[0].val
		case "vlan":
			if err := need(1); err != nil {
				return err
			}
			v, err := intArg(0)
			if err != nil {
				return err
			}
			l.VLAN = v
		case "cidr":
			if err := need(1); err != nil {
				return err
			}
			l.CIDR = args[0].val
		case "gateway":
			if err := need(1); err != nil {
				return err
			}
			l.Gateway = args[0].val
		case "note", "description":
			if err := need(1); err != nil {
				return err
			}
			l.Note = args[0].val
		case "name":
			if err := need(1); err != nil {
				return err
			}
			l.Name = args[0].val
		default:
			return p.errf(line, "unknown lan property %q", key)
		}
	case "agent":
		a := f.agent
		switch key {
		case "lan":
			if err := need(1); err != nil {
				return err
			}
			a.LanID = args[0].val
		case "ip":
			if err := need(1); err != nil {
				return err
			}
			a.IP = args[0].val
		case "role":
			if err := need(1); err != nil {
				return err
			}
			a.Role = args[0].val
		case "port":
			if err := need(1); err != nil {
				return err
			}
			v, err := intArg(0)
			if err != nil {
				return err
			}
			a.Port = v
		case "name":
			if err := need(1); err != nil {
				return err
			}
			a.Name = args[0].val
		default:
			return p.errf(line, "unknown agent property %q", key)
		}
	case "tool":
		t := f.tool
		switch key {
		case "lan":
			if err := need(1); err != nil {
				return err
			}
			t.LanID = args[0].val
		case "ip":
			if err := need(1); err != nil {
				return err
			}
			t.IP = args[0].val
		case "port":
			if err := need(1); err != nil {
				return err
			}
			v, err := intArg(0)
			if err != nil {
				return err
			}
			t.Port = v
		case "proto":
			if err := need(1); err != nil {
				return err
			}
			t.Protocol = args[0].val
		case "risk":
			if err := need(1); err != nil {
				return err
			}
			t.Risk = args[0].val
		case "desc", "description":
			if err := need(1); err != nil {
				return err
			}
			t.Description = args[0].val
		case "reply":
			if err := need(1); err != nil {
				return err
			}
			t.Reply = args[0].val
		case "name":
			if err := need(1); err != nil {
				return err
			}
			t.Name = args[0].val
		default:
			return p.errf(line, "unknown tool property %q", key)
		}
	case "wan":
		w := f.wan
		switch key {
		case "a":
			if err := need(1); err != nil {
				return err
			}
			w.m.ASiteID = args[0].val
		case "b":
			if err := need(1); err != nil {
				return err
			}
			w.m.BSiteID = args[0].val
		case "overlay":
			if err := need(1); err != nil {
				return err
			}
			w.m.OverlayCIDR = args[0].val
		case "status":
			if err := need(1); err != nil {
				return err
			}
			w.m.Status = strings.ToLower(args[0].val)
		case "cost":
			if err := need(1); err != nil {
				return err
			}
			v, err := intArg(0)
			if err != nil {
				return err
			}
			w.m.Cost = v
			w.costSet = true
		case "note", "description":
			if err := need(1); err != nil {
				return err
			}
			w.m.Note = args[0].val
		case "name":
			if err := need(1); err != nil {
				return err
			}
			w.m.Name = args[0].val
		default:
			return p.errf(line, "unknown wan property %q", key)
		}
	case "firewall":
		return p.errf(line, "firewall blocks only contain 'egress {' and 'ingress {' rule blocks")
	case "chain":
		return p.addRule(line, f, toks)
	}
	return nil
}

func (p *parser) addRule(line int, f *frame, toks []token) error {
	if len(toks) < 4 {
		return p.errf(line, "rule syntax is: <allow|deny> <from> -> <to> [proto[/port]] [\"note\"]")
	}
	action := strings.ToLower(toks[0].val)
	if action != "allow" && action != "deny" {
		return p.errf(line, "rule must start with allow or deny, got %q", toks[0].val)
	}
	if toks[2].val != "->" || toks[2].quoted {
		return p.errf(line, "rule is missing '->' between source and destination selectors")
	}
	from := toks[1].val
	to := toks[3].val
	if toks[1].quoted || toks[3].quoted {
		return p.errf(line, "selectors are not quoted strings")
	}
	proto := "any"
	port := 0
	note := ""
	idx := 4
	if idx < len(toks) {
		if toks[idx].quoted {
			note = toks[idx].val
			idx++
		} else {
			pr, po, err := ParseTerm(toks[idx].val)
			if err != nil {
				return p.errf(line, "%v", err)
			}
			proto, port = pr, po
			idx++
			if idx < len(toks) {
				if !toks[idx].quoted {
					return p.errf(line, "rule note must be a quoted string")
				}
				note = toks[idx].val
				idx++
			}
		}
	}
	if idx != len(toks) {
		return p.errf(line, "unexpected token %q after rule", toks[idx].val)
	}
	key := f.id + "|" + f.chain
	p.ruleSeq[key]++
	code := "eg"
	if f.chain == "ingress" {
		code = "in"
	}
	rule := model.Rule{
		ID:       fmt.Sprintf("%s-%s-%02d", f.id, code, p.ruleSeq[key]),
		Action:   action,
		From:     from,
		To:       to,
		Protocol: proto,
		Port:     port,
		Note:     note,
		Enabled:  true,
	}
	if p.fwRules[f.id] == nil {
		p.fwRules[f.id] = map[string][]model.Rule{}
	}
	p.fwRules[f.id][f.chain] = append(p.fwRules[f.id][f.chain], rule)
	return nil
}

// ParseTerm parses a protocol/port clause such as "tcp/443", "udp/53",
// "tcp", "any", or "icmp". Port 0 means any.
func ParseTerm(term string) (proto string, port int, err error) {
	term = strings.ToLower(strings.TrimSpace(term))
	if term == "" || term == "any" || term == "*" {
		return "any", 0, nil
	}
	protoPart, portPart, hasSlash := strings.Cut(term, "/")
	switch protoPart {
	case "any", "*":
		proto = "any"
	case "tcp", "udp", "icmp":
		proto = protoPart
	default:
		return "", 0, fmt.Errorf("invalid protocol/port %q (protocol must be any, tcp, udp, or icmp)", term)
	}
	if !hasSlash {
		return proto, 0, nil
	}
	if portPart == "any" || portPart == "*" || portPart == "" {
		return proto, 0, nil
	}
	n, convErr := strconv.Atoi(portPart)
	if convErr != nil || n < 1 || n > 65535 {
		return "", 0, fmt.Errorf("invalid protocol/port %q (port must be 1-65535 or any)", term)
	}
	return proto, n, nil
}

// FormatTerm renders a protocol/port pair in manifest syntax.
func FormatTerm(proto string, port int) string {
	proto = strings.ToLower(strings.TrimSpace(proto))
	if proto == "" {
		proto = "any"
	}
	if port == 0 {
		return proto
	}
	return fmt.Sprintf("%s/%d", proto, port)
}
