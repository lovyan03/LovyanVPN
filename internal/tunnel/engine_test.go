package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flynn/noise"
)

// fakeLink は feth + BPF の代役。emit したフレームが「搬送側で読めた」ことになり、WriteFrame されたものが in にたまる。
type fakeLink struct {
	mu  sync.Mutex
	out [][]byte
	in  [][]byte
}

func (f *fakeLink) ReadFrames(fn func([]byte)) (int, error) {
	f.mu.Lock()
	q := f.out
	f.out = nil
	f.mu.Unlock()
	if len(q) == 0 {
		time.Sleep(2 * time.Millisecond)
	}
	for _, fr := range q {
		fn(fr)
	}
	return len(q), nil
}

func (f *fakeLink) WriteFrame(b []byte) error {
	f.mu.Lock()
	f.in = append(f.in, append([]byte(nil), b...))
	f.mu.Unlock()
	return nil
}

func (f *fakeLink) emit(b []byte) {
	f.mu.Lock()
	f.out = append(f.out, b)
	f.mu.Unlock()
}

func (f *fakeLink) received() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.in)
}

func (f *fakeLink) frames() [][]byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([][]byte(nil), f.in...)
}

// tapConn は送ったデータグラムを記録し、送信に使うソケットを途中で差し替えられる (アドレスが変わる状況の再現)。
type tapConn struct {
	p    atomic.Pointer[net.UDPConn]
	mu   sync.Mutex
	sent [][]byte
}

func newTap(c *net.UDPConn) *tapConn {
	t := &tapConn{}
	t.p.Store(c)
	return t
}

func (c *tapConn) ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error) {
	return c.p.Load().ReadFromUDPAddrPort(b)
}

func (c *tapConn) WriteToUDPAddrPort(b []byte, a netip.AddrPort) (int, error) {
	c.mu.Lock()
	c.sent = append(c.sent, append([]byte(nil), b...))
	c.mu.Unlock()
	return c.p.Load().WriteToUDPAddrPort(b, a)
}

func (c *tapConn) SetReadDeadline(t time.Time) error { return c.p.Load().SetReadDeadline(t) }

func (c *tapConn) datagrams() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]byte(nil), c.sent...)
}

