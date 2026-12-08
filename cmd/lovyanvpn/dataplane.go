package main

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"lovyanvpn/internal/bpf"
	"lovyanvpn/internal/feth"
)

// データ面 = 搬送側の feth に結び付けた BPF の読み書き。鍵の交換 (UDP) とは別の経路なので、片方だけが止まりうる。
//
// 実機で起きたこと: 再起動の直後に launchd が起こした実行で、立ち上げから約 1 秒後に BPF の読み取りが
// ENXIO (device not configured) を返し始めた。ハンドシェイクは完了して状態は「接続中」なのに、フレームは 1 つも運ばれなかった。
//
// ENXIO の意味 (XNU の bsd/net/bpf.c): 読み取りの ENXIO は「この BPF がインターフェースに結び付いていない」。
// 結び付けたあとでそうなるのは、インターフェースが BPF から外されたとき (インターフェースの取り外し。待っていた読み手は
// 起こされて ENXIO を受け取る)。カーネルの注記は「利用者のプロセスが結び付け直せるように ENXIO を返す」。
// 外れた BPF は、開いたままでは元に戻らない。
//
// インターフェースを取り外す主体として分かっているもの: ZeroTier は、起動後に最初の tap を作るとき、名前が
// feth0〜feth9999 のインターフェースを、自分のものかどうかを確かめずにすべて破棄する (公開されているソースの
// osdep/MacEthernetTap.cpp。前回の残りの掃除)。この実行が feth を作ったあとに ZeroTier がそこへ達すると、feth の対ごと
// 消える。その場合は付け直しでは戻らず、下の「インターフェースが無い」の経路 (終了して作り直す) で回復する。
//
// そこで dataPlane は、ENXIO を受けたら次のようにする。
//   - 搬送側・ホスト側のインターフェースの今の様子 (在るか・ifindex・フラグ・MAC・ifconfig の出力) を、開いたときの
//     値と並べて記録する (外された原因を、次に実機で起きたときに特定するための手がかり)
//   - インターフェースが在れば、BPF を開き直して結び付け直す。回数と間隔には上限がある (reattachDelays)
//   - インターフェースが無い、または上限まで試みて回復しないなら、あきらめて実行を終わらせる (終了コード 1)。
//     feth の対の作り直しは、起動の手順 (残りの回収 → 作成) だけが行う。常駐では launchd が起動し直す
//
// 状態 (ok / recovering / error / failed) と回数は、状態 JSON の dataplane に出す。
//
// 書き込みの側は、読み取りとは別に管理する。読み取りは通っている (読むものが無いだけで、エラーは返らない) のに、
// 書き込みだけが失敗し続けることがある (例: インターフェースが up でないと、BPF への書き込みは ENETDOWN になる。
// 読み取りはエラーにならない)。この間、相手から届いたフレームはホスト側へ 1 つも渡っていない。そこで:
//   - 書き込みが dpWriteFailRun 回続けて失敗したら、書き込みの側を劣化とする (状態 JSON の write_state=error。
//     全体の state も error になり、status は 0 を返さない)
//   - 回復の条件は読み取りと分ける: 書き込みの劣化を解くのは、書き込みの成功 (と、デバイスの付け直し) だけ。
//     読み取りが通ったこと (readOK) では解かない。逆に、書き込みの成功は読み取りの側の error を解かない
//   - 書き込みは、相手からフレームが届いたときにしか起きない。劣化のあと何も届かなければ、直っていても確かめる
//     機会が無いので、次に書き込みが通るまで劣化のままになる (通信できないと断定できない間も 0 を返さない側に倒す)
//   - 書き込みだけの失敗では、付け直しも終了もしない (状態と記録に出すだけ)

// reattachDelays は、付け直しを試みる回数と、各回の前に待つ時間 (1 回目はすぐ)。合計で 6 回・約 8 秒。
// 付け直しのあと reattachStable のあいだ読み取りが続けば、回数を数え直す。続かなければ (付け直してもすぐ外れる)、
// 前回の続きから数えるので、外れては付け直すことを際限なく繰り返さない。
var reattachDelays = []time.Duration{0, 200 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second}

