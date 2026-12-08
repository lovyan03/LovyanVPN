// Package perf は TCP の速度測定 (受け口と測る側)。段階0・段階1 の実測ツールが共用する。
package perf

import (
	"encoding/binary"
	"flag"
	"fmt"
	"io"
	"net"
	"strings"
	"time"
)

// Logf は記録の出し先。呼び出し側 (main) が差し替える。
var Logf = func(format string, args ...any) {}

// TCP の速度測定。経路は宛先アドレスで決まる (パイプ経由 / LAN 直 / ZeroTier 経由を同じ道具で比べる)。
//
// 手順: クライアントが [mode 1 バイト][秒数 u32] を送る。
//   'u' クライアント → サーバ。クライアントが秒数だけ送って書き込み側を閉じ、サーバが受けたバイト数 (u64) を返す。
//   'd' サーバ → クライアント。サーバが秒数だけ送って閉じる。

const MaxSecs = 60

// Timeline は転送の進み方を 1 秒刻みのバイト数で残す。
// 合計だけでは「全体に遅い」のか「ある区間だけ止まっていた」のかを区別できないため。
type Timeline struct {
	start   time.Time
	First   time.Duration // 最初の 1 バイトまでの時間 (まだなら負)
	Buckets []int64
}

func NewTimeline(start time.Time) *Timeline { return &Timeline{start: start, First: -1} }

func (t *Timeline) add(n int) {
	if n <= 0 {
		return
	}
	el := time.Since(t.start)
	if t.First < 0 {
		t.First = el
	}
	i := int(el / time.Second)
	if i > MaxSecs+20 {
		i = MaxSecs + 20
	}
	for len(t.Buckets) <= i {
		t.Buckets = append(t.Buckets, 0)
	}
	t.Buckets[i] += int64(n)
}

func (t *Timeline) String() string {
	parts := make([]string, len(t.Buckets))
	for i, b := range t.Buckets {
		parts[i] = fmt.Sprint(b)
	}
	return fmt.Sprintf("first_ms=%d per_sec=[%s]", t.First.Milliseconds(), strings.Join(parts, ","))
}

// tlConn は読み書きしたバイト数を Timeline に記録する。
type tlConn struct {
	net.Conn
	tl *Timeline
}

func (c tlConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.tl.add(n)
	return n, err
}

func (c tlConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	c.tl.add(n)
	return n, err
}

func Serve(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		accepted := time.Now()
		go func(c net.Conn) {
			defer c.Close()
			// accept と最初の read の時刻を残す: 接続がアプリへ渡るまでの待ち (ファイアウォールの判定待ち等) と、
			// 経路上の遅れを、クライアント側の connect 時刻との突き合わせで区別できるようにする。
			Logf("perf-server: accept from=%s local=%s", c.RemoteAddr(), c.LocalAddr())
			var hdr [5]byte
			// ヘッダ待ちは長めに取る: 短いと、接続がアプリへ渡るのが遅れた場合にサーバが先に閉じ、遅れの長さが測れなくなる。
			c.SetDeadline(time.Now().Add(MaxSecs * time.Second))
			if _, err := io.ReadFull(c, hdr[:]); err != nil {
				Logf("perf-server: header from=%s 失敗 wait_ms=%d: %v", c.RemoteAddr(), time.Since(accepted).Milliseconds(), err)
				return
			}
			secs := binary.BigEndian.Uint32(hdr[1:])
			Logf("perf-server: header from=%s mode=%c secs=%d wait_ms=%d", c.RemoteAddr(), hdr[0], secs, time.Since(accepted).Milliseconds())
			if secs == 0 || secs > MaxSecs {
				return
			}
			tl := NewTimeline(accepted)
			c.SetDeadline(time.Now().Add(time.Duration(secs+15) * time.Second))
			switch hdr[0] {
			case 'u':
				n, _ := io.Copy(io.Discard, tlConn{c, tl})
				var out [8]byte
				binary.BigEndian.PutUint64(out[:], uint64(n))
				c.Write(out[:])
				Logf("perf-server: up from=%s bytes=%d rx %s", c.RemoteAddr(), n, tl)
			case 'd':
				n := send(tlConn{c, tl}, time.Duration(secs)*time.Second)
				Logf("perf-server: down to=%s bytes=%d tx %s", c.RemoteAddr(), n, tl)
			}
		}(c)
	}
}

