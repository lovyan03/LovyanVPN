package tunnel

import (
	"crypto/rand"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"lovyanvpn/internal/initts"
)

// 負荷のかかった状態での成立を、ループバックの代役で確かめる試験。
// 測った値 (遅延・欠落・復帰) は t.Logf に出す。回線や機体の飽和点を測るものではない (どちらも同じ機体の上で動く)。

// delayRelay は initiator と responder の間に入る中継。両方向とも d だけ遅らせ (往復 2d の回線の代役)、
// 通った開始メッセージの最新を覚える (経路を観測できる第三者が、進行中の試行の索引を知る手段の代役)。
type delayRelay struct {
	front, back *net.UDPConn // front = initiator 側、back = responder 側
	to          netip.AddrPort
	d           time.Duration
	client      atomic.Pointer[netip.AddrPort]
	lastInit    atomic.Pointer[[]byte]
}

type relayItem struct {
	due time.Time
	b   []byte
}

func startRelay(t *testing.T, responder netip.AddrPort, d time.Duration) *delayRelay {
	t.Helper()
	r := &delayRelay{front: listen(t), back: listen(t), to: responder, d: d}
	pump := func(in *net.UDPConn, onRx func(b []byte, from netip.AddrPort), send func(b []byte)) {
		q := make(chan relayItem, 8192)
		go func() {
			for it := range q {
				time.Sleep(time.Until(it.due))
				send(it.b)
			}
		}()
		go func() {
			defer close(q)
			buf := make([]byte, 2048)
			for {
				n, from, err := in.ReadFromUDPAddrPort(buf)
				if err != nil {
					return // ソケットが閉じられた (試験の終わり)
				}
				b := append([]byte(nil), buf[:n]...)
				onRx(b, from)
				select {
				case q <- relayItem{time.Now().Add(d), b}:
				default: // 詰まったら捨てる (回線の欠落と同じ扱い)
				}
			}
		}()
	}
	pump(r.front, func(b []byte, from netip.AddrPort) {
		r.client.Store(&from)
		if len(b) == initLen && b[0] == typeInit {
			r.lastInit.Store(&b)
		}
	}, func(b []byte) { r.back.WriteToUDPAddrPort(b, r.to) })
	pump(r.back, func([]byte, netip.AddrPort) {}, func(b []byte) {
		if c := r.client.Load(); c != nil {
			r.front.WriteToUDPAddrPort(b, *c)
		}
	})
	return r
}

// respFlood は、中継が見た最新の開始メッセージの索引に宛てた偽の応答を、target (initiator のソケット) へ送り続ける。
// 偽の応答は 3 種類を順に出す: 一時公開鍵が全ゼロ / u=1 (DH の失敗)、でたらめな一時公開鍵と認証タグ (認証の失敗)。
// 流す側は事前共有鍵を持たないので、検証値は合わない (全ゼロ、またはでたらめ)。wire v2 までは、これらは
// Noise の読み取りまで進んでいた。返り値の関数で止め、送った数を得る。
func respFlood(t *testing.T, relay *delayRelay, target *net.UDPAddr, pps int) (stop func() uint64) {
	t.Helper()
	rogue := listen(t)
	var sent atomic.Uint64
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		const step = 2 * time.Millisecond
		tk := time.NewTicker(step)
		defer tk.Stop()
		start := time.Now()
		kind := 0
		for {
			select {
			case <-quit:
				return
			case <-tk.C:
			}
			g := relay.lastInit.Load()
			if g == nil {
				start = time.Now()
				continue
			}
			// 経過時間から「ここまでに送っているはずの数」を出して、足りない分を送る (刻みが遅れても平均の勢いを保つ)。
			want := uint64(time.Since(start).Seconds() * float64(pps))
			for n := sent.Load(); n < want; n++ {
				var d []byte
				switch kind % 3 {
				case 0:
					d = badDHResp(*g, 0)
				case 1:
					d = badDHResp(*g, 1)
				default:
					d = badDHResp(*g, 0)
					rand.Read(d[12:])
				}
				kind++
				rogue.WriteToUDP(d, target)
				sent.Add(1)
			}
		}
	}()
	var stopped bool
	stop = func() uint64 {
		if !stopped {
			stopped = true
			close(quit)
			<-done
		}
		return sent.Load()
	}
	t.Cleanup(func() { stop() })
	return stop
}