const reattachStable = 10 * time.Second

// dpIdle は、読むものが無い間 (回復の待ち・終了の途中) に ReadFrames が戻るまでの時間。
// 呼び出し側 (トンネルの読み取りループ) は、この間隔で停止要求を確かめられる。
const dpIdle = 200 * time.Millisecond

// 状態 JSON の dataplane.state。
const (
	dpOK         = "ok"         // 読み取りが通っている
	dpRecovering = "recovering" // BPF がインターフェースから外れた。付け直しの途中
	dpError      = "error"      // 読み取りが ENXIO 以外の理由で失敗し続けている、または書き込みが失敗し続けている
	dpFailed     = "failed"     // 回復をあきらめた (この実行は終了する)
)

// frameDev は搬送側のデバイス 1 つ (実物は *bpf.Handle)。
type frameDev interface {
	ReadFrames(fn func(frame []byte)) (int, error)
	WriteFrame(frame []byte) error
	Close() error
}

// ifSnap はインターフェースの、ある時点の様子。
type ifSnap struct {
	Name    string
	Missing bool   // 無いことを確かめた
	Err     string // 調べられなかった (在るかどうか分からない)
	Index   int
	Flags   string
	MAC     string
}

func (s ifSnap) String() string {
	switch {
	case s.Missing:
		return s.Name + "=無い"
	case s.Err != "":
		return fmt.Sprintf("%s=調べられない(%s)", s.Name, s.Err)
	}
	return fmt.Sprintf("%s ifindex=%d flags=%s mac=%s", s.Name, s.Index, s.Flags, s.MAC)
}

// snapInterface は実物のインターフェースの様子を取る。
func snapInterface(name string) ifSnap {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		if strings.Contains(err.Error(), "no such network interface") {
			return ifSnap{Name: name, Missing: true}
		}
		return ifSnap{Name: name, Err: err.Error()}
	}
	return ifSnap{Name: name, Index: ifi.Index, Flags: ifi.Flags.String(), MAC: ifi.HardwareAddr.String()}
}

// ifconfigDetail は `ifconfig 名前` の出力を 1 行にして返す (peer・状態・media が載る。読み取りだけ)。
func ifconfigDetail(name string) string {
	out, err := feth.Real.Ifconfig(name)
	out = strings.Join(strings.Fields(out), " ")
	if len(out) > 600 {
		out = out[:600] + "…"
	}
	if err != nil {
		return fmt.Sprintf("(失敗: %v) %s", err, out)
	}
	return out
}

// openBPF は実物の BPF を開いて搬送側に結び付ける。
func openBPF(ifname string) (frameDev, string, error) {
	h, err := bpf.Open(ifname)
	if err != nil {
		return nil, "", err
	}
	if err := h.Promisc(); err != nil {
		logf("bpf carrier BIOCPROMISC 失敗 (続行): %v", err)
	}
	return h, fmt.Sprintf("bpf=%s buflen=%d", h.Dev, h.BufLen()), nil
}

// dpConfig は dataPlane の組み立て。snap より下は、空なら実物・実時間を使う。
type dpConfig struct {
	carrierIf, hostIf string
	virtual           bool                             // feth と BPF を使わない (vserve)
	open              func() (frameDev, string, error) // デバイスを開いて搬送側に結び付ける。string は記録用の説明
	fatal             func(reason string)              // 回復をあきらめたときに 1 回だけ呼ぶ (実行を終わらせる)
	logf              func(format string, args ...any)
	snap              func(name string) ifSnap
	detail            func(name string) string
	now               func() time.Time
	sleep             func(d time.Duration)
}

// dpWriteFailRun は、書き込みの側を劣化とするまでの、連続した失敗の数。1 回の失敗 (バッファがいっぱいの ENOBUFS 等) では
// 劣化としない。
const dpWriteFailRun = 5