func listen(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func addrOf(c *net.UDPConn) netip.AddrPort {
	return c.LocalAddr().(*net.UDPAddr).AddrPort()
}

func keypair(t testing.TB) noise.DHKey {
	t.Helper()
	k, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	return k
}

func randKey(t testing.TB) []byte {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return b
}

var (
	macI = net.HardwareAddr{2, 0x6f, 0x76, 1, 0, 0x0a}
	macR = net.HardwareAddr{2, 0x6f, 0x76, 1, 0, 0x0b}
)

func frameFrom(src net.HardwareAddr, n int, tag byte) []byte {
	f := make([]byte, n)
	for i := 0; i < 6; i++ {
		f[i] = 0xff
	}
	copy(f[6:12], src)
	f[12], f[13] = 0x08, 0x00
	for i := 14; i < n; i++ {
		f[i] = tag
	}
	return f
}

type node struct {
	e      *Engine
	link   *fakeLink
	tap    *tapConn
	cancel context.CancelFunc
	done   chan struct{}
}

func (n *node) stop() {
	n.cancel()
	<-n.done
}

func startNode(t *testing.T, cfg Config, c *net.UDPConn) *node {
	t.Helper()
	return startNodeWith(t, cfg, c, nil)
}

// startNodeWith は、動かし始める前に prep で Engine に手を入れられる startNode (壁時計の差し替え用)。
func startNodeWith(t *testing.T, cfg Config, c *net.UDPConn, prep func(*Engine)) *node {
	t.Helper()
	n := &node{link: &fakeLink{}, tap: newTap(c), done: make(chan struct{})}
	e, err := New(cfg, n.tap, n.link, n.link)
	if err != nil {
		t.Fatal(err)
	}
	if prep != nil {
		prep(e)
	}
	n.e = e
	ctx, cancel := context.WithCancel(context.Background())
	n.cancel = cancel
	go func() { e.Run(ctx); close(n.done) }()
	t.Cleanup(n.stop)
	return n
}

// world は 1 組の鍵と、短い時間設定。
type world struct {
	ki, kr noise.DHKey
	psk    []byte
}

func newWorld(t testing.TB) *world {
	return &world{ki: keypair(t), kr: keypair(t), psk: randKey(t)}
}

var testLogf func(string, ...any)

func fast(c Config) Config {
	if testLogf != nil {
		role := "R"
		if c.Initiator {
			role = "I"
		}
		c.Logf = func(f string, a ...any) { testLogf(role+" "+f, a...) }
	}
	c.Tick = 5 * time.Millisecond
	c.HSRetry = 60 * time.Millisecond
	if c.Keepalive == 0 {
		c.Keepalive = 150 * time.Millisecond
	}
	if c.DeadAfter == 0 {
		c.DeadAfter = 300 * time.Millisecond
	}
	c.AckDelay = 50 * time.Millisecond
	return c
}

func (w *world) responder() Config {
	return fast(Config{Static: w.kr, PeerStatic: w.ki.Public, PSK: w.psk, MaxFrame: 1414, HostMAC: macR})
}

func (w *world) initiator(to ...netip.AddrPort) Config {
	return fast(Config{Initiator: true, Static: w.ki, PeerStatic: w.kr.Public, PSK: w.psk, MaxFrame: 1414, HostMAC: macI,
		Endpoints: func() []netip.AddrPort { return to }})
}

func waitFor(t *testing.T, what string, d time.Duration, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(3 * time.Millisecond)
	}
	t.Fatalf("時間切れ: %s", what)
}

