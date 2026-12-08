package tunnel

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// スリープからの復帰の検出: 単調時刻は止まったまま、壁時計だけが大きく進む。試験では、壁時計のずれを一度に
// 足すことでこの形を作る (Engine の単調時刻の側は本物で、足した瞬間には進まない)。実物のスリープは使っていない。
// この代役は、返す値の中の単調時刻の読みも一緒に動かす (clock_test.go の skewClock の注意を参照)。ここの試験は
// 「検出したあとの動作」を確かめるもので、「実際の時計で検出できること」は realwake_test.go が確かめる。

type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (l *logSink) logf(f string, a ...any) {
	l.mu.Lock()
	l.lines = append(l.lines, fmt.Sprintf(f, a...))
	l.mu.Unlock()
}

func (l *logSink) count(sub string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	n := 0
	for _, s := range l.lines {
		if strings.Contains(s, sub) {
			n++
		}
	}
	return n
}

// quietTimers は、復帰の検出のほかに開始メッセージを送る理由が試験の間に起きない設定 (更新・途絶・生存確認とも 10 秒以上)。
func quietTimers(c *Config) {
	c.RekeyAfter, c.RejectAfter = 10*time.Second, 20*time.Second
	c.Keepalive, c.DeadAfter = 10*time.Second, 10*time.Second
}

// ① 確立済みの鍵があっても、復帰を検出したら、途絶の判定 (5 秒) や生存確認 (25 秒) を待たずにすぐ開始を送り、鍵を取り直す。
func TestWakeTriggersImmediateHandshakeWhenEstablished(t *testing.T) {
	var ilog logSink
	_, r, i, _, iclk := clockPair(t, func(c *Config) {
		quietTimers(c)
		if c.Initiator {
			c.Logf = ilog.logf
		}
	})
	time.Sleep(50 * time.Millisecond)
	if i.e.St.HsInitTx.Load() != 1 || i.e.St.Wake.Load() != 0 {
		t.Fatalf("復帰の前に余計な開始・検出がある: %s", i.e.St.Line())
	}
	t0 := time.Now()
	iclk.step(time.Hour)
	waitFor(t, "復帰の検出と開始の送信", time.Second, func() bool { return i.e.St.HsInitTx.Load() == 2 })
	sendTook := time.Since(t0)
	waitFor(t, "復帰後の再接続", time.Second, func() bool { return i.e.St.HsOK.Load() == 2 && r.e.St.HsOK.Load() == 2 })
	took := time.Since(t0)
	if sendTook > 500*time.Millisecond {
		t.Fatalf("開始の送信が即時でない: %v", sendTook)
	}
	if i.e.St.Wake.Load() != 1 || ilog.count("wake detected drift=3600.0s") != 1 {
		t.Fatalf("復帰の検出が 1 回・記録 1 行になっていない: wake=%d 記録=%v", i.e.St.Wake.Load(), ilog.lines)
	}
	if ilog.count("理由=スリープからの復帰") == 0 {
		t.Fatalf("開始の理由が復帰になっていない: %v", ilog.lines)
	}
	if !i.e.Established() {
		t.Fatal("再接続の途中で使える鍵が無くなった")
	}
	// 成立したら終わり: 開始を出し続けない
	time.Sleep(300 * time.Millisecond)
	if i.e.St.HsInitTx.Load() != 2 || i.e.St.HsOK.Load() != 2 {
		t.Fatalf("再接続が済んだあとも開始を送っている: %s", i.e.St.Line())
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "復帰後の双方向", time.Second, func() bool { return r.link.received() == 1 && i.link.received() == 1 })
	t.Logf("復帰の検出から開始の送信まで %.0fms、再接続の成立まで %.0fms (刻み 5ms)", float64(sendTook)/1e6, float64(took)/1e6)
}