// dpWriteFlapLog は、書き込みの劣化と回復を記録に出す回数の上限 (それぞれ。出入りを繰り返す場合に記録を埋めない。
// 回数は状態 JSON の write_degraded_count で分かる)。
const dpWriteFlapLog = 5

// dataPlane は搬送側のデバイスを包み、外れたら付け直す。tunnel.FrameReader と FrameWriter として渡す。
// ReadFrames を呼ぶのは 1 つの goroutine (トンネルの読み取りループ)。WriteFrame・Close・doc は別の goroutine から呼ばれる。
type dataPlane struct {
	cfg dpConfig

	// devMu はデバイスの差し替えと閉じる操作を守る。書き込みは読み取り側のロックを持ったまま行うので、
	// 差し替え・閉じる操作は進行中の書き込みが終わるのを待つ (閉じた fd の番号が別の用途に使い回されたあとへ書かない)。
	devMu  sync.RWMutex
	dev    frameDev
	closed bool

	// writeFailing は「直前の書き込みが失敗している」(writeRun > 0)。成功した書き込みが、失敗が無い間は mu を取らずに
	// 済むように、mu の外から読む。
	writeFailing atomic.Bool

	mu           sync.Mutex
	state        string    // 読み取りと結び付けの側の状態 (書き込みの劣化は writeDown。全体の状態は overall)
	desc         string    // 今のデバイスの説明 (bpf=/dev/bpfN buflen=...)
	carrier      ifSnap    // 最後に結び付けたときの搬送側の様子
	host         ifSnap    // 同じく、ホスト側
	attempt      int       // 数え直してからの、付け直しの試行回数
	nextTry      time.Time // 次に付け直しを試みてよい時刻
	attachedAt   time.Time // 最後に結び付けた時刻
	lostAt       time.Time // 最後に外れた時刻
	readErrs     uint64
	writeErrs    uint64
	writeRun     int    // 続けて失敗している書き込みの数 (成功か付け直しで 0)
	writeDown    bool   // 書き込みの側が劣化している (writeRun が dpWriteFailRun に達した。成功か付け直しで解く)
	writeDowns   uint64 // 書き込みの側が劣化に入った回数
	reattachOK   uint64
	reattachFail uint64
	lastErr      string
	lastErrAt    time.Time
	failReason   string
	fatalOnce    sync.Once
}

// newDataPlane は最初のデバイスを開く。
func newDataPlane(cfg dpConfig) (*dataPlane, error) {
	if cfg.logf == nil {
		cfg.logf = logf
	}
	if cfg.snap == nil {
		cfg.snap = snapInterface
	}
	if cfg.now == nil {
		cfg.now = time.Now
	}
	if cfg.sleep == nil {
		cfg.sleep = time.Sleep
	}
	dev, desc, err := cfg.open()
	if err != nil {
		return nil, err
	}
	return &dataPlane{cfg: cfg, dev: dev, state: dpOK, desc: desc, attachedAt: cfg.now(),
		carrier: cfg.snap(cfg.carrierIf), host: cfg.snap(cfg.hostIf)}, nil
}

// describe は立ち上げの記録用 (デバイスと、結び付けたときの搬送側の ifindex)。
func (d *dataPlane) describe() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("%s carrier_if=%s carrier_ifindex=%d", d.desc, d.cfg.carrierIf, d.carrier.Index)
}

func (d *dataPlane) current() frameDev {
	d.devMu.RLock()
	defer d.devMu.RUnlock()
	if d.closed {
		return nil
	}
	return d.dev
}