func pair(t *testing.T) (*world, *node, *node) {
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	r := startNode(t, w.responder(), rc)
	i := startNode(t, w.initiator(addrOf(rc)), ic)
	waitFor(t, "ハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	return w, r, i
}

func TestTunnelCarriesFramesBothWays(t *testing.T) {
	_, r, i := pair(t)
	secret := bytes.Repeat([]byte("PLAINTEXT-MARKER"), 8)
	for k := 0; k < 50; k++ {
		f := frameFrom(macI, 1414, byte(k))
		copy(f[14:], secret)
		i.link.emit(f)
		r.link.emit(frameFrom(macR, 60, byte(k)))
	}
	i.link.emit(frameFrom(macI, 14, 0)) // 最小 (ヘッダだけ)
	waitFor(t, "双方向 50 個ずつ", 3*time.Second, func() bool { return r.link.received() == 51 && i.link.received() == 50 })
	got := r.link.frames()
	if len(got[0]) != 1414 || !bytes.Equal(got[0][14:14+len(secret)], secret) || len(got[50]) != 14 {
		t.Fatal("フレームの中身・長さが保たれていない")
	}
	if len(i.link.frames()[0]) != 60 {
		t.Fatal("長さが保たれていない")
	}
	// 線の上に平文が出ていないこと: MAC も中身の目印も、送ったデータグラムのどこにも現れない。
	for _, n := range []*node{i, r} {
		for _, d := range n.tap.datagrams() {
			if bytes.Contains(d, secret[:16]) || bytes.Contains(d, macI) || bytes.Contains(d, macR) {
				t.Fatalf("データグラムに平文が見える (len=%d)", len(d))
			}
			if d[0] == typeData && len(d) > dataHdrLen+tagLen && len(d) != 1414+Overhead && len(d) != 60+Overhead && len(d) != 14+Overhead {
				t.Fatalf("想定外の長さ %d", len(d))
			}
		}
	}
	if r.e.St.DropAuth.Load()+r.e.St.DropReplay.Load()+i.e.St.DropAuth.Load()+i.e.St.DropReplay.Load() != 0 {
		t.Fatalf("正常系で捨てている\nI: %s\nR: %s", i.e.St.Line(), r.e.St.Line())
	}
}

func TestLoopGuards(t *testing.T) {
	_, r, i := pair(t)
	i.link.emit(frameFrom(macR, 60, 1)) // 自分のホスト側でない送信元 = 読み戻し相当。送らない
	waitFor(t, "drop_src", time.Second, func() bool { return i.e.St.DropSrc.Load() == 1 })
	// 相手が自分の MAC を名乗るフレームを (正しい鍵で) 送ってきても入れない
	buf := make([]byte, dataHdrLen+1414+tagLen)
	i.e.send(buf, frameFrom(macR, 60, 2))
	waitFor(t, "drop_refl", time.Second, func() bool { return r.e.St.DropRefl.Load() == 1 })
	if r.link.received() != 0 {
		t.Fatal("注入された")
	}
}

// 鍵の無い相手・鍵の食い違う相手はハンドシェイクが成立せず、何も入れられない。
func TestRejectsPeersWithoutTheRightKeys(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(w *world, c *Config)
		rejKey bool // true: responder が「登録していない公開鍵」で拒否する。false: 開始メッセージの検証値で (DH の計算の前に) 拒否する
	}{
		{"別の静的鍵 (responder の公開鍵と PSK は正しい)", func(w *world, c *Config) { c.Static = keypair(t) }, true},
		{"別の静的鍵と別の PSK", func(w *world, c *Config) { c.Static = keypair(t); c.PSK = randKey(t) }, false},
		{"静的鍵は正しいが PSK が違う", func(w *world, c *Config) { c.PSK = randKey(t) }, false},
		{"responder の公開鍵を知らない", func(w *world, c *Config) { c.PeerStatic = keypair(t).Public }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			rc, ic := listen(t), listen(t)
			r := startNode(t, w.responder(), rc)
			cfg := w.initiator(addrOf(rc))
			tc.mutate(w, &cfg)
			i := startNode(t, cfg, ic)
			waitFor(t, "開始メッセージが 3 回届く", 3*time.Second, func() bool { return r.e.St.HsInitRx.Load() >= 3 })
			i.link.emit(frameFrom(macI, 100, 1))
			time.Sleep(100 * time.Millisecond)
			if i.e.Established() || r.e.Established() {
				t.Fatalf("成立してしまった\nI: %s\nR: %s", i.e.St.Line(), r.e.St.Line())
			}
			if r.link.received() != 0 || r.e.St.Inj.Load() != 0 || r.e.Peer().IsValid() {
				t.Fatalf("鍵の無い相手のフレーム・アドレスを受け入れた: %s", r.e.St.Line())
			}
			if tc.rejKey && (r.e.St.HsRejectKey.Load() < 3 || r.e.St.HsRespTx.Load() != 0) {
				t.Fatalf("公開鍵による拒否になっていない: %s", r.e.St.Line())
			}
			if !tc.rejKey && (r.e.St.HsRejectMAC.Load() < 3 || r.e.St.HsRespTx.Load() != 0) {
				t.Fatalf("検証値による拒否になっていない (応答を返した): %s", r.e.St.Line())
			}
			// 鍵の無い相手のあとでも、正しい相手は普通に入れる
			good := startNode(t, w.initiator(addrOf(rc)), listen(t))
			waitFor(t, "正しい相手のハンドシェイク", 2*time.Second, func() bool { return good.e.Established() && r.e.Established() })
		})
	}
}

