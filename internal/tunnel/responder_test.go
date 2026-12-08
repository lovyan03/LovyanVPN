package tunnel

import (
	"bytes"
	"context"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"lovyanvpn/internal/pkt"
)

func TestMultiResponder(t *testing.T) {
	local := netip.MustParsePrefix("10.99.1.1/24")
	ipA, ipB := netip.MustParseAddr("10.99.1.2"), netip.MustParseAddr("10.99.1.3")
	macB := net.HardwareAddr{2, 0x6f, 0x76, 1, 0, 0x0c}
	a, b := newWorld(t), newWorld(t)
	b.kr = a.kr
	rc := listen(t)
	link := &fakeLink{}
	engines, err := NewResponder([]ResponderPeer{
		{Config: a.responder(), IP: ipA, MAC: macI},
		{Config: b.responder(), IP: ipB, MAC: macB},
	}, local, rc, link, link)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { engines[0].Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	cfgA := a.initiator(addrOf(rc))
	cfgA.RekeyAfter = 700 * time.Millisecond
	cfgB := b.initiator(addrOf(rc))
	cfgB.HostMAC = macB
	iA := startNode(t, cfgA, listen(t))
	iB := startNode(t, cfgB, listen(t))
	waitFor(t, "two established peers", 5*time.Second, func() bool {
		return engines[0].Established() && engines[1].Established()
	})

	frame := func(srcMAC, dstMAC net.HardwareAddr, src, dst netip.Addr, id byte) []byte {
		return pkt.BuildUDP(dstMAC, srcMAC, src.AsSlice(), dst.AsSlice(), 47810, 47811, []byte{id})
	}
	fromA := frame(macI, macR, ipA, local.Addr(), 1)
	fromB := frame(macB, macR, ipB, local.Addr(), 2)
	toA := frame(macR, macI, local.Addr(), ipA, 3)
	toB := frame(macR, macB, local.Addr(), ipB, 4)
	contains := func(link *fakeLink, want []byte) bool {
		for _, f := range link.frames() {
			if bytes.Equal(f, want) {
				return true
			}
		}
		return false
	}
	iA.link.emit(fromA)
	iB.link.emit(fromB)
	link.emit(toB)
	link.emit(toA)
	waitFor(t, "per-peer bidirectional delivery", 4*time.Second, func() bool {
		return contains(link, fromA) && contains(link, fromB) &&
			contains(iA.link, toA) && contains(iB.link, toB)
	})

	// Authenticate a frame under A's valid session while claiming B's IP.
	iA.link.emit(frame(macI, macR, ipB, local.Addr(), 5))
	waitFor(t, "spoof rejected", 4*time.Second, func() bool {
		return engines[0].DropOverlay.Load() == 1
	})

	bPeer := engines[1].Peer()
	bGeneration := engines[1].St.HsOK.Load()
	aGeneration := engines[0].St.HsOK.Load()
	aNew := listen(t)
	iA.tap.p.Store(aNew)
	iA.link.emit(fromA)

	// An initiator with A's static identity and the wrong PSK must receive no response.
	rogueCfg := cfgA
	rogueCfg.PSK = randKey(t)
	rogue := startNode(t, rogueCfg, listen(t))
	waitFor(t, "A rekey and roam alongside invalid PSK", 5*time.Second, func() bool {
		return engines[0].Peer() == addrOf(aNew) && engines[0].St.HsOK.Load() > aGeneration &&
			rogue.e.St.HsInitTx.Load() > 1
	})
	toB2 := frame(macR, macB, local.Addr(), ipB, 6)
	link.emit(toB2)
	waitFor(t, "B delivers after A changes", 4*time.Second, func() bool { return contains(iB.link, toB2) })
	if !engines[1].Established() || engines[1].Peer() != bPeer || engines[1].St.HsOK.Load() != bGeneration {
		t.Fatal("A's roaming/rekey affected B")
	}
	if rogue.e.Established() || len(rogue.tap.datagrams()) == 0 {
		t.Fatal("wrong PSK was accepted or did not send")
	}
	if iA.link.received() != 1 || iB.link.received() != 2 || contains(link, frame(macI, macR, ipB, local.Addr(), 5)) {
		t.Fatal("a frame went to the wrong peer or a spoof reached the device")
	}
}

// TestMultiResponderAcknowledgesDroppedFrames isolates the delayed ACK from
// normal keepalives, which would otherwise conceal an unnecessary rekey.
func TestMultiResponderAcknowledgesDroppedFrames(t *testing.T) {
	local := netip.MustParsePrefix("10.99.1.1/24")
	ipA, ipB := netip.MustParseAddr("10.99.1.2"), netip.MustParseAddr("10.99.1.3")
	a, b := newWorld(t), newWorld(t)
	b.kr = a.kr
	rc := listen(t)
	link := &fakeLink{}
	cfgR := a.responder()
	cfgR.AckDelay = 100 * time.Millisecond
	engines, err := NewResponder([]ResponderPeer{
		{Config: cfgR, IP: ipA, MAC: macI},
		{Config: b.responder(), IP: ipB, MAC: net.HardwareAddr{2, 0x6f, 0x76, 1, 0, 0x0c}},
	}, local, rc, link, link)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { engines[0].Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	cfgI := a.initiator(addrOf(rc))
	cfgI.Keepalive = 15 * time.Second
	cfgI.DeadAfter = 600 * time.Millisecond
	ic := listen(t)
	initiator := startNode(t, cfgI, ic)
	responder := engines[0]
	waitFor(t, "initial authenticated keepalive", 5*time.Second, func() bool {
		return responder.Established() && initiator.e.St.KaRx.Load() > 0
	})

	ipv6 := frameFrom(macI, 60, 0)
	ipv6[12], ipv6[13] = 0x86, 0xdd
	ipv6[14] = 0x60

	arp := pkt.BuildARPReply(macI, net.IPv4zero, macR, local.Addr().AsSlice())
	arp[20], arp[21] = 0, 1 // ARP request with a zero sender IP.
	copy(arp[:6], []byte{255, 255, 255, 255, 255, 255})
	clear(arp[32:38])

	wrongSource := pkt.BuildUDP(macR, macI, ipB.AsSlice(), local.Addr().AsSlice(), 47810, 47811, nil)
	generation := initiator.e.St.HsOK.Load()
	for _, tc := range []struct {
		name  string
		frame []byte
	}{
		{"IPv6", ipv6},
		{"ARP probe", arp},
		{"wrong source IP", wrongSource},
	} {
		t.Run(tc.name, func(t *testing.T) {
			received := initiator.e.St.KaRx.Load()
			dropped := responder.DropOverlay.Load()
			sentAt := time.Now()
			initiator.link.emit(tc.frame)
			waitFor(t, "authenticated drop", 4*time.Second, func() bool {
				return responder.DropOverlay.Load() == dropped+1
			})
			waitFor(t, "delayed ACK", 4*time.Second, func() bool {
				return initiator.e.St.KaRx.Load() > received
			})
			if time.Since(sentAt) < cfgR.AckDelay {
				t.Fatal("ACK arrived before AckDelay")
			}
			time.Sleep(cfgI.DeadAfter + cfgI.Tick)
			if got := initiator.e.St.HsOK.Load(); got != generation || !initiator.e.Established() {
				t.Fatalf("session changed after a dropped frame: generation %d -> %d", generation, got)
			}
			if link.received() != 0 {
				t.Fatal("a rejected frame reached the device")
			}
		})
	}

	// A data header with a known session and unused counter is insufficient
	// to schedule an ACK: the payload must first pass AEAD verification.
	replyCount := responder.St.KaTx.Load()
	rejectCount := responder.St.DropAuth.Load()
	packet := make([]byte, dataHdrLen+tagLen+EthHdrLen)
	packet[0] = typeData
	be.PutUint32(packet[4:], responder.cur.Load().localIdx)
	be.PutUint64(packet[8:], maxCounter-1)
	if _, err := ic.WriteToUDPAddrPort(packet, addrOf(rc)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "authentication rejected", 4*time.Second, func() bool {
		return responder.St.DropAuth.Load() == rejectCount+1
	})
	time.Sleep(2 * cfgR.AckDelay)
	if responder.ackSince.Load() != 0 || responder.St.KaTx.Load() != replyCount {
		t.Fatal("unauthenticated packet scheduled an ACK")
	}
}

func TestMultiResponderUnmatchedInitCountedAndLogged(t *testing.T) {
	local := netip.MustParsePrefix("10.99.1.1/24")
	ipA, ipB := netip.MustParseAddr("10.99.1.2"), netip.MustParseAddr("10.99.1.3")
	macB := net.HardwareAddr{2, 0x6f, 0x76, 1, 0, 0x0c}
	a, b := newWorld(t), newWorld(t)
	b.kr = a.kr
	var rejectLogs atomic.Int64
	cfgA := a.responder()
	cfgA.Logf = func(format string, args ...any) {
		if strings.Contains(format, "どのピアにも一致しない開始メッセージ") {
			rejectLogs.Add(1)
		}
	}
	rc := listen(t)
	link := &fakeLink{}
	engines, err := NewResponder([]ResponderPeer{
		{Config: cfgA, IP: ipA, MAC: macI},
		{Config: b.responder(), IP: ipB, MAC: macB},
	}, local, rc, link, link)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { engines[0].Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	sender := listen(t)
	badInit := make([]byte, initLen)
	badInit[0] = typeInit
	for i := 0; i < 7; i++ {
		if _, err := sender.WriteToUDPAddrPort(badInit, addrOf(rc)); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "unmatched init packets counted", 3*time.Second, func() bool {
		return engines[0].St.HsRejectMAC.Load() == 7
	})
	if got := rejectLogs.Load(); got != 5 {
		t.Fatalf("reject log count = %d, want 5", got)
	}
	if engines[1].St.HsRejectMAC.Load() != 0 {
		t.Fatalf("engines[1].HsRejectMAC = %d, want 0", engines[1].St.HsRejectMAC.Load())
	}
	if engines[0].St.HsRespTx.Load() != 0 || engines[1].St.HsRespTx.Load() != 0 {
		t.Fatal("responder replied to unmatched init")
	}
}