// ReadFrames は搬送側から読む。BPF が外れている間と、あきらめたあとは、何も読まずに dpIdle 以内で戻る
// (エラーは返さない。経過は記録と状態 JSON に出す)。ENXIO 以外の失敗は、そのまま返す。
func (d *dataPlane) ReadFrames(fn func(frame []byte)) (int, error) {
	dev := d.current()
	if dev == nil { // 閉じたあと (終了の途中)。付け直しも進めない
		d.cfg.sleep(dpIdle)
		return 0, nil
	}
	d.mu.Lock()
	state := d.state
	d.mu.Unlock()
	switch state {
	case dpFailed:
		d.cfg.sleep(dpIdle)
		return 0, nil
	case dpRecovering:
		d.recoverStep()
		return 0, nil
	}
	n, err := dev.ReadFrames(fn)
	if err == nil {
		d.readOK()
		return n, nil
	}
	if d.current() == nil { // 読んでいる間に閉じられた (終了の途中)。失敗に数えない
		return n, nil
	}
	if errors.Is(err, syscall.ENXIO) {
		d.lost(err)
		d.recoverStep()
		return n, nil
	}
	d.mu.Lock()
	d.readErrs++
	d.lastErr, d.lastErrAt = "読み取り: "+err.Error(), d.cfg.now()
	d.state = dpError
	d.mu.Unlock()
	return n, err
}

// overall は全体の状態 (状態 JSON の dataplane.state)。読み取りの側が ok でも、書き込みの側が劣化していれば error。
// mu を持って呼ぶ。
func (d *dataPlane) overall() string {
	if d.state == dpOK && d.writeDown {
		return dpError
	}
	return d.state
}

// readOK は読み取りが通ったときの処理。解くのは読み取りの側の error だけで、書き込みの劣化 (writeDown) には触れない
// (読むものが無いだけの読み取りも「通った」に入るので、これで書き込みまで健全と見なすと、劣化が次の読み取りで消える)。
func (d *dataPlane) readOK() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == dpError {
		d.state = dpOK
		d.cfg.logf("データ面: 搬送側の読み取りが通るようになった (失敗は通算 %d 回)", d.readErrs)
	}
	if d.attempt > 0 && d.cfg.now().Sub(d.attachedAt) >= reattachStable {
		d.attempt = 0 // 付け直したあと安定して読めている。次に外れたら 1 回目から数える
	}
}

// lost は、BPF がインターフェースから外れたことを記録し、付け直しの待ちに入る。
func (d *dataPlane) lost(err error) {
	now := d.cfg.now()
	carrier, host := d.cfg.snap(d.cfg.carrierIf), d.cfg.snap(d.cfg.hostIf)
	d.mu.Lock()
	d.state = dpRecovering
	d.readErrs++
	d.lastErr, d.lastErrAt, d.lostAt = "読み取り: "+err.Error(), now, now
	if d.attempt < len(reattachDelays) {
		d.nextTry = now.Add(reattachDelays[d.attempt])
	}
	desc, was, wasHost, since, attempt := d.desc, d.carrier, d.host, now.Sub(d.attachedAt), d.attempt
	d.mu.Unlock()
	d.cfg.logf("データ面: 搬送側の読み取りが ENXIO (%v)。BPF がインターフェースから外れた。%s 結び付けてから %s、付け直しの試行はこれまで %d 回",
		err, desc, since.Round(time.Millisecond), attempt)
	d.cfg.logf("データ面: 結び付けたとき: %s / %s", was, wasHost)
	d.cfg.logf("データ面: 今: %s / %s", carrier, host)
	if !carrier.Missing && carrier.Err == "" && carrier.Index != was.Index {
		d.cfg.logf("データ面: 搬送側の ifindex が %d → %d に変わっている (同じ名前で作り直された)", was.Index, carrier.Index)
	}
	if d.cfg.detail != nil {
		for _, n := range []string{d.cfg.carrierIf, d.cfg.hostIf} {
			d.cfg.logf("データ面: ifconfig %s: %s", n, d.cfg.detail(n))
		}
	}
}