// 認証を通る前の境界: 長さの上限・種別・予約を検査し、上限超えは注入の前に落とす。
func TestPreAuthBoundsAndTypes(t *testing.T) {
	_, r, i := pair(t)
	rogue := listen(t)
	to := r.tap.p.Load().LocalAddr().(*net.UDPAddr)
	limit := maxDatagram(1414) // 1446

	// 正規のデータグラムを 1 個拾って、索引などが本物の入力を作る
	i.link.emit(frameFrom(macI, 1414, 7))
	waitFor(t, "1 個届く", time.Second, func() bool { return r.link.received() == 1 })
	var real []byte
	for _, d := range i.tap.datagrams() {
		if d[0] == typeData && len(d) == limit {
			real = d
		}
	}
	if real == nil {
		t.Fatal("上限ちょうどのデータグラムが無い")
	}
	base := &r.e.St
	type want struct{ len, typ uint64 }
	check := func(name string, d []byte, w want) {
		t.Helper()
		l0, t0 := base.DropLen.Load(), base.DropType.Load()
		rogue.WriteToUDP(d, to)
		waitFor(t, name, time.Second, func() bool {
			return base.DropLen.Load() == l0+w.len && base.DropType.Load() == t0+w.typ
		})
	}
	over := append(append([]byte(nil), real...), 0) // 上限 + 1
	check("上限 + 1 バイト", over, want{len: 1})
	big := make([]byte, 9000) // ループバックで送れる範囲の大きなデータグラム
	copy(big, real[:dataHdrLen])
	check("9000 バイト", big, want{len: 1})
	check("短すぎる", real[:dataHdrLen+tagLen-1], want{len: 1})
	check("空", []byte{}, want{len: 1})
	bad := append([]byte(nil), real...)
	bad[0] = 9
	check("知らない種別", bad, want{typ: 1})
	bad = append([]byte(nil), real...)
	bad[2] = 1
	check("予約が 0 でない", bad, want{typ: 1})
	initShort := make([]byte, initLen-1)
	initShort[0] = typeInit
	check("長さの合わない開始メッセージ", initShort, want{len: 1})
	resp := make([]byte, respLen)
	resp[0] = typeResp
	check("responder 宛ての応答メッセージ", resp, want{typ: 1})

	// 上限ちょうど・本物の索引でも、鍵が無ければ認証で落ちる
	forged := append([]byte(nil), real...)
	be.PutUint64(forged[8:], 1<<20)
	forged[len(forged)-1] ^= 1
	rogue.WriteToUDP(forged, to)
	waitFor(t, "認証失敗", time.Second, func() bool { return base.DropAuth.Load() == 1 })

	// 相手の MaxFrame が大きい設定違い: 認証を通る相手からでも、上限超えは復号の前に落ちる
	buf := make([]byte, dataHdrLen+2000+tagLen)
	i.e.send(buf, frameFrom(macI, 1415, 3))
	waitFor(t, "正規の相手の上限超え", time.Second, func() bool { return base.DropLen.Load() >= 5 })
	// 認証は通るが Ethernet フレームとして短すぎる中身
	i.e.send(buf, []byte{1, 2, 3})
	waitFor(t, "中身が短い", time.Second, func() bool { return base.DropPtLen.Load() == 1 })

	if r.link.received() != 1 {
		t.Fatalf("不正な入力が注入された: %d 個", r.link.received())
	}
	if p := r.e.Peer(); p != addrOf(i.tap.p.Load()) {
		t.Fatalf("認証を通っていない送信元へアドレスが動いた: %s", p)
	}
	// 窓も動いていない: この後の正規のフレームは届く
	i.link.emit(frameFrom(macI, 100, 8))
	waitFor(t, "その後の正規フレーム", time.Second, func() bool { return r.link.received() == 2 })
}

