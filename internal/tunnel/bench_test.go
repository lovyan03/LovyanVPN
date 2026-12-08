//go:build darwin && cgo

package tunnel

import (
	"context"
	"net"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// benchLink は feth + BPF の代わりに一定サイズのフレームをバッチ供給し、
// 受信フレームを数えるだけの軽量リンク (ベンチマーク専用)。
type benchLink struct {
	frame     []byte
	batchSize int
	toSend    atomic.Int64
	received  atomic.Int64
	sendDone  chan struct{}
}

func (l *benchLink) ReadFrames(fn func([]byte)) (int, error) {
	rem := l.toSend.Load()
	if rem <= 0 {
		time.Sleep(time.Millisecond)
		return 0, nil
	}
	n := l.batchSize
	if int64(n) > rem {
		n = int(rem)
	}
	after := l.toSend.Add(-int64(n))
	for i := 0; i < n; i++ {
		fn(l.frame)
	}
	if after <= 0 {
		select {
		case l.sendDone <- struct{}{}:
		default:
		}
	}
	return n, nil
}

func (l *benchLink) WriteFrame(b []byte) error {
	l.received.Add(1)
	return nil
}

func rusageUS() (userUS, sysUS int64) {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return ru.Utime.Sec*1e6 + int64(ru.Utime.Usec), ru.Stime.Sec*1e6 + int64(ru.Stime.Usec)
}

// BenchmarkEngineBlockingLoopback は blocking UDP ソケット + Noise 暗号/復号を通した
// 1414B Ethernet フレーム (MTU 1400) の実スループットと CPU 時間 (user/sys) を計測する。
func BenchmarkEngineBlockingLoopback(b *testing.B) {
	for _, batch := range []int{1, 16} {
		name := "batch1"
		if batch == 16 {
			name = "batch16"
		}
		b.Run(name, func(b *testing.B) {
			w := newWorld(b)
			rc, err := ListenBlockingUDP(&net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				b.Fatal(err)
			}
			defer rc.Close()
			// initiator は本番と同じくワイルドカード bind (connect 高速送信パスを有効化)。
			ic, err := ListenBlockingUDP(&net.UDPAddr{})
			if err != nil {
				b.Fatal(err)
			}
			defer ic.Close()

			const frameLen = 1414 // Ethernet 14 + IPv4 MTU 1400
			frame := frameFrom(macI, frameLen, 0x42)

			txLink := &benchLink{frame: frame, batchSize: batch, sendDone: make(chan struct{}, 1)}
			rxLink := &benchLink{}

			rAddr := rc.LocalAddr().(*net.UDPAddr).AddrPort()
			cfgR := w.responder()
			cfgR.Logf = func(string, ...any) {}
			cfgI := w.initiator(rAddr)
			cfgI.Logf = func(string, ...any) {}

			re, err := New(cfgR, rc, rxLink, rxLink)
			if err != nil {
				b.Fatal(err)
			}
			ie, err := New(cfgI, ic, txLink, txLink)
			if err != nil {
				b.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			doneR, doneI := make(chan struct{}), make(chan struct{})
			go func() { re.Run(ctx); close(doneR) }()
			go func() { ie.Run(ctx); close(doneI) }()
			defer func() { cancel(); <-doneR; <-doneI }()

			deadline := time.Now().Add(5 * time.Second)
			for !ie.Established() || !re.Established() {
				if time.Now().After(deadline) {
					b.Fatal("handshake timeout")
				}
				time.Sleep(5 * time.Millisecond)
			}

			const framesPerOp = 10000
			totalFrames := int64(b.N) * framesPerOp
			rxLink.received.Store(0)

			u0, s0 := rusageUS()
			t0 := time.Now()
			b.ResetTimer()
			txLink.toSend.Store(totalFrames)
			<-txLink.sendDone
			// 残りのインフライト受信を待つ (全数到達か 100ms 無進捗で打ち切り)。
			lastRx := rxLink.received.Load()
			idleSince := time.Now()
			for lastRx < totalFrames {
				time.Sleep(2 * time.Millisecond)
				cur := rxLink.received.Load()
				if cur != lastRx {
					lastRx = cur
					idleSince = time.Now()
				} else if time.Since(idleSince) >= 100*time.Millisecond {
					break
				}
			}
			b.StopTimer()
			elapsed := time.Since(t0)
			u1, s1 := rusageUS()

			got := rxLink.received.Load()
			if got == 0 {
				b.Fatal("no frames received")
			}
			mbps := float64(got*frameLen*8) / elapsed.Seconds() / 1e6
			userPerFrame := float64(u1-u0) / float64(got)
			sysPerFrame := float64(s1-s0) / float64(got)
			b.ReportMetric(mbps, "Mbps")
			b.ReportMetric(userPerFrame+sysPerFrame, "cpu_us/frame")
			b.ReportMetric(userPerFrame, "user_us/frame")
			b.ReportMetric(sysPerFrame, "sys_us/frame")
			b.ReportMetric(float64(totalFrames-got), "drop")
		})
	}
}
