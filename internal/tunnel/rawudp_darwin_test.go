//go:build cgo

package tunnel

import (
	"context"

	"errors"
	"net"
	"net/netip"
	"os"
	"sync"
	"testing"
	"time"
)

func listenRawLocal(t *testing.T) *rawUDPConn {
	t.Helper()
	c, err := ListenBlockingUDP(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestRawUDPTimeoutAndDatagram(t *testing.T) {
	r := listenRawLocal(t)
	a := listenRawLocal(t)
	b := listenRawLocal(t)
	buf := make([]byte, 8)
	wait := 350 * time.Millisecond
	start := time.Now()
	r.SetReadDeadline(start.Add(wait))
	if _, _, err := r.ReadFromUDPAddrPort(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("timeout returned %v", err)
	}
	if elapsed := time.Since(start); elapsed < wait || elapsed > wait+500*time.Millisecond {
		t.Fatalf("deadline elapsed %s, want approximately %s", elapsed, wait)
	}
	for _, sender := range []*rawUDPConn{a, b} {
		if _, err := sender.WriteToUDPAddrPort([]byte("too long payload"), r.local); err != nil {
			t.Fatal(err)
		}
		if _, _, err := r.ReadFromUDPAddrPort(buf); !errors.Is(err, os.ErrDeadlineExceeded) {
			t.Fatalf("expired deadline accepted queued packet: %v", err)
		}
		r.SetReadDeadline(time.Time{})
		n, from, err := r.ReadFromUDPAddrPort(buf)
		if err != nil || n != len(buf) || from != sender.local || string(buf) != "too long" {
			t.Fatalf("read n=%d from=%s payload=%q err=%v", n, from, buf, err)
		}
		if _, err := r.WriteToUDPAddrPort(nil, from); err != nil {
			t.Fatal(err)
		}
		sender.SetReadDeadline(time.Now().Add(time.Second))
		if n, from, err = sender.ReadFromUDPAddrPort(buf); err != nil || n != 0 || from != r.local {
			t.Fatalf("reply n=%d from=%s err=%v", n, from, err)
		}
		r.SetReadDeadline(time.Now().Add(-time.Second))
	}
}

func TestRawUDPReadsAndWritesWithoutAllocations(t *testing.T) {
	a := listenRawLocal(t)
	b := listenRawLocal(t)
	payload := []byte{1, 2, 3}
	var buf [3]byte
	b.SetReadDeadline(time.Now().Add(3 * time.Second))
	allocs := testing.AllocsPerRun(100, func() {
		if _, err := a.WriteToUDPAddrPort(payload, b.local); err != nil {
			t.Fatal(err)
		}
		if n, from, err := b.ReadFromUDPAddrPort(buf[:]); err != nil || n != 3 || from != a.local {
			t.Fatalf("read n=%d from=%s err=%v", n, from, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("send/receive allocations = %f", allocs)
	}
}

func TestRawUDPCloseDuringRead(t *testing.T) {
	c := listenRawLocal(t)
	result := make(chan error, 1)
	go func() {
		var buf [8]byte
		_, _, err := c.ReadFromUDPAddrPort(buf[:])
		result <- err
	}()
	time.Sleep(20 * time.Millisecond)
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("read after close returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("read did not return after close")
	}
	if _, err := c.WriteToUDPAddrPort(nil, netip.MustParseAddrPort("127.0.0.1:9")); !errors.Is(err, net.ErrClosed) {
		t.Fatalf("write after close returned %v", err)
	}
}

func TestRawUDPProbeAndAuthenticatedRoaming(t *testing.T) {
	w := newWorld(t)
	socket := listenRawLocal(t)
	frames := &fakeLink{}
	responder, err := New(w.responder(), socket, frames, frames)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		responder.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Error("blocking receiver did not stop")
		}
	})

	endpoints := []netip.AddrPort{socket.local}
	ok, peer, err := Probe(w.initiator(endpoints...), listenRawLocal(t), endpoints, 1, 350*time.Millisecond)
	if err != nil || !ok || peer != socket.local {
		t.Fatalf("probe ok=%t peer=%s err=%v", ok, peer, err)
	}
	i := startNode(t, w.initiator(endpoints...), listen(t))
	waitFor(t, "handshake", 2*time.Second, func() bool {
		return i.e.Established() && responder.Established()
	})
	moved := listen(t)
	i.tap.p.Store(moved)
	i.link.emit(frameFrom(macI, 100, 1))
	waitFor(t, "authenticated source updated", 2*time.Second, func() bool {
		return responder.Peer() == addrOf(moved) && frames.received() == 1
	})
	frames.emit(frameFrom(macR, 100, 2))
	waitFor(t, "reply on the original responder port", 2*time.Second, func() bool {
		return i.link.received() == 1
	})
	if responder.St.Roam.Load() != 1 || i.e.St.HsOK.Load() != 1 {
		t.Fatalf("unexpected roam or handshake count: %s / %s", responder.St.Line(), i.e.St.Line())
	}
}

func listenRawAny(t *testing.T) *rawUDPConn {
	t.Helper()
	c, err := ListenBlockingUDP(&net.UDPAddr{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestRawUDPConnectDisconnectAndDefaultTimeout(t *testing.T) {
	a := listenRawAny(t)
	b := listenRawLocal(t)
	c := listenRawLocal(t)
	aLoopback := netip.AddrPortFrom(netip.AddrFrom4([4]byte{127, 0, 0, 1}), a.local.Port())
	var buf [8]byte

	// ReadUDPWithDefaultTimeout returns os.ErrDeadlineExceeded when idle.
	if _, _, err := a.ReadUDPWithDefaultTimeout(buf[:]); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("idle default-timeout read = %v, want ErrDeadlineExceeded", err)
	}

	// ConnectPeer enables connected send() with zero allocations on wildcard-bound sockets.
	if err := a.ConnectPeer(b.local); err != nil {
		t.Fatalf("ConnectPeer: %v", err)
	}
	payload := []byte{1, 2, 3, 4}
	allocs := testing.AllocsPerRun(50, func() {
		if _, err := a.WriteToUDPAddrPort(payload, b.local); err != nil {
			t.Fatal(err)
		}
		if n, from, err := b.ReadUDPWithDefaultTimeout(buf[:]); err != nil || n != 4 || from.Port() != a.local.Port() {
			t.Fatalf("read n=%d from=%s err=%v", n, from, err)
		}
	})
	if allocs != 0 {
		t.Fatalf("connected send/default-timeout read allocations = %f", allocs)
	}

	// DisconnectPeer must not block on a concurrent 200ms blocking receive.
	rxDone := make(chan struct{})
	go func() {
		defer close(rxDone)
		var rxBuf [8]byte
		_, _, _ = a.ReadUDPWithDefaultTimeout(rxBuf[:])
	}()
	time.Sleep(20 * time.Millisecond)
	t0 := time.Now()
	a.DisconnectPeer()
	if dt := time.Since(t0); dt > 50*time.Millisecond {
		t.Fatalf("DisconnectPeer blocked on rx: %v", dt)
	}
	<-rxDone

	// After DisconnectPeer, a can both send to and receive from a different peer c.
	if _, err := a.WriteToUDPAddrPort(payload, c.local); err != nil {
		t.Fatalf("send to c after DisconnectPeer: %v", err)
	}
	if n, from, err := c.ReadUDPWithDefaultTimeout(buf[:]); err != nil || n != 4 || from.Port() != a.local.Port() {
		t.Fatalf("c read after DisconnectPeer n=%d from=%s err=%v", n, from, err)
	}
	if _, err := c.WriteToUDPAddrPort(payload, aLoopback); err != nil {
		t.Fatal(err)
	}
	if n, from, err := a.ReadUDPWithDefaultTimeout(buf[:]); err != nil || n != 4 || from != c.local {
		t.Fatalf("a read from c after DisconnectPeer n=%d from=%s err=%v", n, from, err)
	}

	// Specific-IP-bound sockets must ignore ConnectPeer so inp_laddr stays bound.
	if err := b.ConnectPeer(c.local); err != nil {
		t.Fatalf("specific-IP ConnectPeer: %v", err)
	}
	if b.connected.IsValid() {
		t.Fatal("specific-IP socket unexpectedly marked connected")
	}
}

func TestRawUDPInitiatorFailoverToSecondEndpoint(t *testing.T) {
	w := newWorld(t)
	rA := listenRawLocal(t)
	rB := listenRawLocal(t)
	ic := listenRawAny(t)

	linkA, linkB, linkI := &fakeLink{}, &fakeLink{}, &fakeLink{}
	respA, err := New(w.responder(), rA, linkA, linkA)
	if err != nil {
		t.Fatal(err)
	}
	respB, err := New(w.responder(), rB, linkB, linkB)
	if err != nil {
		t.Fatal(err)
	}
	var epsMu sync.Mutex
	curEps := []netip.AddrPort{rA.local}
	cfgI := w.initiator(rA.local)
	cfgI.Endpoints = func() []netip.AddrPort {
		epsMu.Lock()
		defer epsMu.Unlock()
		return append([]netip.AddrPort(nil), curEps...)
	}
	cfgI.DeadAfter = 300 * time.Millisecond
	cfgI.HSRetry = 80 * time.Millisecond
	cfgI.Tick = 30 * time.Millisecond
	initE, err := New(cfgI, ic, linkI, linkI)
	if err != nil {
		t.Fatal(err)
	}

	ctxA, cancelA := context.WithCancel(context.Background())
	doneA := make(chan struct{})
	go func() { defer close(doneA); respA.Run(ctxA) }()
	ctx, cancel := context.WithCancel(context.Background())
	doneB, doneI := make(chan struct{}), make(chan struct{})
	go func() { defer close(doneB); respB.Run(ctx) }()
	go func() { defer close(doneI); initE.Run(ctx) }()
	t.Cleanup(func() { cancelA(); cancel(); <-doneA; <-doneB; <-doneI })

	waitFor(t, "initial establish on A", 3*time.Second, func() bool {
		return initE.Established() && respA.Established() && initE.Peer() == rA.local
	})

	// Stop A and switch candidates to [A, B]; initiator must disconnect from A and establish on B.
	cancelA()
	<-doneA
	epsMu.Lock()
	curEps = []netip.AddrPort{rA.local, rB.local}
	epsMu.Unlock()
	// Trigger traffic so DeadAfter detects loss and starts failover handshake.
	linkI.emit(frameFrom(macI, 100, 1))
	waitFor(t, "failover establish on B", 4*time.Second, func() bool {
		return respB.Established() && initE.Peer() == rB.local
	})
	linkI.emit(frameFrom(macI, 100, 2))
	linkB.emit(frameFrom(macR, 100, 3))
	waitFor(t, "bidirectional delivery on B", 3*time.Second, func() bool {
		return linkB.received() >= 1 && linkI.received() >= 1
	})
}
