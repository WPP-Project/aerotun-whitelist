package mobile

import (
	"encoding/binary"
)

// RejectIPv6Packet builds an immediate local rejection packet (TCP RST+ACK or
// ICMPv6 Destination Unreachable) for an outbound IPv6 packet captured from the
// Android TUN interface. This lets Android route ::/0 into TUN (preventing
// IPv6 leaks on dual-stack LTE) while making apps fall back to IPv4 in <1 ms
// instead of waiting for Happy Eyeballs timeouts.
func RejectIPv6Packet(packet []byte) []byte {
	if len(packet) < 40 || packet[0]>>4 != 6 {
		return nil
	}
	nextHdr := packet[6]
	// Never respond to ICMPv6 error messages (type < 128) or multicast destinations.
	if packet[24] == 0xff {
		return nil
	}

	if nextHdr == 6 {
		if len(packet) < 60 {
			return nil
		}
		flags := packet[53]
		if flags&0x04 != 0 { // already RST
			return nil
		}
		dataOff := int(packet[52]>>4) * 4
		if dataOff < 20 || 40+dataOff > len(packet) {
			return nil
		}
		out := make([]byte, 60)
		out[0] = 0x60
		binary.BigEndian.PutUint16(out[4:6], 20)
		out[6] = 6
		out[7] = 64
		copy(out[8:24], packet[24:40])
		copy(out[24:40], packet[8:24])
		copy(out[40:42], packet[42:44])
		copy(out[42:44], packet[40:42])

		inSeq := binary.BigEndian.Uint32(packet[44:48])
		inAck := binary.BigEndian.Uint32(packet[48:52])
		if flags&0x10 != 0 { // ACK set -> RST with seq=inAck
			binary.BigEndian.PutUint32(out[44:48], inAck)
			out[53] = 0x04
		} else {
			payloadLen := len(packet) - 40 - dataOff
			if payloadLen < 0 {
				payloadLen = 0
			}
			ack := inSeq + uint32(payloadLen)
			if flags&0x02 != 0 { // SYN
				ack++
			}
			if flags&0x01 != 0 { // FIN
				ack++
			}
			binary.BigEndian.PutUint32(out[48:52], ack)
			out[53] = 0x14 // RST | ACK
		}
		out[52] = 0x50 // 20-byte TCP header
		csum := ipv6TransportChecksum(out[8:24], out[24:40], 6, out[40:60])
		binary.BigEndian.PutUint16(out[56:58], csum)
		return out
	}

	if nextHdr == 58 {
		if len(packet) < 48 || packet[40] < 128 {
			return nil
		}
	}

	const maxQuote = 1280 - 40 - 8
	quoteLen := len(packet)
	if quoteLen > maxQuote {
		quoteLen = maxQuote
	}
	totalICMP := 8 + quoteLen
	out := make([]byte, 40+totalICMP)
	out[0] = 0x60
	binary.BigEndian.PutUint16(out[4:6], uint16(totalICMP))
	out[6] = 58
	out[7] = 64
	copy(out[8:24], packet[24:40])
	copy(out[24:40], packet[8:24])
	out[40] = 1 // Destination Unreachable
	if nextHdr == 17 {
		out[41] = 4 // Port Unreachable
	} else {
		out[41] = 1 // Communication administratively prohibited
	}
	copy(out[48:], packet[:quoteLen])
	csum := ipv6TransportChecksum(out[8:24], out[24:40], 58, out[40:])
	binary.BigEndian.PutUint16(out[42:44], csum)
	return out
}

func ipv6TransportChecksum(src, dst []byte, nextHdr byte, payload []byte) uint16 {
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