// recoverStep は付け直しを 1 回だけ進める。まだ待ち時間なら、dpIdle 以内だけ待って戻る。
func (d *dataPlane) recoverStep() {
	now := d.cfg.now()
	d.mu.Lock()
	wait, attempt := d.nextTry.Sub(now), d.attempt
	d.mu.Unlock()
	if attempt >= len(reattachDelays) {
		d.fail(fmt.Sprintf("BPF の付け直しを %d 回試みたが、%s 以上続けて読める状態に戻らない", attempt, reattachStable))
		return
	}
	if wait > 0 {
		d.cfg.sleep(min(wait, dpIdle))
		return
	}
	carrier, host := d.cfg.snap(d.cfg.carrierIf), d.cfg.snap(d.cfg.hostIf)
	for _, s := range []ifSnap{carrier, host} {
		if s.Missing {
			d.fail(fmt.Sprintf("インターフェース %s が無くなっている (BPF の付け直しでは戻らない。feth の対の作り直しが要る)", s.Name))
			return
		}
	}
	attempt++
	dev, desc, err := d.cfg.open()
	if err != nil {
		d.mu.Lock()
		d.attempt = attempt
		d.reattachFail++
		d.lastErr, d.lastErrAt = "付け直し: "+err.Error(), now
		last := attempt >= len(reattachDelays)
		if !last {
			d.nextTry = now.Add(reattachDelays[attempt])
		}
		d.mu.Unlock()
		if last {
			d.cfg.logf("データ面: 付け直し %d/%d 回目 失敗: %v (今: %s)", attempt, len(reattachDelays), err, carrier)
			d.fail(fmt.Sprintf("BPF の付け直しを %d 回試みて、すべて失敗した (最後の理由: %v)", attempt, err))
			return
		}
		d.cfg.logf("データ面: 付け直し %d/%d 回目 失敗: %v (今: %s)。%s 後にもう一度試みる", attempt, len(reattachDelays), err, carrier, reattachDelays[attempt])
		return
	}
	d.devMu.Lock()
	if d.closed { // 付け直している間に終了が始まった
		d.devMu.Unlock()
		dev.Close()
		return
	}
	old := d.dev
	d.dev = dev
	// 書き込みの失敗の数え上げは、古いデバイスのもの。新しいデバイスでは数え直す (まだ書けないなら、また数が積もる)。
	// 数え直しは、差し替えと同じ devMu の書き込み側の中で済ませる: ここを出た瞬間から新しいデバイスへの書き込みが
	// 通り始めるので、外に出てから数え直すと、その間に新しいデバイスで起きた失敗 (劣化に入った状態も) を消してしまう。
	// 古いデバイスへの書き込みは、結果の計上まで devMu の読み取り側の中で終えている (WriteFrame) ので、ここより後に
	// 遅れて計上されることも無い。ロックの順は devMu → mu (逆順に取る所は無い)。
	d.mu.Lock()
	d.writeRun, d.writeDown = 0, false
	d.writeFailing.Store(false)
	d.mu.Unlock()
	d.devMu.Unlock()
	if old != nil {
		old.Close()
	}
	d.mu.Lock()
	d.state, d.desc, d.attempt, d.attachedAt = dpOK, desc, attempt, now
	d.carrier, d.host = carrier, host
	d.reattachOK++
	down := now.Sub(d.lostAt)
	d.mu.Unlock()
	d.cfg.logf("データ面: 付け直し %d/%d 回目 成功: %s / %s / %s (読み取りが止まっていた時間 %s)", attempt, len(reattachDelays), desc, carrier, host, down.Round(time.Millisecond))
}

// fail は回復をあきらめる。状態を failed にして、実行を終わらせる (1 回だけ)。
func (d *dataPlane) fail(reason string) {
	d.mu.Lock()
	d.state, d.failReason = dpFailed, reason
	d.mu.Unlock()
	d.fatalOnce.Do(func() {
		d.cfg.logf("データ面: 回復できない: %s。この実行を終わらせる (feth の対は、起動の手順で作り直す)", reason)
		if d.cfg.fatal != nil {
			d.cfg.fatal(reason)
		}
	})
}

