package mobile

import (
	"encoding/binary"
	"testing"
)

func ipv6Checksum(src, dst []byte, nextHdr byte, payload []byte) uint16 {
	var sum uint32
	for i := 0; i < 16; i += 2 {
		sum += uint32(binary.BigEndian.Uint16(src[i : i+2]))
		sum += uint32(binary.BigEndian.Uint16(dst[i : i+2]))
	}
	l := uint32(len(payload))
	sum += l >> 16
	sum += l & 0xffff
	sum += uint32(nextHdr)
	for i := 0; i+1 < len(payload); i += 2 {
		sum += uint32(binary.BigEndian.Uint16(payload[i : i+2]))
	}
	if len(payload)%2 == 1 {
		sum += uint32(payload[len(payload)-1]) << 8
	}
	for sum>>16 != 0 {
		sum = (sum & 0xffff) + (sum >> 16)
	}
	return ^uint16(sum)
}

func TestRejectIPv6PacketTCPRSTAndICMPv6(t *testing.T) {
	// IPv4 packet must return nil.
	v4 := make([]byte, 20)
	v4[0] = 0x45
	if got := RejectIPv6Packet(v4); got != nil {
		t.Fatalf("expected nil for IPv4, got %d bytes", len(got))
	}

	// IPv6 TCP SYN -> TCP RST+ACK
	tcpPkt := make([]byte, 60)
	tcpPkt[0] = 0x60
	binary.BigEndian.PutUint16(tcpPkt[4:6], 20) // payload len
	tcpPkt[6] = 6                               // next header TCP
	tcpPkt[7] = 64
	copy(tcpPkt[8:24], []byte{0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2})
	copy(tcpPkt[24:40], []byte{0x20, 0x01, 0x06, 0x7c, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1})
	binary.BigEndian.PutUint16(tcpPkt[40:42], 54321) // src port
	binary.BigEndian.PutUint16(tcpPkt[42:44], 443)   // dst port
	binary.BigEndian.PutUint32(tcpPkt[44:48], 1000)  // seq
	tcpPkt[52] = 0x50                                // data offset 5 (20 bytes)
	tcpPkt[53] = 0x02                                // SYN

	rst := RejectIPv6Packet(tcpPkt)
	if len(rst) != 60 {
		t.Fatalf("expected 60-byte IPv6 RST, got %d", len(rst))
	}
	if rst[0]>>4 != 6 || rst[6] != 6 {
		t.Fatalf("bad IPv6/TCP header: ver=%d next=%d", rst[0]>>4, rst[6])
	}
	if binary.BigEndian.Uint16(rst[40:42]) != 443 || binary.BigEndian.Uint16(rst[42:44]) != 54321 {
		t.Fatalf("ports not swapped")
	}
	if rst[53]&0x14 != 0x14 { // RST | ACK
		t.Fatalf("expected RST|ACK flags, got 0x%02x", rst[53])
	}
	if binary.BigEndian.Uint32(rst[48:52]) != 1001 {
		t.Fatalf("expected ack=1001, got %d", binary.BigEndian.Uint32(rst[48:52]))
	}
	if csum := ipv6Checksum(rst[8:24], rst[24:40], 6, rst[40:60]); csum != 0 {
		t.Fatalf("invalid TCPv6 checksum (residual 0x%04x)", csum)
	}

	// IPv6 UDP -> ICMPv6 Destination Unreachable (Type 1, Code 4 Port Unreachable)
	udpPkt := make([]byte, 48)
	udpPkt[0] = 0x60
	binary.BigEndian.PutUint16(udpPkt[4:6], 8)
	udpPkt[6] = 17
	udpPkt[7] = 64
	copy(udpPkt[8:24], []byte{0xfd, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2})
	copy(udpPkt[24:40], []byte{0x26, 0x06, 0x47, 0x00, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x11, 0x11})

	icmp := RejectIPv6Packet(udpPkt)
	if len(icmp) != 40+8+len(udpPkt) {
		t.Fatalf("unexpected ICMPv6 length: %d", len(icmp))
	}
	if icmp[6] != 58 || icmp[40] != 1 || icmp[41] != 4 {
		t.Fatalf("expected ICMPv6 type=1 code=4, got next=%d type=%d code=%d", icmp[6], icmp[40], icmp[41])
	}
	if csum := ipv6Checksum(icmp[8:24], icmp[24:40], 58, icmp[40:]); csum != 0 {
		t.Fatalf("invalid ICMPv6 checksum (residual 0x%04x)", csum)
	}
}