// exchange は双方向に n 個ずつ、gap おきにフレームを出し、届いた数を返す。
func exchange(i, r *node, n int, gap time.Duration) (toR, toI int) {
	r0, i0 := r.link.received(), i.link.received()
	for k := 0; k < n; k++ {
		i.link.emit(frameFrom(macI, 100, byte(k)))
		r.link.emit(frameFrom(macR, 100, byte(k)))
		time.Sleep(gap)
	}
	// 出し終えてから、届く数が止まるまで待つ
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		a, b := r.link.received()-r0, i.link.received()-i0
		if a == n && b == n {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return r.link.received() - r0, i.link.received() - i0
}

// rekeys は initiator の鍵世代が n 増えるまで待ち、かかった時間と、その間に送った開始メッセージの数を返す。
func rekeys(t *testing.T, what string, i *node, n uint64, limit time.Duration) (time.Duration, uint64) {
	t.Helper()
	ok0, tx0, t0 := i.e.St.HsOK.Load(), i.e.St.HsInitTx.Load(), time.Now()
	waitFor(t, what, limit, func() bool { return i.e.St.HsOK.Load() >= ok0+n })
	return time.Since(t0), i.e.St.HsInitTx.Load() - tx0
}

type respFloodResult struct {
	connect         time.Duration // initiator の起動から、両側が確立するまで
	connectTries    uint64
	rekey           time.Duration // 鍵更新 4 回にかかった時間
	rekeyTries      uint64
	toR, toI        int // 双方向 frames 個ずつのうち届いた数
	fakeSent        uint64
	fakeRejected    uint64 // 進行中の試行の索引に当たり、検証値で落ちた数 (Noise の読み取りへ進まない)
	fakeNoise       uint64 // 進行中の試行の索引に当たり、Noise の読み取りまで進んで落ちた数 (wire v3 では 0 のはず)
	fakeStale       uint64 // 進行中の試行が無い・索引が違うので、索引の照合で落ちた数
	floodSecs       float64
	afterRekey      time.Duration // 連打を止めたあとの鍵更新 4 回
	afterRekeyTries uint64
	afterToR        int
	afterToI        int
	afterRejected   uint64 // 連打を止めて、残りが掃けたあとに増えた拒否の数
}

const (
	loadFrames    = 100
	loadFrameGap  = 5 * time.Millisecond
	loadRekeys    = 4
	loadRelayWait = 10 * time.Millisecond // 片道。往復 20ms
)

// runRespFlood は、往復 20ms の中継ごしの 1 組で、偽の応答を毎秒 pps 通 (0 なら連打なし) 受けながらの
// 接続・鍵更新・双方向の搬送と、連打を止めたあとの同じ項目を測る。
func runRespFlood(t *testing.T, pps int, hsRetry time.Duration) respFloodResult {
	t.Helper()
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	relay := startRelay(t, addrOf(rc), loadRelayWait)
	rcfg, icfg := w.responder(), w.initiator(addrOf(relay.front))
	for _, c := range []*Config{&rcfg, &icfg} {
		c.RekeyAfter, c.RejectAfter = 150*time.Millisecond, 2*time.Second
	}
	if hsRetry > 0 {
		icfg.HSRetry = hsRetry
	}
	r := startNode(t, rcfg, rc)

	stop := func() uint64 { return 0 }
	if pps > 0 {
		stop = respFlood(t, relay, ic.LocalAddr().(*net.UDPAddr), pps)
	}
	var res respFloodResult
	floodStart := time.Now()
	i := startNode(t, icfg, ic)
	st := &i.e.St
	waitFor(t, "偽の応答の連打の下での接続", 30*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	res.connect, res.connectTries = time.Since(floodStart), st.HsInitTx.Load()

	res.rekey, res.rekeyTries = rekeys(t, "偽の応答の連打の下での鍵更新", i, loadRekeys, 60*time.Second)
	res.toR, res.toI = exchange(i, r, loadFrames, loadFrameGap)

	res.fakeSent = stop()
	res.floodSecs = time.Since(floodStart).Seconds()
	// 残りが掃けるのを待つ: 受け取った数が 100ms 動かなくなるまで (鍵更新とデータは続いているので、偽の応答の行き先 2 つだけを見る)
	last, since := uint64(0), time.Now()
	waitFor(t, "連打の残りが掃ける", 10*time.Second, func() bool {
		if n := st.HsRejectRespMAC.Load() + st.HsRejectAuth.Load() + st.DropIndex.Load(); n != last {
			last, since = n, time.Now()
		}
		return time.Since(since) >= 100*time.Millisecond
	})
	res.fakeRejected, res.fakeNoise, res.fakeStale = st.HsRejectRespMAC.Load(), st.HsRejectAuth.Load(), st.DropIndex.Load()

	res.afterRekey, res.afterRekeyTries = rekeys(t, "連打を止めたあとの鍵更新", i, loadRekeys, 10*time.Second)
	res.afterToR, res.afterToI = exchange(i, r, loadFrames, loadFrameGap)
	res.afterRejected = st.HsRejectRespMAC.Load() + st.HsRejectAuth.Load() - res.fakeRejected - res.fakeNoise
	return res
}

// 進行中の試行の索引を知る第三者が、その索引宛ての偽の応答を連打しても、正規の応答で成立し、鍵更新と双方向の
// 搬送が通る。連打を止めれば、連打なしのときと同じ状態へ戻る。
//
// 合否は「成立すること・止めたら戻ること・偽の応答が Noise の読み取りへ 1 通も進まないこと」で、遅延の大きさは
// 記録するだけ。wire v2 までは、偽の応答は 1 通ごとに Noise の読み取りと状態の作り直し (約 350µs) を受信ループに
// させ、毎秒 約 3,000 通を超えると正規の応答が列の後ろで待たされた。v3 では検証値の照合 (1µs 未満) で落ちる。
// それでも勢いが受信ループの処理能力と受信バッファを超えれば、正規の応答とデータは偽の応答と一緒にこぼれる
// (有限の CPU・受信バッファの下での可用性の保証ではない)。その領域は、ここでは合否にしない。
//
// 測定用の環境変数 (どちらも省略可):
//
//	LOVYANVPN_TEST_RESPFLOOD_PPS         連打の勢い (毎秒の通数)。既定の 300 は、-race で遅くなった受信ループでも余裕のある値
//	LOVYANVPN_TEST_RESPFLOOD_HSRETRY_MS  initiator の再送間隔。既定は他の試験と同じ 60ms (製品の既定は 1000ms)
func TestKnownIndexBadResponseFlood(t *testing.T) {
	pps := 300
	if v := os.Getenv("LOVYANVPN_TEST_RESPFLOOD_PPS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			t.Fatalf("LOVYANVPN_TEST_RESPFLOOD_PPS=%q が正の整数でない", v)
		}
		pps = n
	}
	var hsRetry time.Duration // 0 = 試験の既定 (60ms)
	if v := os.Getenv("LOVYANVPN_TEST_RESPFLOOD_HSRETRY_MS"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n <= 0 {
			t.Fatalf("LOVYANVPN_TEST_RESPFLOOD_HSRETRY_MS=%q が正の整数でない", v)
		}
		hsRetry = time.Duration(n) * time.Millisecond
	}
	base := runRespFlood(t, 0, hsRetry)
	got := runRespFlood(t, pps, hsRetry)

	ms := func(d time.Duration) float64 { return float64(d) / 1e6 }
	t.Logf("連打なし  : 接続 %.1fms (開始 %d 通) / 鍵更新 %d 回 %.1fms (開始 %d 通) / 搬送 →R %d/%d →I %d/%d",
		ms(base.connect), base.connectTries, loadRekeys, ms(base.rekey), base.rekeyTries, base.toR, loadFrames, base.toI, loadFrames)
	t.Logf("連打中    : 接続 %.1fms (開始 %d 通) / 鍵更新 %d 回 %.1fms (開始 %d 通) / 搬送 →R %d/%d →I %d/%d",
		ms(got.connect), got.connectTries, loadRekeys, ms(got.rekey), got.rekeyTries, got.toR, loadFrames, got.toI, loadFrames)
	// 索引の照合で落ちた数には、入れ替わった試行宛ての遅れた正規の応答も入る (そのぶん、こぼれた数は少なめに出る)。
	lost := int64(got.fakeSent) - int64(got.fakeRejected) - int64(got.fakeNoise) - int64(got.fakeStale)
	if lost < 0 {
		lost = 0
	}
	t.Logf("連打      : 指定 毎秒 %d 通、送った数 %d (%.1f 秒、毎秒 %.0f 通)、検証値で拒否 %d、Noise まで進んで拒否 %d、索引の照合で拒否 %d、受信バッファからこぼれた数 %d",
		pps, got.fakeSent, got.floodSecs, float64(got.fakeSent)/got.floodSecs, got.fakeRejected, got.fakeNoise, got.fakeStale, lost)
	t.Logf("連打停止後: 鍵更新 %d 回 %.1fms (開始 %d 通) / 搬送 →R %d/%d →I %d/%d / 止めたあとに増えた拒否 %d",
		loadRekeys, ms(got.afterRekey), got.afterRekeyTries, got.afterToR, loadFrames, got.afterToI, loadFrames, got.afterRejected)
	t.Logf("遅延 (連打中 − 連打なし): 接続 %+.1fms、鍵更新 1 回あたり %+.1fms",
		ms(got.connect-base.connect), ms(got.rekey-base.rekey)/loadRekeys)

	if base.fakeRejected != 0 || base.fakeNoise != 0 {
		t.Fatalf("連打なしの組で応答の拒否が出ている (比較の基準にならない): 検証値 %d Noise %d", base.fakeRejected, base.fakeNoise)
	}
	if got.fakeRejected < 20 {
		t.Fatalf("偽の応答が進行中の試行に当たっていない (試験として弱い): %d 通", got.fakeRejected)
	}
	if got.fakeNoise != 0 {
		t.Fatalf("検証値の合わない偽の応答が Noise の読み取りまで進んだ: %d 通", got.fakeNoise)
	}
	if got.toR == 0 || got.toI == 0 {
		t.Fatalf("連打中に搬送が片方向でも全滅した: →R %d →I %d", got.toR, got.toI)
	}
	if got.afterToR != loadFrames || got.afterToI != loadFrames {
		t.Fatalf("連打を止めたあとの搬送に欠落がある: →R %d/%d →I %d/%d", got.afterToR, loadFrames, got.afterToI, loadFrames)
	}
	if got.afterRejected != 0 {
		t.Fatalf("連打を止めたあとも応答の拒否が増えている: %d", got.afterRejected)
	}
}

// recordInits は、応答の返らない宛先へ向けた initiator が実際に送った開始メッセージを n 通、届いた順 (時刻の古い順) に集める。
func recordInits(t *testing.T, w *world, n int) [][]byte {
	t.Helper()
	sink := listen(t)
	cfg := w.initiator(addrOf(sink))
	cfg.Tick, cfg.HSRetry = 2*time.Millisecond, time.Millisecond
	rec := startNode(t, cfg, listen(t))
	var seq [][]byte
	for len(seq) < n {
		d, _ := readInit(t, sink)
		d = append([]byte(nil), d...)
		if k := len(seq); k > 0 && be.Uint64(d[initNoiseEnd:]) <= be.Uint64(seq[k-1][initNoiseEnd:]) {
			t.Fatal("記録した開始メッセージの時刻が古い順に並んでいない")
		}
		seq = append(seq, d)
	}
	rec.stop()
	return seq
}

// acceptAll は、列の全部を「前のプロセス」の responder に受理させる (毎秒の枠を超えない間隔で 1 通ずつ届ける)。
// 経路を観測できる第三者が記録した開始メッセージは、ふつうは当時の responder が受理したもの。
// store が空でなければ、受理のたびに時刻をそのファイルへ残す (製品の responder と同じ)。
func acceptAll(t *testing.T, w *world, seq [][]byte, store string) {
	t.Helper()
	cfg := w.responder()
	if store != "" {
		cfg.SaveInitTS = func(ts uint64) error { return initts.Save(store, ts) }
	}
	rc := listen(t)
	old := startNode(t, cfg, rc)
	src := listen(t)
	to := rc.LocalAddr().(*net.UDPAddr)
	for k, d := range seq {
		src.WriteToUDP(d, to)
		waitFor(t, "前のプロセスが保存列の 1 通を受理する", 2*time.Second, func() bool { return old.e.St.HsRespTx.Load() == uint64(k+1) })
		time.Sleep(time.Second/hsPerSecond + 5*time.Millisecond)
	}
	if st := &old.e.St; st.HsRejectRate.Load() != 0 || st.HsRejectReplay.Load() != 0 || st.HsRejectAuth.Load() != 0 {
		t.Fatalf("前のプロセスが保存列の全部を受理していない (試験の前提が崩れている): %s", st.Line())
	}
	old.stop() // 再起動の前半: 前のプロセスが終わる (メモリの中の受理時刻は消える)
}

// responder の再起動後に、過去に受理された本物の開始メッセージの列を、時刻の古い順に流された場合。
//
// 永続化なし (対照。stage1-4 までの動作、および受理時刻のファイルが無い・壊れている起動):
//   - 再起動後の responder は受理した時刻を覚えていないので、保存した開始は枠を使い、応答が流した側へ返る
//     (確立はしない: 流した側はデータの鍵を持たない)。
//   - 枠を使い切られている間、正規の開始は上限超えで落ちうる。再送のどれかが受理されれば接続は成立する。
//   - 正規の開始が 1 通受理されたあとは、保存した列の全部が「時刻が進んでいない」で落ち、枠を使わず、応答も返らない。
//
// 永続化あり (受理した時刻の最大値をファイルに残し、起動時に読む):
//   - 再起動の直後から、保存した列の全部が「時刻が進んでいない」で落ちる。応答 0・枠の消費 0。
//   - 正規の接続は、列を流されていないときと同じく最初の開始で成立する。
func TestRecordedInitsReplayedAfterResponderRestart(t *testing.T) {
	t.Run("永続化なし (対照)", func(t *testing.T) { replayAfterRestart(t, false) })
	t.Run("永続化あり", func(t *testing.T) { replayAfterRestart(t, true) })
}

func replayAfterRestart(t *testing.T, persist bool) {
	const nRec = 3 * hsPerSecond // 枠 3 秒ぶん
	w := newWorld(t)
	seq := recordInits(t, w, nRec)
	store := ""
	if persist {
		store = filepath.Join(t.TempDir(), initts.FileName)
	}
	acceptAll(t, w, seq, store)

	// 再起動した responder (同じ鍵・新しいプロセス)。永続化ありなら、ファイルの値を読んで始める
	rcfg := w.responder()
	if persist {
		floor, err := initts.Load(store)
		if err != nil {
			t.Fatalf("受理時刻のファイルを読めない: %v", err)
		}
		if last := be.Uint64(seq[nRec-1][initNoiseEnd:]); floor != last {
			t.Fatalf("ファイルの値 %d が、受理した時刻の最大値 %d でない", floor, last)
		}
		rcfg.InitTSFloor = floor
		rcfg.SaveInitTS = func(ts uint64) error { return initts.Save(store, ts) }
	}
	rc := listen(t)
	r := startNode(t, rcfg, rc)
	st := &r.e.St
	to := rc.LocalAddr().(*net.UDPAddr)

	// 流す側: 列の全部を古い順に、5ms おきに繰り返し送る。枠を使い切った秒に上限超えで落ちた分は、次の秒にまた通る。
	rogue := listen(t)
	var passes, replies atomic.Uint64
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-quit:
				return
			default:
			}
			for _, d := range seq {
				rogue.WriteToUDP(d, to)
			}
			passes.Add(1)
			time.Sleep(5 * time.Millisecond)
		}
	}()
	go func() { // 流した側へ返った応答を数える
		buf := make([]byte, 2048)
		for {
			n, _, err := rogue.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n == respLen && buf[0] == typeResp {
				replies.Add(1)
			}
		}
	}()
	defer func() { close(quit); <-done }()

	if persist {
		// 枠 (毎秒 20) の秒の区切りを 2 回以上またぐ間、列を流し続ける。対照ではこの間に枠が使い切られる。
		t0 := time.Now()
		waitFor(t, "再起動後の responder に列が届き続ける", 5*time.Second, func() bool {
			return time.Since(t0) >= 2200*time.Millisecond && st.HsRejectReplay.Load() >= 10*nRec
		})
		if st.HsRespTx.Load() != 0 || st.HsRejectRate.Load() != 0 || st.HsRejectAuth.Load() != 0 || st.HsRejectMAC.Load() != 0 || replies.Load() != 0 {
			t.Fatalf("再起動後に、保存した列が枠を使った・応答を得た: 流した側への応答 %d: %s", replies.Load(), st.Line())
		}
		// 届いた開始は全部が時刻で落ちている。2 つの数は別々の瞬間に読むので、処理の途中の 1 通ぶんの差は許す
		// (時刻の検査を通ったものがあれば、上の「応答・上限超え・認証の拒否」か、公開鍵の拒否のどれかに数えられる)。
		if rx, rej := st.HsInitRx.Load(), st.HsRejectReplay.Load(); rx > rej+1 || st.HsRejectKey.Load() != 0 {
			t.Fatalf("保存した列の一部が時刻の検査を通った: %s", st.Line())
		}
		if r.e.Established() {
			t.Fatal("開始メッセージを流しただけで確立した")
		}
		replayRej, p0 := st.HsRejectReplay.Load(), passes.Load()

		// 正規の initiator が接続する (列は流れ続けている)
		i := startNode(t, w.initiator(addrOf(rc)), listen(t))
		t1 := time.Now()
		waitFor(t, "保存した列を流されている下での接続", 3*time.Second, func() bool { return i.e.Established() && r.e.Established() })
		took, tries := time.Since(t1), i.e.St.HsInitTx.Load()
		if r.e.Peer() != addrOf(i.tap.p.Load()) {
			t.Fatalf("相手アドレスが正規の initiator でない: %s", r.e.Peer())
		}
		toR, toI := exchange(i, r, 50, 5*time.Millisecond)
		if toR != 50 || toI != 50 {
			t.Fatalf("成立後の搬送に欠落がある: →R %d/50 →I %d/50", toR, toI)
		}
		// 最後まで: 応答は正規の initiator への分だけ、上限超え 0、流した側への応答 0
		if st.HsRespTx.Load() != tries || st.HsRejectRate.Load() != 0 || replies.Load() != 0 {
			t.Fatalf("保存した列が枠を使った・応答を得た、または正規の開始が上限超えで落ちた: 正規の開始 %d 通、流した側への応答 %d: %s",
				tries, replies.Load(), st.Line())
		}
		if st.HsOK.Load() != 1 || i.e.St.HsOK.Load() != 1 {
			t.Fatalf("鍵世代が余計に動いた: R=%d I=%d", st.HsOK.Load(), i.e.St.HsOK.Load())
		}
		// 正規の受理も残っている: 次の再起動では、今回の正規の開始も通らない
		if floor, err := initts.Load(store); err != nil || floor <= be.Uint64(seq[nRec-1][initNoiseEnd:]) {
			t.Fatalf("正規の受理がファイルに残っていない: %d err=%v", floor, err)
		}
		t.Logf("過去に受理された開始 %d 通 (枠 %d 秒ぶん) を、再起動後の responder (受理時刻のファイルあり) へ繰り返し流した", nRec, nRec/hsPerSecond)
		t.Logf("正規の接続の前: 列を %d 巡 (%d 通) 流して、応答 0・枠の消費 0 (上限超え 0)・全部が時刻で拒否", p0, replayRej)
		t.Logf("正規の接続: 成立まで %.0fms、開始 %d 通 (うち成立しなかった %d 通)", float64(took)/1e6, tries, tries-1)
		t.Logf("最後まで: 流した側への応答 0、上限超え 0、時刻で拒否 %d 件。搬送 →R %d/50 →I %d/50", st.HsRejectReplay.Load(), toR, toI)
		return
	}

	// 枠を使い切らせる
	waitFor(t, "保存した列が枠を使い切る", 3*time.Second, func() bool { return st.HsRejectRate.Load() > 0 })
	if st.HsRespTx.Load() == 0 || st.HsRejectMAC.Load() != 0 || st.HsRejectAuth.Load() != 0 {
		t.Fatalf("保存した開始が再起動後の responder を通っていない (試験の前提が崩れている): %s", st.Line())
	}
	if r.e.Established() {
		t.Fatal("開始メッセージを流しただけで確立した")
	}

	// 正規の initiator が接続する
	i := startNode(t, w.initiator(addrOf(rc)), listen(t))
	t0 := time.Now()
	limit := nRec/hsPerSecond*time.Second + 3*time.Second
	waitFor(t, "保存した列を流されている下での接続", limit, func() bool { return i.e.Established() && r.e.Established() })
	took, tries := time.Since(t0), i.e.St.HsInitTx.Load()
	waitFor(t, "流した側へ返った応答が届く", time.Second, func() bool { return replies.Load() == st.HsRespTx.Load()-1 })
	replayReplies, rateRej := replies.Load(), st.HsRejectRate.Load()
	if r.e.Peer() != addrOf(i.tap.p.Load()) {
		t.Fatalf("相手アドレスが正規の initiator でない: %s", r.e.Peer())
	}

	// 正規の開始が受理されたあと: 列の全部が、枠を使わずに落ちる
	respTx, replayRej, p0 := st.HsRespTx.Load(), st.HsRejectReplay.Load(), passes.Load()
	waitFor(t, "受理のあとも列を流し続ける", 2*time.Second, func() bool { return passes.Load() >= p0+4 })
	waitFor(t, "受理のあとの列が時刻で落ちる", 2*time.Second, func() bool { return st.HsRejectReplay.Load() >= replayRej+3*nRec })
	if st.HsRespTx.Load() != respTx || st.HsRejectRate.Load() != rateRej || st.HsRejectAuth.Load() != 0 {
		t.Fatalf("受理のあとも、保存した列が枠を使った・応答を得た: 応答 %d→%d 上限超え %d→%d: %s",
			respTx, st.HsRespTx.Load(), rateRej, st.HsRejectRate.Load(), st.Line())
	}
	if replies.Load() != replayReplies {
		t.Fatalf("受理のあとに、流した側へ応答が返った: %d → %d", replayReplies, replies.Load())
	}
	toR, toI := exchange(i, r, 50, 5*time.Millisecond)
	if toR != 50 || toI != 50 {
		t.Fatalf("成立後の搬送に欠落がある: →R %d/50 →I %d/50", toR, toI)
	}
	if st.HsOK.Load() != 1 || i.e.St.HsOK.Load() != 1 {
		t.Fatalf("鍵世代が余計に動いた: R=%d I=%d", st.HsOK.Load(), i.e.St.HsOK.Load())
	}

	t.Logf("過去に受理された開始 %d 通 (枠 %d 秒ぶん) を、再起動後の responder (受理時刻のファイルなし) へ繰り返し流した", nRec, nRec/hsPerSecond)
	t.Logf("正規の接続: 成立まで %.0fms、開始 %d 通 (うち成立しなかった %d 通)", float64(took)/1e6, tries, tries-1)
	t.Logf("流した側: 応答を得た開始 %d 通 (= 使われた枠)、responder の上限超え %d 件、時刻で拒否 %d 件",
		replayReplies, rateRej, st.HsRejectReplay.Load())
	t.Logf("受理のあと: 列を %d 巡以上流して、応答 0・枠の消費 0。搬送 →R %d/50 →I %d/50", passes.Load()-p0, toR, toI)
}