// failed は、回復をあきらめた理由を返す (あきらめていなければ空)。
func (d *dataPlane) failed() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.failReason
}

// errDataPlaneClosed は、閉じたあとの書き込み。
var errDataPlaneClosed = errors.New("搬送側は閉じている")

// dpWriteErrLog は、書き込みの失敗を記録に出す回数の上限 (回数は状態 JSON と stats の inj_err で分かる)。
const dpWriteErrLog = 3

// WriteFrame は搬送側へフレームを注入する。失敗は数えて返す。付け直しは読み取りの側が行う
// (読み取りは 200ms ごとに戻るので、外れたことにはそちらが先に気付く)。
// 失敗が dpWriteFailRun 回続いたら書き込みの側を劣化とし、成功で解く (読み取りの側の状態とは別 → ファイル冒頭)。
func (d *dataPlane) WriteFrame(frame []byte) error {
	// 結果の計上までを devMu (読み取り側) の中で行う。デバイスの差し替え (recoverStep) は devMu の書き込み側を取るので、
	// 古いデバイスへの書き込みの結果は、差し替えより前に計上が終わる。差し替えのあとで遅れて計上され、新しいデバイスの
	// 数え上げに混ざることは無い。
	d.devMu.RLock()
	var err error
	closed := d.closed || d.dev == nil
	if closed {
		err = errDataPlaneClosed
	} else {
		err = d.dev.WriteFrame(frame)
	}
	if err == nil {
		var note string
		if d.writeFailing.Load() {
			note = d.writeOK()
		}
		d.devMu.RUnlock()
		if note != "" {
			d.cfg.logf("%s", note)
		}
		return nil
	}
	d.mu.Lock()
	d.writeErrs++
	n := d.writeErrs
	d.lastErr, d.lastErrAt = "書き込み: "+err.Error(), d.cfg.now()
	degraded, downs := false, uint64(0)
	if !closed { // 閉じたあと (終了の途中) の書き込みは、搬送側の劣化には数えない
		d.writeRun++
		d.writeFailing.Store(true)
		if d.writeRun >= dpWriteFailRun && !d.writeDown {
			d.writeDown, degraded = true, true
			d.writeDowns++
			downs = d.writeDowns
		}
	}
	d.mu.Unlock()
	d.devMu.RUnlock()
	if n <= dpWriteErrLog {
		d.cfg.logf("データ面: 搬送側への書き込みに失敗 (%d 回目。記録に出すのは %d 回まで): %v", n, dpWriteErrLog, err)
	}
	if degraded && downs <= dpWriteFlapLog {
		d.cfg.logf("データ面: 搬送側への書き込みが %d 回続けて失敗した (%v)。相手から届いたフレームをホスト側へ渡せていない。次に書き込みが通るまで、データ面を error とする (%d 回目。記録に出すのは %d 回まで)",
			dpWriteFailRun, err, downs, dpWriteFlapLog)
	}
	return err
}

// writeOK は、失敗のあとで書き込みが通ったときの処理。書き込みの側の劣化を解く (読み取りの側の状態には触れない)。
// devMu (読み取り側) を持って呼ぶ。記録に出す文があれば返す (呼び出し側が、ロックを放してから出す)。
func (d *dataPlane) writeOK() (note string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	run, was, downs, total := d.writeRun, d.writeDown, d.writeDowns, d.writeErrs
	d.writeRun, d.writeDown = 0, false
	d.writeFailing.Store(false)
	if was && downs <= dpWriteFlapLog {
		return fmt.Sprintf("データ面: 搬送側への書き込みが通るようになった (続けて失敗 %d 回、失敗は通算 %d 回)", run, total)
	}
	return ""
}

// Close はデバイスを閉じる。以後、付け直しは行わない。
func (d *dataPlane) Close() error {
	d.devMu.Lock()
	defer d.devMu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	if d.dev == nil {
		return nil
	}
	return d.dev.Close()
}