// ① 相手が鍵を捨てていて、送るフレームも無い場合 (修正前は次の生存確認まで気づかない形) でも、復帰の直後に再接続する。
func TestWakeReconnectsWhenPeerDroppedKey(t *testing.T) {
	w, r, i, _, iclk := clockPair(t, quietTimers)
	conn := r.tap.p.Load()
	r.stop()
	r2 := startNode(t, w.responder(), conn) // 起きていた相手が鍵を捨てた状態の代役 (鍵世代を持たない同じ responder)
	time.Sleep(100 * time.Millisecond)
	if i.e.St.HsInitTx.Load() != 1 {
		t.Fatalf("復帰の前に開始を送った (試験の前提が崩れている): %s", i.e.St.Line())
	}
	t0 := time.Now()
	iclk.step(30 * time.Minute)
	waitFor(t, "復帰後の再接続", time.Second, func() bool { return i.e.St.HsOK.Load() == 2 && r2.e.Established() })
	took := time.Since(t0)
	i.link.emit(frameFrom(macI, 100, 1))
	waitFor(t, "復帰後の搬送", time.Second, func() bool { return r2.link.received() == 1 })
	t.Logf("相手が鍵を捨てていた場合: 復帰の検出から再接続の成立まで %.0fms (途絶の判定・生存確認は 10 秒の設定)", float64(took)/1e6)
}

// ① 確立していない (開始の試行中) 場合は、通常の再送間隔を待たずに次の開始を送る。
func TestWakeSendsNextInitWithoutWaitingRetryInterval(t *testing.T) {
	w := newWorld(t)
	sink := listen(t) // 応答の返らない宛先
	cfg := w.initiator(addrOf(sink))
	cfg.HSRetry = 30 * time.Second // 試験の間に、通常の再送は起きない
	clk := &skewClock{}
	i := startNodeWith(t, cfg, listen(t), clk.install)
	waitFor(t, "最初の開始", time.Second, func() bool { return i.e.St.HsInitTx.Load() == 1 })
	time.Sleep(100 * time.Millisecond)
	if i.e.St.HsInitTx.Load() != 1 {
		t.Fatal("再送間隔の前に再送した (試験の前提が崩れている)")
	}
	t0 := time.Now()
	clk.step(time.Hour)
	waitFor(t, "復帰の直後の開始", time.Second, func() bool { return i.e.St.HsInitTx.Load() == 2 })
	if took := time.Since(t0); took > 500*time.Millisecond {
		t.Fatalf("開始の送信が即時でない: %v", took)
	}
	// 即時に送るのは 1 通だけ。そのあとは通常の再送間隔に戻る
	time.Sleep(300 * time.Millisecond)
	if n := i.e.St.HsInitTx.Load(); n != 2 || i.e.St.Wake.Load() != 1 {
		t.Fatalf("復帰の直後の開始が 1 通でない: 開始 %d 通 wake=%d", n, i.e.St.Wake.Load())
	}
}

// ① 復帰の直後は回線がまだ戻っていないことがある: 応答が無ければ、成立するまで通常の再送間隔で開始を送り続ける
// (送るフレームが無くても止まらない)。相手に届くようになれば成立する。
func TestWakeKeepsRetryingUntilHandshakeCompletes(t *testing.T) {
	w, r, i, _, iclk := clockPair(t, quietTimers)
	conn := r.tap.p.Load()
	r.stop() // 回線が戻っていない状態の代役 (開始に誰も応答しない)
	iclk.step(time.Hour)
	// 再送間隔 60ms、4 回目以降 300ms: 1 秒あれば 5 通以上
	waitFor(t, "応答が無い間の再送", 2*time.Second, func() bool { return i.e.St.HsInitTx.Load() >= 1+5 })
	if i.e.St.Wake.Load() != 1 || i.e.St.UdpTx.Load() != 0 {
		t.Fatalf("復帰の検出が 1 回でない、またはフレームを送っている (試験の前提): %s", i.e.St.Line())
	}
	r2 := startNode(t, w.responder(), conn)
	waitFor(t, "回線が戻ったあとの成立", 2*time.Second, func() bool { return i.e.St.HsOK.Load() == 2 && r2.e.Established() })
	n := i.e.St.HsInitTx.Load()
	time.Sleep(400 * time.Millisecond)
	if i.e.St.HsInitTx.Load() != n {
		t.Fatalf("成立したあとも開始を送っている: %d → %d", n, i.e.St.HsInitTx.Load())
	}
}

