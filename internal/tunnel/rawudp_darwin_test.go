//go:build cgo

package tunnel

import (
	"context"

	"errors"
	"net"
	"net/netip"
	"os"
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