// 取り置いたパケットの流し直しは、データも開始メッセージも受け付けない。
func TestReplayIsRejected(t *testing.T) {
	_, r, i := pair(t)
	for k := 0; k < 10; k++ {
		i.link.emit(frameFrom(macI, 200, byte(k)))
	}
	waitFor(t, "10 個届く", time.Second, func() bool { return r.link.received() == 10 })
	rogue := listen(t)
	to := r.tap.p.Load().LocalAddr().(*net.UDPAddr)
	var nData, nInit int
	for _, d := range i.tap.datagrams() {
		switch {
		case d[0] == typeData && len(d) == 200+Overhead:
			nData++
			rogue.WriteToUDP(d, to)
		case d[0] == typeInit:
			nInit++
			rogue.WriteToUDP(d, to)
		}
	}
	if nData != 10 || nInit < 1 {
		t.Fatalf("記録が足りない data=%d init=%d", nData, nInit)
	}
	waitFor(t, "再生の拒否", time.Second, func() bool {
		return r.e.St.DropReplay.Load() == 10 && r.e.St.HsRejectReplay.Load() == uint64(nInit)
	})
	if r.link.received() != 10 {
		t.Fatalf("流し直しが注入された: %d", r.link.received())
	}
	if p := r.e.Peer(); p != addrOf(i.tap.p.Load()) {
		t.Fatalf("流し直しの送信元へアドレスが動いた: %s", p)
	}
	i.link.emit(frameFrom(macI, 200, 99))
	waitFor(t, "その後の正規フレーム", time.Second, func() bool { return r.link.received() == 11 })
}

// ローミング: initiator の送信元アドレスが変わっても、認証を通った時点で responder が追従する。
func TestResponderFollowsAuthenticatedSource(t *testing.T) {
	_, r, i := pair(t)
	old := addrOf(i.tap.p.Load())
	newConn := listen(t)
	i.tap.p.Store(newConn) // 回線切替・NAT の割り当て直しで送信元が変わった状況
	i.link.emit(frameFrom(macI, 100, 1))
	waitFor(t, "追従", 2*time.Second, func() bool { return r.e.Peer() == addrOf(newConn) })
	if r.e.Peer() == old || r.e.St.Roam.Load() != 1 {
		t.Fatalf("roam=%d peer=%s", r.e.St.Roam.Load(), r.e.Peer())
	}
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "新しいアドレスへ届く", 2*time.Second, func() bool { return i.link.received() == 1 })
	if i.e.St.HsOK.Load() != 1 {
		t.Fatalf("アドレスが変わっただけなのに再ハンドシェイクした: %s", i.e.St.Line())
	}
}

// responder のプロセスが再起動しても (鍵世代を全部失っても)、initiator を触らずに復帰する。
func TestRecoversWhenResponderRestarts(t *testing.T) {
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	raddr := rc.LocalAddr().(*net.UDPAddr)
	r := startNode(t, w.responder(), rc)
	i := startNode(t, w.initiator(addrOf(rc)), ic)
	waitFor(t, "ハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	r.stop()
	rc.Close()
	rc2, err := net.ListenUDP("udp4", raddr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { rc2.Close() })
	r2 := startNode(t, w.responder(), rc2)
	waitFor(t, "再ハンドシェイク", 5*time.Second, func() bool { return r2.e.Established() && i.e.St.HsOK.Load() >= 2 })
	i.link.emit(frameFrom(macI, 100, 1))
	r2.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "復帰後の双方向", 2*time.Second, func() bool { return r2.link.received() == 1 && i.link.received() == 1 })
}

// initiator のプロセスが再起動しても、responder を触らずに復帰する。
func TestRecoversWhenInitiatorRestarts(t *testing.T) {
	w, r, i := pair(t)
	i.stop()
	i2 := startNode(t, w.initiator(addrOf(r.tap.p.Load())), listen(t))
	waitFor(t, "再ハンドシェイク", 2*time.Second, func() bool { return i2.e.Established() && r.e.St.HsOK.Load() >= 2 })
	i2.link.emit(frameFrom(macI, 100, 1))
	waitFor(t, "initiator → responder", 2*time.Second, func() bool { return r.link.received() == 1 })
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "responder → initiator (新しいアドレスへ)", 2*time.Second, func() bool { return i2.link.received() == 1 })
}