// kdrop は BPF のバッファあふれによる取りこぼしの数 (今のデバイスを開いてからの数。BPF でなければ 0)。
func (d *dataPlane) kdrop() uint32 {
	d.devMu.RLock()
	defer d.devMu.RUnlock()
	if s, ok := d.dev.(interface {
		Stats() (recv, drop uint32, err error)
	}); ok && !d.closed {
		_, drop, _ := s.Stats()
		return drop
	}
	return 0
}

// dataPlaneDoc は状態 JSON の dataplane: 搬送側 (feth + BPF) の読み書きの健全性。
// established (鍵がある) とは別に見る: 鍵の交換は UDP だけで進むので、established でも、ここが ok でなければ何も運べていない。
type dataPlaneDoc struct {
	// State は全体の状態: ok / recovering / error / failed (dpOK ほか)。error は、読み取りが失敗し続けているか、
	// 書き込みの側が劣化している (WriteState が error)。
	State   string `json:"state"`
	Virtual bool   `json:"virtual,omitempty"` // feth と BPF を使わない実行 (vserve)
	Device  string `json:"device"`            // 今のデバイス (bpf=/dev/bpfN buflen=...)
	// CarrierIfindex は、最後に結び付けたときの搬送側の ifindex。
	CarrierIfindex  int    `json:"carrier_ifindex"`
	AttachedAt      string `json:"attached_at"`       // 最後に結び付けた時刻
	ReadErrorCount  uint64 `json:"read_error_count"`  // 読み取りの失敗 (ENXIO を含む)
	WriteErrorCount uint64 `json:"write_error_count"` // 書き込み (注入) の失敗
	// WriteState は書き込みの側の今の状態: ok / error (続けて dpWriteFailRun 回失敗した。次に書き込みが通るまで error)。
	// 古い版が書いた状態 JSON には無い (空)。
	WriteState         string `json:"write_state"`
	WriteFailRun       int    `json:"write_fail_run"`          // 今、続けて失敗している書き込みの数 (成功で 0)
	WriteDegradedCount uint64 `json:"write_degraded_count"`    // 書き込みの側が劣化に入った回数
	ReattachCount      uint64 `json:"reattach_count"`          // BPF の付け直しに成功した回数
	ReattachFailCount  uint64 `json:"reattach_fail_count"`     // 付け直しに失敗した回数
	LastError          string `json:"last_error,omitempty"`    // 最後の失敗 (読み取り・書き込み・付け直しを先頭に付ける)
	LastErrorAt        string `json:"last_error_at,omitempty"` // その時刻
	FailReason         string `json:"fail_reason,omitempty"`   // state が failed のときの、あきらめた理由
}

func (d *dataPlane) doc() *dataPlaneDoc {
	d.mu.Lock()
	defer d.mu.Unlock()
	doc := &dataPlaneDoc{
		State: d.overall(), WriteState: dpOK, WriteFailRun: d.writeRun, WriteDegradedCount: d.writeDowns, Virtual: d.cfg.virtual, Device: d.desc, CarrierIfindex: d.carrier.Index,
		AttachedAt:     d.attachedAt.Format(time.RFC3339),
		ReadErrorCount: d.readErrs, WriteErrorCount: d.writeErrs, ReattachCount: d.reattachOK, ReattachFailCount: d.reattachFail,
		LastError: d.lastErr, FailReason: d.failReason,
	}
	if d.writeDown {
		doc.WriteState = dpError
	}
	if !d.lastErrAt.IsZero() {
		doc.LastErrorAt = d.lastErrAt.Format(time.RFC3339)
	}
	return doc
}

// line は stats の行に足す項目。
func (d *dataPlane) line() string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return fmt.Sprintf("dp=%s dp_read_err=%d dp_write_err=%d dp_write_run=%d dp_reattach=%d dp_reattach_fail=%d", d.overall(), d.readErrs, d.writeErrs, d.writeRun, d.reattachOK, d.reattachFail)
}

