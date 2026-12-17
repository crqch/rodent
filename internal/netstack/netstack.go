// Package netstack implements the packet formats the emulator actually moves
// through its virtual switch and routers: Ethernet II with optional 802.1Q
// VLAN tags, IPv4, TCP, and UDP. Checksums are computed and verified on every
// hop so the data plane is not merely a logical drawing.
package netstack

import (
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"
	"strings"
)

const (
	EtherTypeIPv4 = 0x0800
	EtherTypeVLAN = 0x8100

	ProtoICMP = 1
	ProtoTCP  = 6
	ProtoUDP  = 17

	TCPFin = 0x01
	TCPSyn = 0x02
	TCPRst = 0x04
	TCPPsh = 0x08
	TCPAck = 0x10

	IPv4FlagDF = 0x4000
)

var (
	ErrTTLExpired  = errors.New("ttl expired")
	ErrBadChecksum = errors.New("bad checksum")
)

// MAC is a 48-bit Ethernet address.
type MAC [6]byte

func (m MAC) String() string {
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", m[0], m[1], m[2], m[3], m[4], m[5])
}

func (m MAC) IsBroadcast() bool {
	return m == MAC{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}
}

func ParseMAC(s string) (MAC, error) {
	var m MAC
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 6 {
		return m, fmt.Errorf("invalid MAC %q", s)
	}
	for i, p := range parts {
		if len(p) != 2 {
			return m, fmt.Errorf("invalid MAC %q", s)
		}
		var v byte
		if _, err := fmt.Sscanf(p, "%02x", &v); err != nil {
			return m, fmt.Errorf("invalid MAC %q", s)
		}
		m[i] = v
	}
	return m, nil
}

func MustMAC(s string) MAC {
	m, err := ParseMAC(s)
	if err != nil {
		panic(err)
	}
	return m
}

// EthernetFrame is an Ethernet II frame carrying an IPv4 payload. VLAN 0 means
// untagged; 1..4094 emits an 802.1Q tag.
type EthernetFrame struct {
	Dst     MAC
	Src     MAC
	VLAN    uint16
	Payload []byte
}

func (f EthernetFrame) Marshal() []byte {
	size := 14 + len(f.Payload)
	if f.VLAN != 0 {
		size += 4
	}
	b := make([]byte, 0, size)
	b = append(b, f.Dst[:]...)
	b = append(b, f.Src[:]...)
	if f.VLAN != 0 {
		b = binary.BigEndian.AppendUint16(b, EtherTypeVLAN)
		b = binary.BigEndian.AppendUint16(b, f.VLAN&0x0fff)
	}
	b = binary.BigEndian.AppendUint16(b, EtherTypeIPv4)
	b = append(b, f.Payload...)
	return b
}

func ParseEthernet(b []byte) (EthernetFrame, error) {
	var f EthernetFrame
	if len(b) < 14 {
		return f, errors.New("ethernet frame too short")
	}
	copy(f.Dst[:], b[0:6])
	copy(f.Src[:], b[6:12])
	off := 12
	etherType := binary.BigEndian.Uint16(b[off : off+2])
	off += 2
	if etherType == EtherTypeVLAN {
		if len(b) < 18 {
			return f, errors.New("truncated 802.1q tag")
		}
		f.VLAN = binary.BigEndian.Uint16(b[off:off+2]) & 0x0fff
		off += 2
		etherType = binary.BigEndian.Uint16(b[off : off+2])
		off += 2
	}
	if etherType != EtherTypeIPv4 {
		return f, fmt.Errorf("unsupported ethertype 0x%04x", etherType)
	}
	f.Payload = append([]byte(nil), b[off:]...)
	return f, nil
}

// IPv4Packet is a minimal IPv4 packet (no options on emit, options skipped on parse).
type IPv4Packet struct {
	TOS           uint8
	TotalLength   uint16
	ID            uint16
	FlagsFragment uint16
	TTL           uint8
	Protocol      uint8
	Checksum      uint16
	Src           netip.Addr
	Dst           netip.Addr
	Payload       []byte
}