// 無通信の間も生存確認で生きていて、そのあとすぐ運べる。応答が無ければ再ハンドシェイクしない (生存確認に返事が来ている)。
func TestIdleStaysAlive(t *testing.T) {
	_, r, i := pair(t)
	time.Sleep(900 * time.Millisecond) // 生存確認の間隔 (150ms) の 6 倍
	if i.e.St.KaTx.Load() < 4 || r.e.St.KaRx.Load() < 4 || i.e.St.KaRx.Load() < 4 {
		t.Fatalf("生存確認が往復していない\nI: %s\nR: %s", i.e.St.Line(), r.e.St.Line())
	}
	if i.e.St.HsOK.Load() != 1 {
		t.Fatalf("無通信の間に再ハンドシェイクした: %s", i.e.St.Line())
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "無通信のあとの双方向", time.Second, func() bool { return r.link.received() == 1 && i.link.received() == 1 })
}

// 片方向にだけ流れ続けても、responder が空のデータを返すので、initiator は「応答が途絶えた」と誤判定しない。
func TestOneWayTrafficDoesNotLookDead(t *testing.T) {
	testLogf = t.Logf
	defer func() { testLogf = nil }()
	_, r, i := pair(t)
	stop := time.Now().Add(900 * time.Millisecond)
	n := 0
	for time.Now().Before(stop) {
		i.link.emit(frameFrom(macI, 100, 1))
		n++
		time.Sleep(10 * time.Millisecond)
	}
	waitFor(t, "全部届く", time.Second, func() bool { return r.link.received() == n })
	if i.e.St.HsOK.Load() != 1 {
		t.Fatalf("片方向の通信中に再ハンドシェイクした: %s", i.e.St.Line())
	}
}