// ---------------------------------------------------------------- 仮想の実行 (vserve) 用

// nopCloseDev は、閉じる必要のない仮想の相手 (vhost) を frameDev にする。
type nopCloseDev struct {
	rd interface {
		ReadFrames(fn func(frame []byte)) (int, error)
	}
	wr interface{ WriteFrame(frame []byte) error }
}

func (n nopCloseDev) ReadFrames(fn func(frame []byte)) (int, error) { return n.rd.ReadFrames(fn) }
func (n nopCloseDev) WriteFrame(frame []byte) error                 { return n.wr.WriteFrame(frame) }
func (nopCloseDev) Close() error                                    { return nil }

// dpFault は vserve の試験用の故障: 開いてから after たったデバイスが、読み書きに ENXIO を返すようになる
// (実機で起きた「BPF がインターフェースから外れた」の代役)。開き直したデバイスは故障しない。
type dpFault struct {
	after    time.Duration
	noReopen bool // 開き直しも失敗させる (回復できない場合)
	missing  bool // 故障のあと、搬送側のインターフェースが無いことにする
	tripped  sync.Once
	trippedC chan struct{}
}

// parseFault は -fault の値を読む: enxio@時間[,noreopen][,missing]
func parseFault(spec string) (*dpFault, error) {
	parts := strings.Split(spec, ",")
	after, ok := strings.CutPrefix(parts[0], "enxio@")
	if !ok {
		return nil, fmt.Errorf("-fault %q は enxio@時間[,noreopen][,missing] の形でない", spec)
	}
	d, err := time.ParseDuration(after)
	if err != nil || d <= 0 {
		return nil, fmt.Errorf("-fault %q の時間を読めない", spec)
	}
	f := &dpFault{after: d, trippedC: make(chan struct{})}
	for _, p := range parts[1:] {
		switch p {
		case "noreopen":
			f.noReopen = true
		case "missing":
			f.missing = true
		default:
			return nil, fmt.Errorf("-fault %q の %q が分からない", spec, p)
		}
	}
	return f, nil
}

// faultDev は、opened から after たつと ENXIO を返すデバイス。
type faultDev struct {
	frameDev
	f      *dpFault
	opened time.Time
}

func (d *faultDev) dead() bool {
	if time.Since(d.opened) < d.f.after {
		return false
	}
	d.f.tripped.Do(func() { close(d.f.trippedC) })
	return true
}

func (d *faultDev) ReadFrames(fn func(frame []byte)) (int, error) {
	if d.dead() {
		return 0, syscall.ENXIO
	}
	return d.frameDev.ReadFrames(fn)
}

func (d *faultDev) WriteFrame(frame []byte) error {
	if d.dead() {
		return syscall.ENXIO
	}
	return d.frameDev.WriteFrame(frame)
}

// wrap は、dev を開く関数と、インターフェースの様子を返す関数に、故障を仕込む。
func (f *dpFault) wrap(dev frameDev, carrierIf string) (open func() (frameDev, string, error), snap func(string) ifSnap) {
	first := true
	open = func() (frameDev, string, error) {
		if first {
			first = false
			return &faultDev{frameDev: dev, f: f, opened: time.Now()}, "virtual(fault)", nil
		}
		if f.noReopen {
			return nil, "", fmt.Errorf("virtual (%s) BIOCSETIF: %w", carrierIf, syscall.ENXIO)
		}
		return dev, "virtual(reopened)", nil
	}
	snap = func(name string) ifSnap {
		select {
		case <-f.trippedC:
			if f.missing && name == carrierIf {
				return ifSnap{Name: name, Missing: true}
			}
			return ifSnap{Name: name, Index: 2, Flags: "up", MAC: "virtual"}
		default:
			return ifSnap{Name: name, Index: 1, Flags: "up", MAC: "virtual"}
		}
	}
	return open, snap
}
