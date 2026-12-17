package netstack

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"testing"
)

func TestIPv4ChecksumKnownVector(t *testing.T) {
	// Classic RFC 1071-style header: 45 00 00 3c 1c 46 40 00 40 06 00 00 ac 10 0a 63 ac 10 0a 0c
	p := IPv4Packet{
		TOS: 0, ID: 0x1c46, FlagsFragment: IPv4FlagDF, TTL: 64, Protocol: ProtoTCP,
		Src: netip.MustParseAddr("172.16.10.99"), Dst: netip.MustParseAddr("172.16.10.12"),
		Payload: make([]byte, 40),
	}
	b, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	got := binary.BigEndian.Uint16(b[10:12])
	if got != 0xb1e6 {
		t.Fatalf("checksum = 0x%04x, want 0xb1e6", got)
	}
	if b[4] != 0x1c || b[5] != 0x46 {
		t.Fatalf("unexpected ID bytes: %x", b[4:6])
	}
}

func TestBuildInspectTCPSYN(t *testing.T) {
	srcMAC, dstMAC := MustMAC("02:42:0a:0a:0a:15"), MustMAC("02:42:0a:0a:0a:01")
	src, dst := netip.MustParseAddr("10.10.10.21"), netip.MustParseAddr("10.10.10.101")
	frame, err := BuildTCPSYNFrame(srcMAC, dstMAC, 10, src, dst, 49152, 443, 7, 64, 7)
	if err != nil {
		t.Fatal(err)
	}
	info, err := InspectFrame(frame)
	if err != nil {
		t.Fatalf("inspect: %v", err)
	}
	if info.VLAN != 10 || info.SrcPort != 49152 || info.DstPort != 443 || info.TCPFlags != TCPSyn || info.TTL != 64 {
		t.Fatalf("unexpected info: %+v", info)
	}
	if info.WireLen != 58 {
		t.Fatalf("wire len = %d, want 58", info.WireLen)
	}
	if info.SrcIP != src || info.DstIP != dst || info.Protocol != ProtoTCP {
		t.Fatalf("unexpected addresses/protocol: %+v", info)
	}

	// Corrupt one byte of the TCP checksum and ensure it is rejected.
	bad := append([]byte(nil), frame...)
	bad[len(bad)-9] ^= 0x01
	if _, err := InspectFrame(bad); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("corrupted TCP checksum error = %v, want ErrBadChecksum", err)
	}
	// Corrupt the IPv4 header checksum.
	bad = append([]byte(nil), frame...)
	bad[18+10] ^= 0xff
	if _, err := InspectFrame(bad); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("corrupted IPv4 checksum error = %v, want ErrBadChecksum", err)
	}
}

func TestNextHopFrame(t *testing.T) {
	srcMAC, gwMAC := MustMAC("02:42:0a:0a:0a:15"), MustMAC("02:42:0a:0a:0a:01")
	newSrc, newDst := MustMAC("02:42:0a:0a:14:01"), MustMAC("02:42:0a:0a:14:65")
	src, dst := netip.MustParseAddr("10.10.10.21"), netip.MustParseAddr("10.10.20.101")
	frame, err := BuildTCPSYNFrame(srcMAC, gwMAC, 10, src, dst, 50000, 8080, 1, 64, 1)
	if err != nil {
		t.Fatal(err)
	}
	_, info, err := NextHopFrame(frame, newSrc, newDst, 20, true)
	if err != nil {
		t.Fatal(err)
	}
	if info.TTL != 63 || info.VLAN != 20 || info.SrcMAC != newSrc || info.DstMAC != newDst {
		t.Fatalf("unexpected rewritten info: %+v", info)
	}
	if info.SrcPort != 50000 || info.DstPort != 8080 || info.SrcIP != src || info.DstIP != dst {
		t.Fatalf("L3/L4 fields changed across hop: %+v", info)
	}
	// The original frame must still validate at TTL 64.
	orig, err := InspectFrame(frame)
	if err != nil || orig.TTL != 64 {
		t.Fatalf("original frame mutated: %+v err=%v", orig, err)
	}

	// TTL 1 cannot be forwarded.
	ttl1, err := BuildTCPSYNFrame(srcMAC, gwMAC, 10, src, dst, 50000, 8080, 1, 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := NextHopFrame(ttl1, newSrc, newDst, 20, true); !errors.Is(err, ErrTTLExpired) {
		t.Fatalf("ttl=1 forward error = %v, want ErrTTLExpired", err)
	}

	// Untagged WAN rewrite strips the 802.1Q tag.
	wan, wanInfo, err := NextHopFrame(frame, newSrc, newDst, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if wanInfo.VLAN != 0 || len(wan) != len(frame)-4 {
		t.Fatalf("expected untagged frame, vlan=%d len=%d vs %d", wanInfo.VLAN, len(wan), len(frame))
	}
	parsed, err := ParseEthernet(wan)
	if err != nil || parsed.VLAN != 0 {
		t.Fatalf("parse wan frame: vlan=%d err=%v", parsed.VLAN, err)
	}
}

func TestUDPRoundTripAndChecksum(t *testing.T) {
	src, dst := netip.MustParseAddr("10.10.10.21"), netip.MustParseAddr("10.10.10.102")
	dg := UDPSegment{SrcPort: 50000, DstPort: 5353, Payload: []byte("hello udp")}
	b, err := dg.Marshal(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseUDP(b, src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(parsed.Payload) != "hello udp" || parsed.Length != uint16(len(b)) {
		t.Fatalf("unexpected parsed UDP: %+v", parsed)
	}
	bad := append([]byte(nil), b...)
	bad[len(bad)-1] ^= 0x20
	if _, err := ParseUDP(bad, src, dst); !errors.Is(err, ErrBadChecksum) {
		t.Fatalf("corrupt UDP error = %v, want ErrBadChecksum", err)
	}

	frame, err := BuildUDPFrame(MustMAC("02:42:0a:0a:0a:15"), MustMAC("02:42:0a:0a:0a:66"), 10, src, dst, 50000, 5353, 64, 3, []byte("payload"))
	if err != nil {
		t.Fatal(err)
	}
	info, err := InspectFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if info.Protocol != ProtoUDP || string(info.Payload) != "payload" || info.SrcPort != 50000 || info.DstPort != 5353 {
		t.Fatalf("unexpected UDP frame info: %+v", info)
	}
}

func TestTCPWithPayloadRoundTrip(t *testing.T) {
	src, dst := netip.MustParseAddr("10.20.30.21"), netip.MustParseAddr("10.20.30.111")
	seg := TCPSegment{SrcPort: 12345, DstPort: 8443, Seq: 99, Ack: 100, Flags: TCPPsh | TCPAck, Payload: []byte("GET /repo")}
	b, err := seg.Marshal(src, dst)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseTCP(b, src, dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(parsed.Payload) != "GET /repo" || parsed.Flags != TCPPsh|TCPAck || parsed.Seq != 99 || parsed.Ack != 100 {
		t.Fatalf("unexpected parsed TCP: %+v", parsed)
	}
}
