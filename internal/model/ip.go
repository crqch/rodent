package model

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
)

var (
	labelRe  = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	slugRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,47}$`)
	hostIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)
)

func IsLabel(s string) bool  { return labelRe.MatchString(s) }
func IsSlug(s string) bool   { return slugRe.MatchString(s) }
func IsHostID(s string) bool { return hostIDRe.MatchString(s) }

func IsValidDomain(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	labels := strings.Split(s, ".")
	if len(labels) < 2 {
		return false
	}
	for _, l := range labels {
		if !IsLabel(l) {
			return false
		}
	}
	return true
}

func IsValidFQDN(s string) bool {
	if len(s) == 0 || len(s) > 253 {
		return false
	}
	for _, l := range strings.Split(s, ".") {
		if !IsLabel(l) {
			return false
		}
	}
	return true
}

// ParseIPv4 parses a dotted-quad IPv4 address.
func ParseIPv4(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(strings.TrimSpace(s))
	if err != nil || !a.Is4() {
		return netip.Addr{}, fmt.Errorf("invalid IPv4 address %q", s)
	}
	return a, nil
}

// ParsePrefix parses an IPv4 CIDR prefix.
func ParsePrefix(s string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(strings.TrimSpace(s))
	if err != nil || !p.Addr().Is4() {
		return netip.Prefix{}, fmt.Errorf("invalid IPv4 CIDR %q", s)
	}
	return p.Masked(), nil
}

func PrefixString(p netip.Prefix) string { return p.Masked().String() }

// AddrUint32 converts an IPv4 address to a host-order uint32.
func AddrUint32(a netip.Addr) uint32 {
	b := a.As4()
	return binary.BigEndian.Uint32(b[:])
}

// Uint32Addr converts a host-order uint32 to an IPv4 address.
func Uint32Addr(v uint32) netip.Addr {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return netip.AddrFrom4(b)
}

// PrefixRange returns the first and last address of a prefix.
func PrefixRange(p netip.Prefix) (first, last netip.Addr) {
	p = p.Masked()
	base := AddrUint32(p.Addr())
	hostBits := uint(32 - p.Bits())
	size := uint32(0)
	if hostBits == 32 {
		size = ^uint32(0)
	} else {
		size = (uint32(1) << hostBits) - 1
	}
	return Uint32Addr(base), Uint32Addr(base + size)
}

// HostRange returns the first and last usable host addresses in a subnet.
func HostRange(p netip.Prefix) (first, last netip.Addr, ok bool) {
	if !p.Addr().Is4() || p.Bits() > 30 {
		return netip.Addr{}, netip.Addr{}, false
	}
	first, last = PrefixRange(p)
	return Uint32Addr(AddrUint32(first) + 1), Uint32Addr(AddrUint32(last) - 1), true
}

// FirstHost returns network+1 for an IPv4 subnet.
func FirstHost(p netip.Prefix) (netip.Addr, bool) {
	first, _, ok := HostRange(p)
	return first, ok
}

// IsUsableHost reports whether ip can be assigned to an interface inside p
// (not the network address, broadcast address, or outside the prefix).
func IsUsableHost(p netip.Prefix, ip netip.Addr) bool {
	if !p.Addr().Is4() || p.Bits() > 30 || !p.Contains(ip) {
		return false
	}
	network, broadcast := PrefixRange(p)
	return ip != network && ip != broadcast
}

func PrefixRangeAddr(p netip.Prefix, off uint32) netip.Addr {
	first, _ := PrefixRange(p)
	return Uint32Addr(AddrUint32(first) + off)
}

// MACForIP returns a deterministic locally administered MAC derived from an
// IPv4 address. 02:42 is the locally administered / Docker-style prefix.
func MACForIP(ip string) string {
	a, err := ParseIPv4(ip)
	if err != nil {
		return "02:42:00:00:00:00"
	}
	b := a.As4()
	return fmt.Sprintf("02:42:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3])
}

// PrefixOverlap reports whether two IPv4 prefixes share any address.
func PrefixOverlap(a, b netip.Prefix) bool {
	return a.Masked().Overlaps(b.Masked())
}

// SelectorMatches evaluates a firewall selector against a host.
//
// Selectors:
//
//	any
//	agent:<id>   tool:<id>
//	lan:<id>     site:<id>
//	<ip>         <ip>/<prefix>
func SelectorMatches(sel string, h *Host) bool {
	if h == nil || sel == "" {
		return false
	}
	sel = strings.TrimSpace(sel)
	if sel == "any" || sel == "*" {
		return true
	}
	if kind, val, ok := strings.Cut(sel, ":"); ok {
		switch kind {
		case "agent":
			return h.Kind == "agent" && h.ID == val
		case "tool":
			return h.Kind == "tool" && h.ID == val
		case "lan":
			return h.LanID == val
		case "site":
			return h.SiteID == val
		}
		return false
	}
	ip, err := ParseIPv4(h.IP)
	if err != nil {
		return false
	}
	if strings.Contains(sel, "/") {
		p, err := ParsePrefix(sel)
		if err != nil {
			return false
		}
		return p.Contains(ip)
	}
	a, err := ParseIPv4(sel)
	return err == nil && a == ip
}

// ValidateSelector checks that a selector is syntactically valid and refers to
// existing topology objects.
func ValidateSelector(t *Topology, sel string) error {
	sel = strings.TrimSpace(sel)
	if sel == "any" || sel == "*" {
		return nil
	}
	if kind, val, ok := strings.Cut(sel, ":"); ok {
		if val == "" {
			return fmt.Errorf("selector %q has an empty value", sel)
		}
		switch kind {
		case "agent":
			if t.Agent(val) == nil {
				return fmt.Errorf("selector %q refers to unknown agent %q", sel, val)
			}
		case "tool":
			if t.Tool(val) == nil {
				return fmt.Errorf("selector %q refers to unknown tool %q", sel, val)
			}
		case "lan":
			if t.Lan(val) == nil {
				return fmt.Errorf("selector %q refers to unknown lan %q", sel, val)
			}
		case "site":
			if t.Site(val) == nil {
				return fmt.Errorf("selector %q refers to unknown site %q", sel, val)
			}
		default:
			return fmt.Errorf("selector %q has unknown kind %q (use agent:, tool:, lan:, or site:)", sel, kind)
		}
		return nil
	}
	if strings.Contains(sel, "/") {
		if _, err := ParsePrefix(sel); err != nil {
			return fmt.Errorf("selector %q is not a valid IPv4 CIDR", sel)
		}
		return nil
	}
	if _, err := ParseIPv4(sel); err != nil {
		return fmt.Errorf("selector %q is not any, a known object, an IPv4 address, or a CIDR", sel)
	}
	return nil
}

// NormalizeSelector canonicalizes "any" aliases and IPv4/CIDR selectors.
func NormalizeSelector(sel string) string {
	sel = strings.TrimSpace(sel)
	if sel == "*" {
		return "any"
	}
	if strings.Contains(sel, ":") {
		return sel
	}
	if strings.Contains(sel, "/") {
		if p, err := ParsePrefix(sel); err == nil {
			return p.String()
		}
		return sel
	}
	if a, err := ParseIPv4(sel); err == nil {
		return a.String()
	}
	return sel
}
