package engine

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/crqch/rodent/internal/model"
)

// PacketKey is the five-tuple (minus source address semantics) a firewall sees.
type PacketKey struct {
	Protocol string
	DstPort  int
}

// RuleEval records why one rule did or did not match.
type RuleEval struct {
	RuleID string `json:"rule_id"`
	Action string `json:"action"`
	Match  string `json:"match"`
	Note   string `json:"note,omitempty"`
	Result string `json:"result"`           // match | no-match | disabled
	Reason string `json:"reason,omitempty"` // disabled | source | destination | protocol | port
}

// ChainResult is the outcome of first-match evaluation of one chain.
type ChainResult struct {
	LanID       string
	Chain       string
	Allowed     bool
	DefaultDeny bool
	Matched     *model.Rule
	MatchedIdx  int
	Evaluated   []RuleEval
}

func protocolMatches(ruleProto, pktProto string) bool {
	rp := strings.ToLower(ruleProto)
	if rp == "" || rp == "any" {
		return true
	}
	return rp == strings.ToLower(pktProto)
}

// EvaluateChain runs the ordered rules of one chain. First enabled match wins;
// disabled rules are recorded as skipped; no match is the implicit default deny.
// When hits is true, the matched rule's hit counter is incremented.
func EvaluateChain(lan *model.Lan, chainName string, pk PacketKey, src, dst *model.Host, hits bool) ChainResult {
	res := ChainResult{LanID: lan.ID, Chain: chainName}
	var rules []model.Rule
	if chainName == "ingress" {
		rules = lan.Ingress
	} else {
		rules = lan.Egress
	}
	for i := range rules {
		r := rules[i]
		ev := RuleEval{RuleID: r.ID, Action: r.Action, Match: model.RuleSummary(r), Note: r.Note}
		if !r.Enabled {
			ev.Result, ev.Reason = "disabled", "disabled"
			res.Evaluated = append(res.Evaluated, ev)
			continue
		}
		if !model.SelectorMatches(r.From, src) {
			ev.Result, ev.Reason = "no-match", "source"
			res.Evaluated = append(res.Evaluated, ev)
			continue
		}
		if !model.SelectorMatches(r.To, dst) {
			ev.Result, ev.Reason = "no-match", "destination"
			res.Evaluated = append(res.Evaluated, ev)
			continue
		}
		if !protocolMatches(r.Protocol, pk.Protocol) {
			ev.Result, ev.Reason = "no-match", "protocol"
			res.Evaluated = append(res.Evaluated, ev)
			continue
		}
		if r.Port != 0 && r.Port != pk.DstPort {
			ev.Result, ev.Reason = "no-match", "port"
			res.Evaluated = append(res.Evaluated, ev)
			continue
		}
		ev.Result = "match"
		res.Evaluated = append(res.Evaluated, ev)
		if hits {
			rules[i].Hits++
		}
		matched := rules[i]
		res.Matched = &matched
		res.MatchedIdx = i
		res.Allowed = r.Action == "allow"
		return res
	}
	res.DefaultDeny = true
	return res
}

// NewRule describes a firewall rule to add from the CLI.
type NewRule struct {
	Action   string
	From     string
	To       string
	Protocol string
	Port     int
	Note     string
	Top      bool
}

func validRuleProto(p string) bool {
	switch p {
	case "any", "tcp", "udp", "icmp":
		return true
	}
	return false
}

