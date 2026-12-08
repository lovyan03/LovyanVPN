// Package pkt は段階0の実測に要る最小限のフレーム組み立てと解釈 (Ethernet / ARP / IPv4 ICMP echo / UDP)。
package pkt

import (
	"bytes"
	"encoding/binary"
	"net"
)

const (
	EthHdrLen       = 14
	EtherTypeIPv4   = 0x0800
	EtherTypeARP    = 0x0806
	EtherTypeMarker = 0x88B5 // IEEE 802 Local Experimental Ethertype 1
)

var be = binary.BigEndian

func Dst(f []byte) []byte       { return f[0:6] }
func Src(f []byte) []byte       { return f[6:12] }
func EtherType(f []byte) uint16 { return be.Uint16(f[12:14]) }

func eth(dst, src net.HardwareAddr, etype uint16, payloadLen int) []byte {
	f := make([]byte, EthHdrLen+payloadLen)
	copy(f[0:6], dst)
	copy(f[6:12], src)
	be.PutUint16(f[12:14], etype)
	return f
}

// Checksum はインターネットチェックサム (RFC 1071)。
func Checksum(b []byte) uint16 {
	var sum uint32
	for ; len(b) >= 2; b = b[2:] {
		sum += uint32(b[0])<<8 | uint32(b[1])
	}
	if len(b) == 1 {
		sum += uint32(b[0]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// ParseARPRequest は IPv4 over Ethernet の ARP 要求を読む。
func ParseARPRequest(f []byte) (senderMAC net.HardwareAddr, senderIP, targetIP net.IP, ok bool) {
	if len(f) < EthHdrLen+28 || EtherType(f) != EtherTypeARP {
		return
	}
	a := f[EthHdrLen:]
	if be.Uint16(a[0:]) != 1 || be.Uint16(a[2:]) != EtherTypeIPv4 || a[4] != 6 || a[5] != 4 || be.Uint16(a[6:]) != 1 {
		return
	}
	return net.HardwareAddr(append([]byte(nil), a[8:14]...)),
		net.IP(append([]byte(nil), a[14:18]...)),
		net.IP(append([]byte(nil), a[24:28]...)), true
}

// BuildARPReply は「myIP は myMAC にある」という応答を toMAC/toIP 宛てに作る。
func BuildARPReply(myMAC net.HardwareAddr, myIP net.IP, toMAC net.HardwareAddr, toIP net.IP) []byte {
	f := eth(toMAC, myMAC, EtherTypeARP, 46) // 最小フレーム長 60 に合わせて詰める
	a := f[EthHdrLen:]
	be.PutUint16(a[0:], 1)
	be.PutUint16(a[2:], EtherTypeIPv4)
	a[4], a[5] = 6, 4
	be.PutUint16(a[6:], 2)
	copy(a[8:14], myMAC)
	copy(a[14:18], myIP.To4())
	copy(a[18:24], toMAC)
	copy(a[24:28], toIP.To4())
	return f
}

// ipv4 はフレームから IPv4 ヘッダとその先 (全長で切ったもの) を返す。断片は扱わない。
func ipv4(f []byte) (hdr, body []byte, ok bool) {
	if len(f) < EthHdrLen+20 || EtherType(f) != EtherTypeIPv4 {
		return
	}
	p := f[EthHdrLen:]
	ihl := int(p[0]&0x0f) * 4
	total := int(be.Uint16(p[2:]))
	if p[0]>>4 != 4 || ihl < 20 || total < ihl || total > len(p) {
		return
	}
	if be.Uint16(p[6:])&0x3fff != 0 { // MF または offset!=0
		return
	}
	return p[:ihl], p[ihl:total], true
}

// ICMPEchoReply は f が myIP 宛ての ICMP echo 要求なら、その応答フレームを作って返す。
func ICMPEchoReply(f []byte, myMAC net.HardwareAddr, myIP net.IP) ([]byte, bool) {
	hdr, body, ok := ipv4(f)
	if !ok || hdr[9] != 1 || !bytes.Equal(hdr[16:20], myIP.To4()) || len(body) < 8 || body[0] != 8 {
		return nil, false
	}
	r := eth(Src(f), myMAC, EtherTypeIPv4, len(hdr)+len(body))
	rh := r[EthHdrLen : EthHdrLen+len(hdr)]
	rb := r[EthHdrLen+len(hdr):]
	copy(rh, hdr)
	copy(rh[12:16], hdr[16:20])
	copy(rh[16:20], hdr[12:16])
	rh[8] = 64
	rh[10], rh[11] = 0, 0
	be.PutUint16(rh[10:], Checksum(rh))
	copy(rb, body)
	rb[0] = 0
	rb[2], rb[3] = 0, 0
	be.PutUint16(rb[2:], Checksum(rb))
	return r, true
}

// BuildUDP は IPv4/UDP のフレームを作る (UDP チェックサムは 0 = 無し)。
func BuildUDP(dstMAC, srcMAC net.HardwareAddr, srcIP, dstIP net.IP, sport, dport uint16, payload []byte) []byte {
	f := eth(dstMAC, srcMAC, EtherTypeIPv4, 20+8+len(payload))
	h := f[EthHdrLen : EthHdrLen+20]
	h[0] = 0x45
	be.PutUint16(h[2:], uint16(20+8+len(payload)))
	h[6] = 0x40 // DF
	h[8] = 64
	h[9] = 17
	copy(h[12:16], srcIP.To4())
	copy(h[16:20], dstIP.To4())
	be.PutUint16(h[10:], Checksum(h))
	u := f[EthHdrLen+20:]
	be.PutUint16(u[0:], sport)
	be.PutUint16(u[2:], dport)
	be.PutUint16(u[4:], uint16(8+len(payload)))
	copy(u[8:], payload)
	return f
}

// UDPInfo は IPv4/UDP フレームの宛先ポートとペイロード長を返す。
func UDPInfo(f []byte) (dport uint16, payloadLen int, ok bool) {
	hdr, body, ok := ipv4(f)
	if !ok || hdr[9] != 17 || len(body) < 8 {
		return 0, 0, false
	}
	return be.Uint16(body[2:]), len(body) - 8, true
}

// BuildMarker は L2 の素通しを確かめる印つきフレーム (実験用 EtherType)。dir は向きを表す 1 バイト。
func BuildMarker(dst, src net.HardwareAddr, dir byte, seq uint32) []byte {
	f := eth(dst, src, EtherTypeMarker, 46)
	p := f[EthHdrLen:]
	copy(p, "OVPN0")
	p[5] = dir
	be.PutUint32(p[6:], seq)
	return f
}

func ParseMarker(f []byte) (dir byte, seq uint32, ok bool) {
	if len(f) < EthHdrLen+10 || EtherType(f) != EtherTypeMarker || string(f[EthHdrLen:EthHdrLen+5]) != "OVPN0" {
		return 0, 0, false
	}
	return f[EthHdrLen+5], be.Uint32(f[EthHdrLen+6:]), true
}