// 受理時刻のファイルがあっても残る場合: responder が止まっていた間に initiator が送った開始 (どれも受理されていない)
// の写しは、再起動後に流されると時刻の検査を通り、枠を使う。より新しい正規の開始が受理されれば無効になる。
func TestUnacceptedInitsStillPassAfterRestartWithPersistence(t *testing.T) {
	w := newWorld(t)
	store := filepath.Join(t.TempDir(), initts.FileName)
	before := recordInits(t, w, 3)
	acceptAll(t, w, before, store)             // 止まる前に受理されたもの
	downtime := recordInits(t, w, hsPerSecond) // 止まっていた間に送られ、誰にも受理されていないもの
	floor, err := initts.Load(store)
	if err != nil {
		t.Fatal(err)
	}
	rcfg := w.responder()
	rcfg.InitTSFloor = floor
	rcfg.SaveInitTS = func(ts uint64) error { return initts.Save(store, ts) }
	rc := listen(t)
	r := startNode(t, rcfg, rc)
	st := &r.e.St
	rogue := listen(t)
	to := rc.LocalAddr().(*net.UDPAddr)
	for _, d := range before {
		rogue.WriteToUDP(d, to)
	}
	waitFor(t, "受理済みの写しは時刻で落ちる", time.Second, func() bool { return st.HsRejectReplay.Load() == uint64(len(before)) })
	sent := 0
	for _, d := range downtime[:hsPerSecond/2] { // 枠の半分だけ (秒の区切りをまたいでも上限超えにならない数)
		rogue.WriteToUDP(d, to)
		sent++
	}
	waitFor(t, "未受理の写しは通って枠を使う", 2*time.Second, func() bool { return st.HsRespTx.Load() == uint64(sent) })
	if r.e.Established() {
		t.Fatal("開始メッセージを流しただけで確立した")
	}
	i := startNode(t, w.initiator(addrOf(rc)), listen(t))
	waitFor(t, "正規の接続", 3*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	respTx, rej := st.HsRespTx.Load(), st.HsRejectReplay.Load()
	for _, d := range downtime {
		rogue.WriteToUDP(d, to)
	}
	waitFor(t, "正規の受理のあとは、未受理だった写しも時刻で落ちる", 2*time.Second, func() bool { return st.HsRejectReplay.Load() == rej+uint64(len(downtime)) })
	if st.HsRespTx.Load() != respTx {
		t.Fatalf("正規の受理のあとに、写しが応答を得た: %s", st.Line())
	}
}
