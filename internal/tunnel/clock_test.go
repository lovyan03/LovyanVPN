package tunnel

import (
	"sync/atomic"
	"testing"
	"time"
)

// 壁時計を動かされても、プロセスの中の経過時間で決まる判定 (鍵の寿命・再送間隔・途絶の判定・生存確認) は変わらない。
//
// 試験の壁時計は、本物の時計にずれ (offset) を足したもの。ずれを途中で変えることが「時計を戻す・進める」に当たる。
// Engine の単調時刻 (mono) の側は差し替えていない (本物の経過時間で動く)。
// 注意: Add でずらすので、返す値は壁時計の読みと一緒に、値の中の単調時刻の読みも同じだけ動く。実際の時計の変更・
// スリープからの復帰では壁時計の読みだけが動く。その形は realwake_test.go が、プロセスの読む壁時計そのものを
// 動かして確かめる (この代役だけでは、壁時計の差を単調時刻の読みで求めてしまう誤りを見つけられない)。
// スリープは代役では再現していない: Go の単調時刻は macOS のスリープ中は進まないので、スリープをはさむと
// 寿命や間隔はスリープの長さだけ延びる (起きている時間だけで数える)。

type skewClock struct{ offset atomic.Int64 }

func (c *skewClock) now() time.Time       { return time.Now().Add(time.Duration(c.offset.Load())) }
func (c *skewClock) step(d time.Duration) { c.offset.Add(int64(d)) }
func (c *skewClock) install(e *Engine)    { e.wallNow = c.now }

