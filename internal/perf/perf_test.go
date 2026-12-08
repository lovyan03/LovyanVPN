package perf

import (
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

func TestPerf(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go Serve(ln)
	for _, down := range []bool{false, true} {
		n, el, err := Run(ln.Addr().String(), 1, down)
		if err != nil || n < 1<<20 || el < 900*time.Millisecond || el > 5*time.Second {
			t.Fatalf("down=%v n=%d el=%v err=%v", down, n, el, err)
		}
	}
}

// 受け側アプリが読み始めるのが遅れると、送り側は「双方のソケットバッファ分」を書いた所で止まり、
// 読み始めた後に残りが流れる。経路に損失が無くても合計が極端に小さくなる形を、時系列で見分けられることを確かめる。
func TestPerfTimelineShowsReceiverStall(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	const hold = 2 * time.Second
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		time.Sleep(hold) // 読まない
		var hdr [5]byte
		io.ReadFull(c, hdr[:])
		n, _ := io.Copy(io.Discard, c)
		var out [8]byte
		binary.BigEndian.PutUint64(out[:], uint64(n))
		c.Write(out[:])
	}()
	n, el, tl, err := RunTL(ln.Addr().String(), 1, false)
	if err != nil {
		t.Fatal(err)
	}
	if el < hold {
		t.Fatalf("受け側が読むまで終わらないはず: el=%v", el)
	}
	// 1 秒目は書き込みが進まない (最初の 1 秒でバッファが埋まり、読み始めるまで止まる)
	if len(tl.Buckets) < 3 || tl.Buckets[1] != 0 {
		t.Fatalf("停滞が時系列に出ていない: n=%d %s", n, tl)
	}
	t.Logf("n=%d el=%v client %s", n, el, tl)
}