// AddRule validates and inserts a rule at the top or bottom of a LAN chain.
func (e *Engine) AddRule(lanID, chain string, nr NewRule) (*model.Rule, error) {
	lan := e.State.Topology.Lan(lanID)
	if lan == nil {
		return nil, fmt.Errorf("unknown lan %q", lanID)
	}
	if chain != "egress" && chain != "ingress" {
		return nil, fmt.Errorf("chain must be egress or ingress")
	}
	nr.Action = strings.ToLower(strings.TrimSpace(nr.Action))
	if nr.Action != "allow" && nr.Action != "deny" {
		return nil, fmt.Errorf("action must be allow or deny")
	}
	nr.Protocol = strings.ToLower(strings.TrimSpace(nr.Protocol))
	if nr.Protocol == "" {
		nr.Protocol = "any"
	}
	if nr.Protocol == "*" {
		nr.Protocol = "any"
	}
	if !validRuleProto(nr.Protocol) {
		return nil, fmt.Errorf("protocol must be any, tcp, udp, or icmp")
	}
	if nr.Port < 0 || nr.Port > 65535 {
		return nil, fmt.Errorf("port must be between 1 and 65535 (or 0 for any)")
	}
	nr.From = model.NormalizeSelector(nr.From)
	nr.To = model.NormalizeSelector(nr.To)
	if err := model.ValidateSelector(&e.State.Topology, nr.From); err != nil {
		return nil, fmt.Errorf("from: %w", err)
	}
	if err := model.ValidateSelector(&e.State.Topology, nr.To); err != nil {
		return nil, fmt.Errorf("to: %w", err)
	}
	nr.Note = strings.TrimSpace(nr.Note)

	code := "eg"
	existing := lan.Egress
	if chain == "ingress" {
		code = "in"
		existing = lan.Ingress
	}
	prefix := fmt.Sprintf("%s-%s-", lan.ID, code)
	maxN := 0
	for _, r := range existing {
		if strings.HasPrefix(r.ID, prefix) {
			if n, err := strconv.Atoi(strings.TrimPrefix(r.ID, prefix)); err == nil && n > maxN {
				maxN = n
			}
		}
	}
	id := fmt.Sprintf("%s%02d", prefix, maxN+1)
	for {
		_, _, _, clash := e.State.Topology.FindRule(id)
		if clash == nil {
			break
		}
		maxN++
		id = fmt.Sprintf("%s%02d", prefix, maxN+1)
	}
	rule := model.Rule{
		ID: id, Action: nr.Action, From: nr.From, To: nr.To, Protocol: nr.Protocol,
		Port: nr.Port, Note: nr.Note, Enabled: true, Hits: 0,
	}
	target := lan.Chain(chain)
	if nr.Top {
		*target = append([]model.Rule{rule}, *target...)
	} else {
		*target = append(*target, rule)
	}
	e.appendEvent(Event{
		Kind: "policy", Verdict: "info", Code: "RULE_ADD", RuleID: rule.ID,
		Summary: fmt.Sprintf("added %s %s %s @%s %s", strings.ToUpper(rule.Action), rule.ID, chain, lan.ID, model.RuleSummary(rule)),
	})
	return &rule, nil
}

// SetRuleEnabled toggles a rule without removing it.
func (e *Engine) SetRuleEnabled(id string, enabled bool) (*model.Rule, error) {
	_, chain, _, r := e.State.Topology.FindRule(id)
	if r == nil {
		return nil, fmt.Errorf("unknown rule %q", id)
	}
	changed := r.Enabled != enabled
	r.Enabled = enabled
	if changed {
		code := "RULE_ENABLE"
		if !enabled {
			code = "RULE_DISABLE"
		}
		e.appendEvent(Event{Kind: "policy", Verdict: "info", Code: code, RuleID: r.ID,
			Summary: fmt.Sprintf("%s rule %s (%s %s)", map[bool]string{true: "enabled", false: "disabled"}[enabled], r.ID, r.Action, chain)})
	}
	out := *r
	return &out, nil
}

// RemoveRule deletes a rule by ID.
func (e *Engine) RemoveRule(id string) (*model.Rule, error) {
	lan, chain, idx, r := e.State.Topology.FindRule(id)
	if r == nil {
		return nil, fmt.Errorf("unknown rule %q", id)
	}
	removed := *r
	target := lan.Chain(chain)
	*target = append((*target)[:idx], (*target)[idx+1:]...)
	e.appendEvent(Event{Kind: "policy", Verdict: "info", Code: "RULE_RM", RuleID: removed.ID,
		Summary: fmt.Sprintf("removed rule %s (%s %s@%s)", removed.ID, removed.Action, chain, lan.ID)})
	return &removed, nil
}

// MoveRule reorders a rule within its own chain. direction is one of
// up, down, top, bottom. It returns the rule and its new 1-based position.
func (e *Engine) MoveRule(id, direction string) (*model.Rule, int, error) {
	lan, chain, idx, r := e.State.Topology.FindRule(id)
	if r == nil {
		return nil, 0, fmt.Errorf("unknown rule %q", id)
	}
	target := lan.Chain(chain)
	rules := *target
	n := len(rules)
	newIdx := idx
	switch strings.ToLower(direction) {
	case "up":
		if idx > 0 {
			newIdx = idx - 1
		}
	case "down":
		if idx < n-1 {
			newIdx = idx + 1
		}
	case "top":
		newIdx = 0
	case "bottom":
		newIdx = n - 1
	default:
		return nil, 0, fmt.Errorf("direction must be up, down, top, or bottom")
	}
	if newIdx != idx {
		moved := rules[idx]
		rules = append(rules[:idx], rules[idx+1:]...)
		rules = append(rules, model.Rule{})
		copy(rules[newIdx+1:], rules[newIdx:])
		rules[newIdx] = moved
		*target = rules
		e.appendEvent(Event{Kind: "policy", Verdict: "info", Code: "RULE_MOVE", RuleID: id,
			Summary: fmt.Sprintf("moved rule %s %s to position %d in %s@%s", id, direction, newIdx+1, chain, lan.ID)})
	}
	moved := (*target)[newIdx]
	return &moved, newIdx + 1, nil
}