// clockPair は、両端の壁時計を差し替えた 1 組を確立させる。mut で時間の設定を変える。
func clockPair(t *testing.T, mut func(c *Config)) (w *world, r, i *node, rclk, iclk *skewClock) {
	t.Helper()
	w = newWorld(t)
	rc, ic := listen(t), listen(t)
	rcfg, icfg := w.responder(), w.initiator(addrOf(rc))
	mut(&rcfg)
	mut(&icfg)
	rclk, iclk = &skewClock{}, &skewClock{}
	r = startNodeWith(t, rcfg, rc, rclk.install)
	i = startNodeWith(t, icfg, ic, iclk.install)
	waitFor(t, "ハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	return
}

// 時計を 1 時間戻しても、鍵の使用停止は実際の経過時間どおりに来る (戻した分だけ長く使われない)。
func TestWallClockStepBackDoesNotExtendKeyLife(t *testing.T) {
	const reject = 400 * time.Millisecond
	_, r, i, rclk, iclk := clockPair(t, func(c *Config) {
		c.RekeyAfter, c.RejectAfter = 10*time.Second, reject // 鍵の更新はさせない
		c.Keepalive, c.DeadAfter = 10*time.Second, 10*time.Second
	})
	t0 := time.Now()
	rclk.step(-time.Hour)
	iclk.step(-time.Hour)
	waitFor(t, "時計を戻したあとの鍵の使用停止", reject+600*time.Millisecond, func() bool { return !i.e.Established() && !r.e.Established() })
	if took := time.Since(t0); took < reject-150*time.Millisecond {
		t.Fatalf("鍵が早く止まった: %v", took)
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "期限切れの鍵では送らない", time.Second, func() bool { return i.e.St.TxNoSession.Load() == 1 && r.e.St.TxNoSession.Load() == 1 })
	if r.link.received()+i.link.received() != 0 {
		t.Fatal("時計を戻したら、期限切れの鍵で運んだ")
	}
}

// 時計を 1 時間進めても、鍵は実際の経過時間が来るまで使える (止まらない・途絶と見なさない)。
// 壁時計だけが大きく進むのはスリープからの復帰と同じ形なので、initiator は開始を 1 通送って鍵を取り直す
// (wake_test.go)。その間も、その後も、使える鍵が途切れない。
func TestWallClockStepForwardDoesNotExpireKey(t *testing.T) {
	_, r, i, rclk, iclk := clockPair(t, func(c *Config) {
		c.RekeyAfter, c.RejectAfter = 10*time.Second, 20*time.Second
		c.Keepalive, c.DeadAfter = 10*time.Second, 10*time.Second
	})
	rclk.step(time.Hour)
	iclk.step(time.Hour)
	for k := 0; k < 20; k++ { // 刻み (5ms) を何度もまたぐ間、使える鍵が途切れない
		time.Sleep(15 * time.Millisecond)
		if !i.e.Established() || !r.e.Established() {
			t.Fatal("時計を進めたら鍵が止まった")
		}
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "時計を進めたあとの双方向", time.Second, func() bool { return r.link.received() == 1 && i.link.received() == 1 })
	// 開始は、最初の接続と、復帰の検出による 1 通だけ。鍵の更新 (10 秒)・途絶の判定による開始は出ていない
	if n := i.e.St.HsInitTx.Load(); n != 2 || i.e.St.Wake.Load() != 1 {
		t.Fatalf("時計を進めたあとの開始が、復帰の検出による 1 通だけでない: 開始 %d 通 (%s)", n, i.e.St.Line())
	}
	// 生存確認は、確立の直後の分だけ (2 回の確立 × 多くて 2 通)。間隔 (10 秒) は来ていない
	if i.e.St.KaTx.Load() > 4 {
		t.Fatalf("時計を進めたら、生存確認を間隔より早く送った: %s", i.e.St.Line())
	}
}

// 時計を戻しても進めても、鍵の更新は実際の経過時間どおりに続き、開始メッセージの時刻は増え続ける
// (responder が「時刻が進んでいない」で落とさない)。
func TestRekeyContinuesAcrossWallClockSteps(t *testing.T) {
	const rekey = 150 * time.Millisecond
	_, r, i, _, iclk := clockPair(t, func(c *Config) { c.RekeyAfter, c.RejectAfter = rekey, 2*time.Second })
	for _, step := range []time.Duration{-time.Hour, 2 * time.Hour, -3 * time.Hour} {
		iclk.step(step)
		ok0, t0 := i.e.St.HsOK.Load(), time.Now()
		waitFor(t, "時計を動かしたあとの鍵更新 3 回", 3*time.Second, func() bool { return i.e.St.HsOK.Load() >= ok0+3 })
		// 3 回の更新は、およそ 3 × 更新間隔で終わる (時計のずれの分だけ待たされたり、連発したりしない)。
		// 進めた場合は、復帰の検出による 1 回がすぐ入るので、残り 2 回ぶんが下限になる
		if took := time.Since(t0); took < 2*rekey-50*time.Millisecond || took > 3*rekey+1500*time.Millisecond {
			t.Fatalf("時計を %v 動かしたあとの鍵更新 3 回に %v かかった", step, took)
		}
		i.link.emit(frameFrom(macI, 100, 1))
		n := r.link.received()
		waitFor(t, "時計を動かしたあとの搬送", time.Second, func() bool { return r.link.received() > n })
	}
	if r.e.St.HsRejectReplay.Load() != 0 || r.e.St.HsRejectAuth.Load() != 0 {
		t.Fatalf("時計を動かしたら、正規の開始が拒否された: %s", r.e.St.Line())
	}
	var last uint64
	for _, d := range i.tap.datagrams() {
		if d[0] != typeInit {
			continue
		}
		ts := be.Uint64(d[initNoiseEnd:])
		if ts <= last {
			t.Fatalf("開始メッセージの時刻が増えていない: %d → %d", last, ts)
		}
		last = ts
	}
}

// 時計を戻した状態でも、応答が途絶えたことを実際の経過時間で検出し、開始メッセージを再送間隔どおりに送り続ける。
// 相手が戻れば復帰する。
func TestDeadPeerDetectionAndRetryAcrossWallClockStepBack(t *testing.T) {
	const dead, retry = 300 * time.Millisecond, 60 * time.Millisecond // fast() の既定と同じ値
	w, r, i, _, iclk := clockPair(t, func(c *Config) {
		c.RekeyAfter, c.RejectAfter = 10*time.Second, 20*time.Second
	})
	r.stop()
	t0 := time.Now()
	i.link.emit(frameFrom(macI, 100, 1)) // 送ったのに何も返らない状態を作る
	waitFor(t, "フレームを送る", time.Second, func() bool { return i.e.St.UdpTx.Load() == 1 })
	iclk.step(-time.Hour) // 待ち始めたあとで時計を戻す (壁時計の差で測ると、待ち時間が負になって途絶を検出できない)
	waitFor(t, "途絶の検出と再送 3 回", dead+3*retry+time.Second, func() bool { return i.e.St.HsInitTx.Load() >= 4 })
	if took := time.Since(t0); took < dead-100*time.Millisecond {
		t.Fatalf("途絶の判定が早すぎる: %v", took)
	}
	// 再送は間隔どおり: 4 回目以降は 5 倍の間隔なので、続く 400ms に出るのは多くて 3 通
	n0 := i.e.St.HsInitTx.Load()
	time.Sleep(400 * time.Millisecond)
	if n := i.e.St.HsInitTx.Load() - n0; n > 3 {
		t.Fatalf("再送が間隔より速い: 400ms に %d 通", n)
	}
	r2 := startNode(t, w.responder(), r.tap.p.Load()) // 同じソケットで responder を起こし直す
	waitFor(t, "相手が戻ったあとの復帰", 3*time.Second, func() bool { return r2.e.Established() && i.e.St.HsOK.Load() >= 2 })
}

// 壁時計が止まっていても (同じ時刻を返し続けても)、鍵の更新・搬送は実際の経過時間どおりに動く。
// 壁時計の用途は、開始メッセージに入れる時刻 (止まっていても前回 + 1 で増やす) と、復帰の検出だけ。
func TestFrozenWallClockDoesNotStopTimers(t *testing.T) {
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	rcfg, icfg := w.responder(), w.initiator(addrOf(rc))
	for _, c := range []*Config{&rcfg, &icfg} {
		c.RekeyAfter, c.RejectAfter = 100*time.Millisecond, 2*time.Second
	}
	frozen := time.Now()
	freeze := func(e *Engine) { e.wallNow = func() time.Time { return frozen } }
	r := startNodeWith(t, rcfg, rc, freeze)
	i := startNodeWith(t, icfg, ic, freeze)
	waitFor(t, "ハンドシェイクと鍵更新 3 回", 3*time.Second, func() bool { return i.e.St.HsOK.Load() >= 4 && r.e.St.HsOK.Load() >= 3 })
	for k := 0; k < 10; k++ {
		i.link.emit(frameFrom(macI, 100, byte(k)))
		r.link.emit(frameFrom(macR, 100, byte(k)))
		time.Sleep(10 * time.Millisecond)
	}
	waitFor(t, "双方向の搬送", time.Second, func() bool { return r.link.received() == 10 && i.link.received() == 10 })
	if r.e.St.HsRejectReplay.Load() != 0 || r.e.St.Wake.Load() != 0 || i.e.St.Wake.Load() != 0 {
		t.Fatalf("壁時計が止まっていると、開始が拒否された・復帰を誤検出した: R %s", r.e.St.Line())
	}
}

// wallAdvance は、値が単調時刻の読みを持っていても持っていなくても、壁時計の読みどうしの差を返す。
// (壁時計の読みだけが動いた値は公開の操作では作れないので、その場合の確認は realwake_test.go にある。)
func TestWallAdvanceUsesWallReading(t *testing.T) {
	now := time.Now() // 単調時刻の読みを持つ
	for _, d := range []time.Duration{0, time.Nanosecond, wakeDrift, time.Hour, -time.Hour} {
		for _, c := range []struct {
			name      string
			prev, cur time.Time
		}{
			{"両方が単調時刻の読みを持つ", now, now.Add(d)},
			{"前だけが持つ", now, now.Add(d).Round(0)},
			{"後だけが持つ", now.Round(0), now.Add(d)},
			{"どちらも持たない", now.Round(0), now.Add(d).Round(0)},
			{"時間帯が違う", now.UTC(), now.Add(d).In(time.FixedZone("x", 9*3600))},
		} {
			if got, want := wallAdvance(c.prev, c.cur), time.Duration(c.cur.UnixNano()-c.prev.UnixNano()); got != d || got != want {
				t.Fatalf("%s: 進み %v に対して %v (壁時計の読みの差 %v)", c.name, d, got, want)
			}
		}
	}
}