// 鍵の更新をまたいでもフレームを落とさない。
func TestRekeyKeepsTraffic(t *testing.T) {
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	rcfg, icfg := w.responder(), w.initiator(addrOf(rc))
	icfg.RekeyAfter, icfg.RejectAfter = 150*time.Millisecond, 2*time.Second
	rcfg.RekeyAfter, rcfg.RejectAfter = 150*time.Millisecond, 2*time.Second
	r := startNode(t, rcfg, rc)
	i := startNode(t, icfg, ic)
	waitFor(t, "ハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	n := 0
	for i.e.St.HsOK.Load() < 5 && n < 2000 {
		i.link.emit(frameFrom(macI, 300, byte(n)))
		r.link.emit(frameFrom(macR, 300, byte(n)))
		n++
		time.Sleep(2 * time.Millisecond)
	}
	if i.e.St.HsOK.Load() < 5 {
		t.Fatalf("鍵が更新されない: %s", i.e.St.Line())
	}
	waitFor(t, "全フレーム到達", 2*time.Second, func() bool { return r.link.received() == n && i.link.received() == n })
	if r.e.St.HsOK.Load() < 4 {
		t.Fatalf("responder が世代を切り替えていない: %s", r.e.St.Line())
	}
}

// 鍵は RejectAfter を過ぎたら使わない (ハンドシェイクが通らない状態が続けば、古い鍵で運び続けない)。
func TestExpiredKeyIsNotUsed(t *testing.T) {
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	rcfg, icfg := w.responder(), w.initiator(addrOf(rc))
	for _, c := range []*Config{&rcfg, &icfg} {
		c.RekeyAfter, c.RejectAfter = 10*time.Second, 300*time.Millisecond
		c.Keepalive, c.DeadAfter = 10*time.Second, 10*time.Second
	}
	r := startNode(t, rcfg, rc)
	i := startNode(t, icfg, ic)
	waitFor(t, "ハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	time.Sleep(400 * time.Millisecond)
	if i.e.Established() || r.e.Established() {
		t.Fatal("期限切れの鍵が有効のまま")
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "送らない", time.Second, func() bool { return i.e.St.TxNoSession.Load() == 1 && r.e.St.TxNoSession.Load() == 1 })
	if r.link.received()+i.link.received() != 0 {
		t.Fatal("期限切れの鍵で運んだ")
	}
}

// Probe: 正しい鍵なら成立し、別の鍵なら成立しない。成立しても稼働中のトンネルには影響しない。
func TestProbe(t *testing.T) {
	w, r, i := pair(t)
	eps := []netip.AddrPort{addrOf(r.tap.p.Load())}
	peerBefore := r.e.Peer()

	rogue := Config{Static: keypair(t), PeerStatic: w.kr.Public, PSK: randKey(t)}
	ok, _, err := Probe(rogue, listen(t), eps, 2, 150*time.Millisecond)
	if err != nil || ok {
		t.Fatalf("鍵の無い相手のハンドシェイクが成立した ok=%v err=%v", ok, err)
	}
	good := Config{Static: w.ki, PeerStatic: w.kr.Public, PSK: w.psk}
	ok, from, err := Probe(good, listen(t), eps, 2, 500*time.Millisecond)
	if err != nil || !ok || from != eps[0] {
		t.Fatalf("正しい鍵で成立しない ok=%v from=%s err=%v", ok, from, err)
	}
	if r.e.Peer() != peerBefore {
		t.Fatalf("Probe で相手アドレスが動いた: %s → %s", peerBefore, r.e.Peer())
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "Probe のあとも運べる", 2*time.Second, func() bool { return r.link.received() == 1 && i.link.received() == 1 })
}

func TestConfigValidation(t *testing.T) {
	w := newWorld(t)
	c := w.responder()
	c.PSK = nil
	if _, err := New(c, nil, nil, nil); err == nil {
		t.Fatal("PSK なしを通した (PSK は必須)")
	}
	c = w.responder()
	c.PeerStatic = c.PeerStatic[:31]
	if _, err := New(c, nil, nil, nil); err == nil {
		t.Fatal("短い公開鍵を通した")
	}
	c = w.initiator()
	c.Endpoints = nil
	if _, err := New(c, nil, nil, nil); err == nil {
		t.Fatal("宛先なしの initiator を通した")
	}
	pub, err := PublicFromPrivate(w.ki.Private)
	if err != nil || !bytes.Equal(pub, w.ki.Public) {
		t.Fatal("公開鍵の計算が合わない")
	}
}

// 暗号化と復号 1 往復の速さ (1,414 バイトのフレーム)。合格線 200 Mbps に対する余裕の目安。
func BenchmarkSealOpen1414(b *testing.B) {
	k, _ := GenerateKeypair()
	k2, _ := GenerateKeypair()
	psk := make([]byte, 32)
	ci := Config{Initiator: true, Static: k, PeerStatic: k2.Public, PSK: psk}
	cr := Config{Static: k2, PeerStatic: k.Public, PSK: psk}
	hi, _ := ci.handshake()
	hr, _ := cr.handshake()
	m1, _, _, _ := hi.WriteMessage(nil, make([]byte, initPayloadLen))
	if _, _, _, err := hr.ReadMessage(nil, m1); err != nil {
		b.Fatal(err)
	}
	m2, r1, _, _ := hr.WriteMessage(nil, nil)
	_, i1, _, err := hi.ReadMessage(nil, m2)
	if err != nil {
		b.Fatal(err)
	}
	send, recv := i1.Cipher(), r1.Cipher()
	frame := make([]byte, 1414)
	buf := make([]byte, dataHdrLen+1414+tagLen)
	pt := make([]byte, 0, 1414+tagLen)
	b.SetBytes(1414)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		hdr := buf[:dataHdrLen]
		be.PutUint64(hdr[8:], uint64(n))
		out := send.Encrypt(hdr, uint64(n), hdr, frame)
		if _, err := recv.Decrypt(pt[:0], uint64(n), out[:dataHdrLen], out[dataHdrLen:]); err != nil {
			b.Fatal(err)
		}
	}
}