func send(c net.Conn, d time.Duration) int64 {
	buf := make([]byte, 64*1024)
	var total int64
	for end := time.Now().Add(d); time.Now().Before(end); {
		n, err := c.Write(buf)
		total += int64(n)
		if err != nil {
			break
		}
	}
	return total
}

// Run は 1 回測り、受け側が数えたバイト数と経過時間を返す。
func Run(target string, secs int, down bool) (int64, time.Duration, error) {
	n, el, _, err := RunTL(target, secs, down)
	return n, el, err
}

// RunTL は Run に加えて、クライアント側の進み方 (up なら書き込めた量、down なら受けた量) を返す。
func RunTL(target string, secs int, down bool) (int64, time.Duration, *Timeline, error) {
	dialStart := time.Now()
	raw, err := net.DialTimeout("tcp4", target, 5*time.Second)
	if err != nil {
		return 0, 0, nil, err
	}
	defer raw.Close()
	Logf("perf-client: connected target=%s connect_ms=%d", target, time.Since(dialStart).Milliseconds())
	n, el, tl, err := exchange(raw, secs, down)
	return n, el, tl, err
}

func exchange(raw net.Conn, secs int, down bool) (int64, time.Duration, *Timeline, error) {
	tl := NewTimeline(time.Now())
	n, el, err := exchangeTL(raw, tlConn{raw, tl}, secs, down)
	return n, el, tl, err
}

func exchangeTL(raw net.Conn, c net.Conn, secs int, down bool) (int64, time.Duration, error) {
	c.SetDeadline(time.Now().Add(time.Duration(secs+15) * time.Second))
	hdr := [5]byte{'u'}
	if down {
		hdr[0] = 'd'
	}
	binary.BigEndian.PutUint32(hdr[1:], uint32(secs))
	start := time.Now()
	if _, err := raw.Write(hdr[:]); err != nil {
		return 0, 0, err
	}
	if down {
		n, err := io.Copy(io.Discard, c)
		return n, time.Since(start), err
	}
	send(c, time.Duration(secs)*time.Second)
	if err := raw.(*net.TCPConn).CloseWrite(); err != nil {
		return 0, 0, err
	}
	var out [8]byte
	if _, err := io.ReadFull(raw, out[:]); err != nil {
		return 0, 0, fmt.Errorf("サーバの集計を受け取れない: %w", err)
	}
	return int64(binary.BigEndian.Uint64(out[:])), time.Since(start), nil
}

func CmdServer(args []string) int {
	fs := flag.NewFlagSet("perf-server", flag.ExitOnError)
	listen := fs.String("listen", ":47991", "待ち受けアドレス")
	fs.Parse(args)
	ln, err := net.Listen("tcp4", *listen)
	if err != nil {
		Logf("perf-server: %v", err)
		return 1
	}
	Logf("perf-server: listen %s", ln.Addr())
	Serve(ln)
	return 0
}

func CmdClient(args []string) int {
	fs := flag.NewFlagSet("perf-client", flag.ExitOnError)
	target := fs.String("connect", "", "接続先 host:port")
	secs := fs.Int("secs", 8, "測定秒数")
	down := fs.Bool("down", false, "サーバ → クライアント向きを測る")
	label := fs.String("label", "", "結果行に付ける経路名")
	fs.Parse(args)
	if *secs < 1 || *secs > MaxSecs {
		Logf("perf-client: -secs は 1..%d", MaxSecs)
		return 2
	}
	dir := "up"
	if *down {
		dir = "down"
	}
	n, el, tl, err := RunTL(*target, *secs, *down)
	if err != nil {
		Logf("perf path=%s dir=%s target=%s 失敗: %v", *label, dir, *target, err)
		return 1
	}
	// per_sec は up なら「ソケットへ書き込めた量」、down なら「受け取った量」(1 秒刻み)。
	Logf("perf path=%s dir=%s target=%s bytes=%d secs=%.2f mbps=%.1f client %s", *label, dir, *target, n, el.Seconds(), float64(n)*8/el.Seconds()/1e6, tl)
	return 0
}