// ② 閾値に届かないずれ (ふつうの時刻合わせ) では発火しない。小さいずれが積もっても発火しない (差は刻みごとに取り直す)。
func TestSmallClockStepsDoNotLookLikeWake(t *testing.T) {
	_, r, i, rclk, iclk := clockPair(t, quietTimers)
	for k := 0; k < 5; k++ { // 9 秒 × 5 回 = 合計 45 秒 (閾値 10 秒の 4 倍以上)
		iclk.step(wakeDrift - time.Second)
		rclk.step(wakeDrift - time.Second)
		time.Sleep(40 * time.Millisecond) // 刻み (5ms) を何度もまたぐ
	}
	iclk.step(900 * time.Millisecond)
	time.Sleep(100 * time.Millisecond)
	if i.e.St.Wake.Load() != 0 || r.e.St.Wake.Load() != 0 || i.e.St.HsInitTx.Load() != 1 {
		t.Fatalf("閾値未満のずれで発火した: I %s", i.e.St.Line())
	}
	// 閾値ちょうど以上なら発火する (上の「発火しない」が、検出が動いていないせいではないことの確認)
	iclk.step(wakeDrift + time.Second)
	waitFor(t, "閾値を超えるずれの検出", time.Second, func() bool { return i.e.St.Wake.Load() == 1 && i.e.St.HsInitTx.Load() == 2 })
}

// ③ 壁時計が戻る方向のずれは復帰として扱わない。戻したあと、戻した分より小さく進めても発火しない。
func TestWallClockStepBackIsNotWake(t *testing.T) {
	_, r, i, rclk, iclk := clockPair(t, quietTimers)
	iclk.step(-time.Hour)
	rclk.step(-time.Hour)
	time.Sleep(150 * time.Millisecond)
	iclk.step(-wakeDrift - time.Second)
	time.Sleep(100 * time.Millisecond)
	if i.e.St.Wake.Load() != 0 || r.e.St.Wake.Load() != 0 || i.e.St.HsInitTx.Load() != 1 {
		t.Fatalf("時計を戻したら発火した: I %s", i.e.St.Line())
	}
	if !i.e.Established() || !r.e.Established() {
		t.Fatal("時計を戻したら鍵が止まった")
	}
}

// responder も復帰を検出して記録するが、開始は送らない (応答する側なので、特別な処理は無い)。トンネルはそのまま使える。
func TestResponderLogsWakeButDoesNotInitiate(t *testing.T) {
	var rlog logSink
	_, r, i, rclk, _ := clockPair(t, func(c *Config) {
		quietTimers(c)
		if !c.Initiator {
			c.Logf = rlog.logf
		}
	})
	// 確立の直後は、initiator の生存確認が 2 通になることがあり (handleResp の送信と最初の刻みが重なった場合)、
	// responder は届くたびに返す。その返信が出きってから、基準の送信数を取る。
	time.Sleep(50 * time.Millisecond)
	sent := len(r.tap.datagrams())
	rclk.step(2 * time.Hour)
	waitFor(t, "responder の復帰の検出", time.Second, func() bool { return r.e.St.Wake.Load() == 1 })
	time.Sleep(100 * time.Millisecond)
	if rlog.count("wake detected drift=7200.0s") != 1 {
		t.Fatalf("responder の記録に復帰の検出が無い: %v", rlog.lines)
	}
	if r.e.St.HsInitTx.Load() != 0 || len(r.tap.datagrams()) != sent || i.e.St.HsInitTx.Load() != 1 {
		t.Fatalf("responder が復帰の検出で何か送った、または initiator が開始を送った: R %s", r.e.St.Line())
	}
	i.link.emit(frameFrom(macI, 100, 1))
	r.link.emit(frameFrom(macR, 100, 2))
	waitFor(t, "responder の復帰後の双方向", time.Second, func() bool { return r.link.received() == 1 && i.link.received() == 1 })
}