func (p IPv4Packet) Marshal() ([]byte, error) {
	if !p.Src.Is4() || !p.Dst.Is4() {
		return nil, errors.New("ipv4 packet requires IPv4 addresses")
	}
	total := 20 + len(p.Payload)
	if total > 0xffff {
		return nil, errors.New("ipv4 payload too large")
	}
	b := make([]byte, total)
	b[0] = 0x45
	b[1] = p.TOS
	binary.BigEndian.PutUint16(b[2:4], uint16(total))
	binary.BigEndian.PutUint16(b[4:6], p.ID)
	binary.BigEndian.PutUint16(b[6:8], p.FlagsFragment)
	b[8] = p.TTL
	b[9] = p.Protocol
	copy(b[12:16], p.Src.AsSlice())
	copy(b[16:20], p.Dst.AsSlice())
	binary.BigEndian.PutUint16(b[10:12], Checksum(b[:20]))
	copy(b[20:], p.Payload)
	return b, nil
}

func ParseIPv4(b []byte) (IPv4Packet, error) {
	var p IPv4Packet
	if len(b) < 20 {
		return p, errors.New("ipv4 packet too short")
	}
	if b[0]>>4 != 4 {
		return p, fmt.Errorf("unsupported ip version %d", b[0]>>4)
	}
	ihl := int(b[0]&0x0f) * 4
	if ihl < 20 || len(b) < ihl {
		return p, errors.New("invalid ipv4 header length")
	}
	total := int(binary.BigEndian.Uint16(b[2:4]))
	if total < ihl || total > len(b) {
		return p, fmt.Errorf("invalid ipv4 total length %d (have %d bytes)", total, len(b))
	}
	if Checksum(b[:ihl]) != 0 {
		return p, fmt.Errorf("%w: ipv4 header", ErrBadChecksum)
	}
	p.TOS = b[1]
	p.TotalLength = uint16(total)
	p.ID = binary.BigEndian.Uint16(b[4:6])
	p.FlagsFragment = binary.BigEndian.Uint16(b[6:8])
	p.TTL = b[8]
	p.Protocol = b[9]
	p.Checksum = binary.BigEndian.Uint16(b[10:12])
	p.Src = netip.AddrFrom4([4]byte(b[12:16]))
	p.Dst = netip.AddrFrom4([4]byte(b[16:20]))
	p.Payload = append([]byte(nil), b[ihl:total]...)
	return p, nil
}

