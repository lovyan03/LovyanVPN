package pkt

import (
	"bytes"
	"net"
	"testing"
)

var (
	macA = net.HardwareAddr{2, 0x6f, 0x76, 1, 0, 1}
	macB = net.HardwareAddr{2, 0x6f, 0x76, 0xaa, 0, 2}
	ipA  = net.IPv4(10, 99, 0, 1)
	ipB  = net.IPv4(10, 99, 0, 2)
)

// macOS が実際に出す形の ARP 要求 (42 バイト)。
func arpRequest() []byte {
	f := eth(net.HardwareAddr{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, macA, EtherTypeARP, 28)
	a := f[EthHdrLen:]
	copy(a, []byte{0, 1, 8, 0, 6, 4, 0, 1})
	copy(a[8:], macA)
	copy(a[14:], ipA.To4())
	copy(a[24:], ipB.To4())
	return f
}

func TestARP(t *testing.T) {
	sm, sip, tip, ok := ParseARPRequest(arpRequest())
	if !ok || !bytes.Equal(sm, macA) || !sip.Equal(ipA) || !tip.Equal(ipB) {
		t.Fatalf("parse: %v %v %v %v", sm, sip, tip, ok)
	}
	r := BuildARPReply(macB, ipB, sm, sip)
	if len(r) != 60 || !bytes.Equal(Dst(r), macA) || !bytes.Equal(Src(r), macB) {
		t.Fatal("reply header")
	}
	a := r[EthHdrLen:]
	if a[7] != 2 || !bytes.Equal(a[8:14], macB) || !bytes.Equal(a[14:18], ipB.To4()) ||
		!bytes.Equal(a[18:24], macA) || !bytes.Equal(a[24:28], ipA.To4()) {
		t.Fatal("reply body")
	}
	if _, _, _, ok := ParseARPRequest(r); ok {
		t.Fatal("応答を要求と誤認した")
	}
}

func echoRequest(payload int) []byte {
	f := BuildUDP(macB, macA, ipA, ipB, 0, 0, make([]byte, payload)) // IPv4 ヘッダを借りて ICMP に書き換える
	h := f[EthHdrLen : EthHdrLen+20]
	h[9] = 1
	h[10], h[11] = 0, 0
	be.PutUint16(h[10:], Checksum(h))
	b := f[EthHdrLen+20:]
	b[0], b[1] = 8, 0
	be.PutUint16(b[4:], 0x1234)
	be.PutUint16(b[6:], 7)
	for i := 8; i < len(b); i++ {
		b[i] = byte(i)
	}
	b[2], b[3] = 0, 0
	be.PutUint16(b[2:], Checksum(b))
	return f
}

func TestICMPEchoReply(t *testing.T) {
	for _, n := range []int{0, 55, 56, 1371} {
		req := echoRequest(n)
		r, ok := ICMPEchoReply(req, macB, ipB)
		if !ok {
			t.Fatalf("n=%d: not recognized", n)
		}
		if !bytes.Equal(Dst(r), macA) || !bytes.Equal(Src(r), macB) {
			t.Fatal("mac")
		}
		h := r[EthHdrLen : EthHdrLen+20]
		b := r[EthHdrLen+20:]
		if Checksum(h) != 0 || Checksum(b) != 0 {
			t.Fatalf("n=%d: checksum ip=%x icmp=%x", n, Checksum(h), Checksum(b))
		}
		if !bytes.Equal(h[12:16], ipB.To4()) || !bytes.Equal(h[16:20], ipA.To4()) || b[0] != 0 {
			t.Fatal("addr/type")
		}
		if !bytes.Equal(b[4:], req[EthHdrLen+20+4:]) {
			t.Fatal("id/seq/payload が保たれていない")
		}
	}
	if _, ok := ICMPEchoReply(echoRequest(8), macB, ipA); ok {
		t.Fatal("他人宛てに応答した")
	}
	if _, ok := ICMPEchoReply(arpRequest(), macB, ipB); ok {
		t.Fatal("ARP に応答した")
	}
}

func TestUDP(t *testing.T) {
	f := BuildUDP(macA, macB, ipB, ipA, 40000, 47993, make([]byte, 1372))
	if len(f) != 14+1400 {
		t.Fatalf("len=%d", len(f))
	}
	if Checksum(f[EthHdrLen:EthHdrLen+20]) != 0 {
		t.Fatal("ip checksum")
	}
	dp, n, ok := UDPInfo(f)
	if !ok || dp != 47993 || n != 1372 {
		t.Fatalf("%d %d %v", dp, n, ok)
	}
	if _, _, ok := UDPInfo(f[:30]); ok {
		t.Fatal("短いフレームを通した")
	}
}

func TestMarker(t *testing.T) {
	f := BuildMarker(macA, macB, 'C', 99)
	d, s, ok := ParseMarker(f)
	if !ok || d != 'C' || s != 99 || len(f) != 60 {
		t.Fatal("marker")
	}
	if _, _, ok := ParseMarker(arpRequest()); ok {
		t.Fatal("ARP を印と誤認した")
	}
}