// Checksum computes the RFC 1071 Internet checksum.
func Checksum(data []byte) uint16 {
	var sum uint32
	for i := 0; i+1 < len(data); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(data[i : i+2]))
	}
	if len(data)%2 == 1 {
		sum += uint32(data[len(data)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func pseudoHeader(src, dst netip.Addr, proto uint8, length int) []byte {
	b := make([]byte, 12, 12+length)
	copy(b[0:4], src.AsSlice())
	copy(b[4:8], dst.AsSlice())
	b[8] = 0
	b[9] = proto
	binary.BigEndian.PutUint16(b[10:12], uint16(length))
	return b
}

func transportChecksum(src, dst netip.Addr, proto uint8, segment []byte) uint16 {
	buf := append(pseudoHeader(src, dst, proto, len(segment)), segment...)
	return Checksum(buf)
}

// TCPSegment is a minimal TCP segment (no options emitted).
type TCPSegment struct {
	SrcPort  uint16
	DstPort  uint16
	Seq      uint32
	Ack      uint32
	Flags    uint8
	Window   uint16
	Checksum uint16
	Urgent   uint16
	Payload  []byte
}

func (s TCPSegment) Marshal(srcIP, dstIP netip.Addr) ([]byte, error) {
	if !srcIP.Is4() || !dstIP.Is4() {
		return nil, errors.New("tcp requires IPv4 addresses")
	}
	segLen := 20 + len(s.Payload)
	if segLen > 0xffff {
		return nil, errors.New("tcp segment too large")
	}
	b := make([]byte, segLen)
	binary.BigEndian.PutUint16(b[0:2], s.SrcPort)
	binary.BigEndian.PutUint16(b[2:4], s.DstPort)
	binary.BigEndian.PutUint32(b[4:8], s.Seq)
	binary.BigEndian.PutUint32(b[8:12], s.Ack)
	b[12] = 5 << 4
	b[13] = s.Flags
	window := s.Window
	if window == 0 {
		window = 64240
	}
	binary.BigEndian.PutUint16(b[14:16], window)
	binary.BigEndian.PutUint16(b[18:20], s.Urgent)
	copy(b[20:], s.Payload)
	binary.BigEndian.PutUint16(b[16:18], transportChecksum(srcIP, dstIP, ProtoTCP, b))
	return b, nil
}

func ParseTCP(b []byte, srcIP, dstIP netip.Addr) (TCPSegment, error) {
	var s TCPSegment
	if len(b) < 20 {
		return s, errors.New("tcp segment too short")
	}
	off := int(b[12]>>4) * 4
	if off < 20 || off > len(b) {
		return s, errors.New("invalid tcp data offset")
	}
	if transportChecksum(srcIP, dstIP, ProtoTCP, b) != 0 {
		return s, fmt.Errorf("%w: tcp", ErrBadChecksum)
	}
	s.SrcPort = binary.BigEndian.Uint16(b[0:2])
	s.DstPort = binary.BigEndian.Uint16(b[2:4])
	s.Seq = binary.BigEndian.Uint32(b[4:8])
	s.Ack = binary.BigEndian.Uint32(b[8:12])
	s.Flags = b[13]
	s.Window = binary.BigEndian.Uint16(b[14:16])
	s.Checksum = binary.BigEndian.Uint16(b[16:18])
	s.Urgent = binary.BigEndian.Uint16(b[18:20])
	s.Payload = append([]byte(nil), b[off:]...)
	return s, nil
}

// UDPSegment is a UDP datagram.
type UDPSegment struct {
	SrcPort  uint16
	DstPort  uint16
	Length   uint16
	Checksum uint16
	Payload  []byte
}

func (s UDPSegment) Marshal(srcIP, dstIP netip.Addr) ([]byte, error) {
	if !srcIP.Is4() || !dstIP.Is4() {
		return nil, errors.New("udp requires IPv4 addresses")
	}
	total := 8 + len(s.Payload)
	if total > 0xffff {
		return nil, errors.New("udp datagram too large")
	}
	b := make([]byte, total)
	binary.BigEndian.PutUint16(b[0:2], s.SrcPort)
	binary.BigEndian.PutUint16(b[2:4], s.DstPort)
	binary.BigEndian.PutUint16(b[4:6], uint16(total))
	copy(b[8:], s.Payload)
	cs := transportChecksum(srcIP, dstIP, ProtoUDP, b)
	if cs == 0 {
		cs = 0xffff
	}
	binary.BigEndian.PutUint16(b[6:8], cs)
	return b, nil
}

func ParseUDP(b []byte, srcIP, dstIP netip.Addr) (UDPSegment, error) {
	var s UDPSegment
	if len(b) < 8 {
		return s, errors.New("udp datagram too short")
	}
	length := int(binary.BigEndian.Uint16(b[4:6]))
	if length < 8 || length > len(b) {
		return s, fmt.Errorf("invalid udp length %d", length)
	}
	b = b[:length]
	cs := binary.BigEndian.Uint16(b[6:8])
	if cs != 0 && transportChecksum(srcIP, dstIP, ProtoUDP, b) != 0 {
		return s, fmt.Errorf("%w: udp", ErrBadChecksum)
	}
	s.SrcPort = binary.BigEndian.Uint16(b[0:2])
	s.DstPort = binary.BigEndian.Uint16(b[2:4])
	s.Length = uint16(length)
	s.Checksum = cs
	s.Payload = append([]byte(nil), b[8:]...)
	return s, nil
}

// PacketInfo is the decoded view of a frame after full checksum verification.
type PacketInfo struct {
	SrcMAC   MAC
	DstMAC   MAC
	VLAN     uint16
	SrcIP    netip.Addr
	DstIP    netip.Addr
	Protocol uint8
	TTL      uint8
	ID       uint16
	SrcPort  uint16
	DstPort  uint16
	TCPFlags uint8
	Seq      uint32
	Ack      uint32
	Payload  []byte
	WireLen  int
}

// L4Name returns "tcp", "udp", "icmp", or the numeric protocol.
func (p PacketInfo) L4Name() string {
	switch p.Protocol {
	case ProtoTCP:
		return "tcp"
	case ProtoUDP:
		return "udp"
	case ProtoICMP:
		return "icmp"
	default:
		return fmt.Sprintf("ip/%d", p.Protocol)
	}
}

func inspectPayload(protocol uint8, payload []byte, src, dst netip.Addr, info *PacketInfo) error {
	switch protocol {
	case ProtoTCP:
		seg, err := ParseTCP(payload, src, dst)
		if err != nil {
			return err
		}
		info.SrcPort, info.DstPort = seg.SrcPort, seg.DstPort
		info.TCPFlags, info.Seq, info.Ack = seg.Flags, seg.Seq, seg.Ack
		info.Payload = seg.Payload
	case ProtoUDP:
		dg, err := ParseUDP(payload, src, dst)
		if err != nil {
			return err
		}
		info.SrcPort, info.DstPort = dg.SrcPort, dg.DstPort
		info.Payload = dg.Payload
	default:
		info.Payload = append([]byte(nil), payload...)
	}
	return nil
}

// InspectFrame parses and fully validates an Ethernet frame: VLAN tag, IPv4
// header checksum, and TCP/UDP checksum.
func InspectFrame(frame []byte) (PacketInfo, error) {
	var info PacketInfo
	eth, err := ParseEthernet(frame)
	if err != nil {
		return info, err
	}
	ip, err := ParseIPv4(eth.Payload)
	if err != nil {
		return info, err
	}
	info.SrcMAC, info.DstMAC, info.VLAN = eth.Src, eth.Dst, eth.VLAN
	info.SrcIP, info.DstIP = ip.Src, ip.Dst
	info.Protocol, info.TTL, info.ID = ip.Protocol, ip.TTL, ip.ID
	info.WireLen = len(frame)
	if err := inspectPayload(ip.Protocol, ip.Payload, ip.Src, ip.Dst, &info); err != nil {
		return info, err
	}
	return info, nil
}

// NextHopFrame rewrites L2 headers for a routed hop: new source/destination
// MACs, new VLAN tag, and optionally a TTL decrement with a fresh IPv4 checksum.
// It verifies all existing checksums before forwarding.
func NextHopFrame(frame []byte, newSrc, newDst MAC, newVLAN uint16, decrementTTL bool) ([]byte, PacketInfo, error) {
	info, err := InspectFrame(frame)
	if err != nil {
		return nil, info, err
	}
	eth, _ := ParseEthernet(frame)
	ip, _ := ParseIPv4(eth.Payload)
	if decrementTTL {
		if ip.TTL <= 1 {
			info.TTL = 0
			return nil, info, ErrTTLExpired
		}
		ip.TTL--
		ip.Checksum = 0
	}
	ipBytes, err := ip.Marshal()
	if err != nil {
		return nil, info, err
	}
	out := EthernetFrame{Dst: newDst, Src: newSrc, VLAN: newVLAN, Payload: ipBytes}.Marshal()
	info.SrcMAC, info.DstMAC, info.VLAN = newSrc, newDst, newVLAN
	info.TTL = ip.TTL
	info.WireLen = len(out)
	return out, info, nil
}

// BuildTCPSYNFrame constructs a complete VLAN-tagged Ethernet/IPv4/TCP SYN frame
// with valid checksums. It is used as the packet that enters the emulated data
// plane for every request.
func BuildTCPSYNFrame(srcMAC, dstMAC MAC, vlan uint16, srcIP, dstIP netip.Addr, srcPort, dstPort uint16, seq uint32, ttl uint8, id uint16) ([]byte, error) {
	seg := TCPSegment{SrcPort: srcPort, DstPort: dstPort, Seq: seq, Flags: TCPSyn, Window: 64240}
	tcpBytes, err := seg.Marshal(srcIP, dstIP)
	if err != nil {
		return nil, err
	}
	ip := IPv4Packet{TOS: 0, ID: id, FlagsFragment: IPv4FlagDF, TTL: ttl, Protocol: ProtoTCP, Src: srcIP, Dst: dstIP, Payload: tcpBytes}
	ipBytes, err := ip.Marshal()
	if err != nil {
		return nil, err
	}
	return EthernetFrame{Dst: dstMAC, Src: srcMAC, VLAN: vlan, Payload: ipBytes}.Marshal(), nil
}

// BuildUDPFrame constructs a complete VLAN-tagged Ethernet/IPv4/UDP frame.
func BuildUDPFrame(srcMAC, dstMAC MAC, vlan uint16, srcIP, dstIP netip.Addr, srcPort, dstPort uint16, ttl uint8, id uint16, payload []byte) ([]byte, error) {
	dg := UDPSegment{SrcPort: srcPort, DstPort: dstPort, Payload: payload}
	udpBytes, err := dg.Marshal(srcIP, dstIP)
	if err != nil {
		return nil, err
	}
	ip := IPv4Packet{TOS: 0, ID: id, FlagsFragment: IPv4FlagDF, TTL: ttl, Protocol: ProtoUDP, Src: srcIP, Dst: dstIP, Payload: udpBytes}
	ipBytes, err := ip.Marshal()
	if err != nil {
		return nil, err
	}
	return EthernetFrame{Dst: dstMAC, Src: srcMAC, VLAN: vlan, Payload: ipBytes}.Marshal(), nil
}
