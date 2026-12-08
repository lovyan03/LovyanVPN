package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/tunnel"
)

// fakeDev は搬送側のデバイスの代役。in に入れたフレームが読め、書き込みは wrote にたまる。
// kill を呼ぶと、以後の読み書きは killErr (既定は ENXIO) を返す = BPF がインターフェースから外れた状態。
type fakeDev struct {
	name string
	in   chan []byte

	mu      sync.Mutex
	wrote   [][]byte
	killErr error
	wrErr   error // 設定している間、書き込みだけがこれで失敗する (読み取りは通る)
	closed  bool
	readErr []error // 次の読み取りから順に 1 回ずつ返す失敗
}

func newFakeDev(name string) *fakeDev { return &fakeDev{name: name, in: make(chan []byte, 64)} }

func (d *fakeDev) kill() { d.mu.Lock(); d.killErr = syscall.ENXIO; d.mu.Unlock() }

// failWrites は、書き込みだけを err で失敗させる (nil で元に戻す)。
func (d *fakeDev) failWrites(err error) { d.mu.Lock(); d.wrErr = err; d.mu.Unlock() }

func (d *fakeDev) ReadFrames(fn func([]byte)) (int, error) {
	d.mu.Lock()
	err := d.killErr
	if err == nil && len(d.readErr) > 0 {
		err, d.readErr = d.readErr[0], d.readErr[1:]
	}
	d.mu.Unlock()
	if err != nil {
		return 0, err
	}
	select {
	case f := <-d.in:
		fn(f)
		return 1, nil
	case <-time.After(5 * time.Millisecond):
		return 0, nil
	}
}

func (d *fakeDev) WriteFrame(f []byte) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.killErr != nil {
		return d.killErr
	}
	if d.closed {
		return errors.New("閉じたデバイスへ書いた")
	}
	if d.wrErr != nil {
		return d.wrErr
	}
	d.wrote = append(d.wrote, append([]byte(nil), f...))
	return nil
}

func (d *fakeDev) Close() error { d.mu.Lock(); d.closed = true; d.mu.Unlock(); return nil }

func (d *fakeDev) state() (wrote int, closed bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.wrote), d.closed
}

// dpHarness は dataPlane を、代役のデバイス・時計・インターフェースで組み立てる。
type dpHarness struct {
	t       *testing.T
	mu      sync.Mutex
	now     time.Time
	devs    []*fakeDev      // 開いた順
	openAt  []time.Duration // 開こうとした時刻 (始めからの経過。失敗した回も含む)
	openErr []error         // 2 回目以降の「開く」が、順に 1 回ずつ返す失敗 (nil は成功)
	openAll error           // 設定すると、2 回目以降の「開く」は必ずこれで失敗する
	snaps   map[string]ifSnap
	logs    []string
	fatal   []string
	start   time.Time
	dp      *dataPlane
}

func newDPHarness(t *testing.T) *dpHarness {
	h := &dpHarness{t: t, now: time.Unix(1_800_000_000, 0), snaps: map[string]ifSnap{
		"feth1200": {Name: "feth1200", Index: 31, Flags: "up|broadcast", MAC: "02:6f:76:00:00:02"},
		"feth1100": {Name: "feth1100", Index: 30, Flags: "up|broadcast", MAC: "02:6f:76:00:00:01"},
	}}
	h.start = h.now
	dp, err := newDataPlane(dpConfig{
		carrierIf: "feth1200", hostIf: "feth1100",
		open: func() (frameDev, string, error) {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.openAt = append(h.openAt, h.now.Sub(h.start))
			if len(h.devs) > 0 { // 最初の 1 回は必ず成功させる
				if h.openAll != nil {
					return nil, "", h.openAll
				}
				if len(h.openErr) > 0 {
					err := h.openErr[0]
					h.openErr = h.openErr[1:]
					if err != nil {
						return nil, "", err
					}
				}
			}
			d := newFakeDev(fmt.Sprintf("/dev/bpf%d", len(h.devs)+1))
			h.devs = append(h.devs, d)
			return d, "bpf=" + d.name + " buflen=524288", nil
		},
		fatal: func(reason string) { h.mu.Lock(); h.fatal = append(h.fatal, reason); h.mu.Unlock() },
		logf: func(format string, args ...any) {
			h.mu.Lock()
			h.logs = append(h.logs, fmt.Sprintf(format, args...))
			h.mu.Unlock()
		},
		snap:   func(name string) ifSnap { h.mu.Lock(); defer h.mu.Unlock(); return h.snaps[name] },
		detail: func(name string) string { return name + ": flags=8863<UP> peer: x" },
		now:    func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now },
		sleep:  func(d time.Duration) { h.mu.Lock(); h.now = h.now.Add(d); h.mu.Unlock() },
	})
	if err != nil {
		t.Fatal(err)
	}
	h.dp = dp
	return h
}

func (h *dpHarness) advance(d time.Duration) { h.mu.Lock(); h.now = h.now.Add(d); h.mu.Unlock() }
func (h *dpHarness) dev(i int) *fakeDev      { h.mu.Lock(); defer h.mu.Unlock(); return h.devs[i] }
func (h *dpHarness) log() string             { h.mu.Lock(); defer h.mu.Unlock(); return strings.Join(h.logs, "\n") }
func (h *dpHarness) fatals() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.fatal...)
}
func (h *dpHarness) opens() []time.Duration {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]time.Duration(nil), h.openAt...)
}

// read は ReadFrames を 1 回呼び、エラーが返らないことを確かめて、読めたフレームを返す。
func (h *dpHarness) read() [][]byte {
	h.t.Helper()
	var got [][]byte
	if _, err := h.dp.ReadFrames(func(f []byte) { got = append(got, append([]byte(nil), f...)) }); err != nil {
		h.t.Fatalf("ReadFrames がエラーを返した: %v", err)
	}
	return got
}

// spin は cond が成り立つまで ReadFrames を回す (上限つき)。
func (h *dpHarness) spin(what string, cond func() bool) {
	h.t.Helper()
	for i := 0; i < 500; i++ {
		if cond() {
			return
		}
		h.read()
	}
	h.t.Fatalf("%s にならない: state=%s\n%s", what, h.dp.doc().State, h.log())
}

// 実機で起きた形: 読み取りが ENXIO → インターフェースは在る → 開き直して結び付け直す → 読み書きが新しいデバイスで続く。
func TestDataPlaneReattachAfterENXIO(t *testing.T) {
	h := newDPHarness(t)
	h.dev(0).in <- []byte("before")
	if got := h.read(); len(got) != 1 || string(got[0]) != "before" {
		t.Fatalf("外れる前の読み取り: %q", got)
	}
	if err := h.dp.WriteFrame([]byte("w1")); err != nil {
		t.Fatal(err)
	}
	if d := h.dp.doc(); d.State != dpOK || d.ReadErrorCount != 0 || d.CarrierIfindex != 31 || d.Device != "bpf=/dev/bpf1 buflen=524288" {
		t.Fatalf("外れる前の状態: %+v", d)
	}

	// 外れる。搬送側は同じ名前で作り直されていた (ifindex が変わった) ことにする
	h.dev(0).kill()
	h.mu.Lock()
	h.snaps["feth1200"] = ifSnap{Name: "feth1200", Index: 44, Flags: "up|broadcast", MAC: "02:6f:76:00:00:02"}
	h.mu.Unlock()
	if got := h.read(); len(got) != 0 { // ENXIO を受けた呼び出しの中で、1 回目の付け直しまで進む (エラーは返さない)
		t.Fatalf("%q", got)
	}
	d := h.dp.doc()
	if d.State != dpOK || d.ReattachCount != 1 || d.ReattachFailCount != 0 || d.ReadErrorCount != 1 || d.CarrierIfindex != 44 ||
		d.Device != "bpf=/dev/bpf2 buflen=524288" || !strings.Contains(d.LastError, "device not configured") || d.LastErrorAt == "" {
		t.Fatalf("付け直したあとの状態: %+v", d)
	}
	if _, closed := h.dev(0).state(); !closed {
		t.Fatal("外れた古いデバイスを閉じていない")
	}
	// 読み書きは新しいデバイスで続く
	h.dev(1).in <- []byte("after")
	if got := h.read(); len(got) != 1 || string(got[0]) != "after" {
		t.Fatalf("付け直したあとの読み取り: %q", got)
	}
	if err := h.dp.WriteFrame([]byte("w2")); err != nil {
		t.Fatal(err)
	}
	if n0, _ := h.dev(0).state(); n0 != 1 {
		t.Fatalf("古いデバイスへの書き込み %d 件 (外れる前の 1 件だけのはず)", n0)
	}
	if n1, _ := h.dev(1).state(); n1 != 1 {
		t.Fatalf("新しいデバイスへの書き込み %d 件", n1)
	}
	// 記録に、原因を特定する手がかりが残る: 結び付けたときと今の ifindex・フラグ・MAC、ifconfig の出力、付け直しの結果
	log := h.log()
	for _, want := range []string{
		"ENXIO (device not configured)", "bpf=/dev/bpf1",
		"結び付けたとき: feth1200 ifindex=31 flags=up|broadcast mac=02:6f:76:00:00:02 / feth1100 ifindex=30",
		"今: feth1200 ifindex=44", "ifindex が 31 → 44 に変わっている",
		"ifconfig feth1200: feth1200: flags=8863<UP> peer: x", "ifconfig feth1100:",
		"付け直し 1/6 回目 成功: bpf=/dev/bpf2 buflen=524288 / feth1200 ifindex=44",
	} {
		if !strings.Contains(log, want) {
			t.Errorf("記録に %q が無い:\n%s", want, log)
		}
	}
	if f := h.fatals(); len(f) != 0 || h.dp.failed() != "" {
		t.Fatalf("回復したのに、あきらめた: %v", f)
	}
	if line := h.dp.line(); line != "dp=ok dp_read_err=1 dp_write_err=0 dp_write_run=0 dp_reattach=1 dp_reattach_fail=0" {
		t.Fatalf("stats の項目: %s", line)
	}
}

// 付け直しが失敗する間は、決めた間隔で、決めた回数まで試みる。途中で成功すれば回復する。
func TestDataPlaneReattachSchedule(t *testing.T) {
	h := newDPHarness(t)
	busy := fmt.Errorf("/dev/bpf9 (feth1200) BIOCSETIF: %w", syscall.ENXIO)
	h.openErr = []error{busy, busy, busy, nil} // 付け直しの 1〜3 回目は失敗、4 回目で成功
	h.dev(0).kill()
	h.read()
	if d := h.dp.doc(); d.State != dpRecovering || d.ReattachFailCount != 1 || !strings.HasPrefix(d.LastError, "付け直し: ") {
		t.Fatalf("1 回目の失敗のあと: %+v", d)
	}
	// 待っている間に書き込むと失敗し、数に入る (古いデバイスは外れたまま)
	if err := h.dp.WriteFrame([]byte("x")); !errors.Is(err, syscall.ENXIO) {
		t.Fatalf("回復の途中の書き込み: %v", err)
	}
	h.spin("回復", func() bool { return h.dp.doc().State == dpOK })
	// 開こうとした時刻: 最初 (0)、付け直し 1 回目 (すぐ)、以後 200ms・500ms・1s の待ちのあと
	want := []time.Duration{0, 0, 200 * time.Millisecond, 700 * time.Millisecond, 1700 * time.Millisecond}
	if got := h.opens(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("付け直しの時刻 %v (想定 %v)", got, want)
	}
	if d := h.dp.doc(); d.ReattachCount != 1 || d.ReattachFailCount != 3 || d.WriteErrorCount != 1 || d.ReadErrorCount != 1 {
		t.Fatalf("回復したあとの数: %+v", d)
	}
	if !strings.Contains(h.log(), "付け直し 2/6 回目 失敗") || !strings.Contains(h.log(), "500ms 後にもう一度試みる") || !strings.Contains(h.log(), "付け直し 4/6 回目 成功") {
		t.Fatalf("記録:\n%s", h.log())
	}
}

// 上限まで試みて回復しなければ、あきらめて実行を終わらせる (1 回だけ)。以後の読み取りはエラーを返さず、何もしない。
func TestDataPlaneGivesUpAfterLimit(t *testing.T) {
	h := newDPHarness(t)
	h.openAll = fmt.Errorf("/dev/bpf9 (feth1200) BIOCSETIF: %w", syscall.ENXIO)
	h.dev(0).kill()
	h.spin("あきらめ", func() bool { return h.dp.doc().State == dpFailed })
	want := []time.Duration{0, 0, 200 * time.Millisecond, 700 * time.Millisecond, 1700 * time.Millisecond, 3700 * time.Millisecond, 7700 * time.Millisecond}
	if got := h.opens(); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("付け直しの時刻 %v (想定 %v)", got, want)
	}
	for i := 0; i < 20; i++ {
		h.read()
	}
	if got := h.opens(); len(got) != len(want) {
		t.Fatalf("あきらめたあとも開こうとした: %v", got)
	}
	f := h.fatals()
	if len(f) != 1 || !strings.Contains(f[0], "6 回試みて、すべて失敗した") || h.dp.failed() != f[0] {
		t.Fatalf("終わらせる呼び出し: %v / %q", f, h.dp.failed())
	}
	if d := h.dp.doc(); d.ReattachFailCount != 6 || d.ReattachCount != 0 || d.FailReason != f[0] {
		t.Fatalf("あきらめたあとの状態: %+v", d)
	}
	if !strings.Contains(h.log(), "回復できない") || !strings.Contains(h.log(), "この実行を終わらせる") {
		t.Fatalf("記録:\n%s", h.log())
	}
}

// インターフェースが無くなっていたら、BPF の付け直しでは戻らない。開こうとせずに、すぐあきらめる。
func TestDataPlaneGivesUpWhenInterfaceIsGone(t *testing.T) {
	for _, gone := range []string{"feth1200", "feth1100"} {
		t.Run(gone, func(t *testing.T) {
			h := newDPHarness(t)
			h.mu.Lock()
			h.snaps[gone] = ifSnap{Name: gone, Missing: true}
			h.mu.Unlock()
			h.dev(0).kill()
			h.read()
			f := h.fatals()
			if len(f) != 1 || !strings.Contains(f[0], gone+" が無くなっている") || h.dp.doc().State != dpFailed {
				t.Fatalf("あきらめていない: %v state=%s", f, h.dp.doc().State)
			}
			if got := h.opens(); len(got) != 1 {
				t.Fatalf("無いインターフェースに付け直そうとした: %v", got)
			}
			if !strings.Contains(h.log(), "今: ") || !strings.Contains(h.log(), gone+"=無い") {
				t.Fatalf("記録に、無いことが出ていない:\n%s", h.log())
			}
		})
	}
	// 在るかどうかを調べられなかっただけなら、あきらめずに付け直しを試みる
	h := newDPHarness(t)
	h.mu.Lock()
	h.snaps["feth1200"] = ifSnap{Name: "feth1200", Err: "route ip+net: sysctl: no buffer space"}
	h.mu.Unlock()
	h.dev(0).kill()
	h.read()
	if d := h.dp.doc(); d.State != dpOK || d.ReattachCount != 1 {
		t.Fatalf("調べられなかっただけで、付け直さなかった: %+v", d)
	}
}

// 付け直してもすぐ外れることを繰り返す場合も、際限なくは続けない。安定して読めた時間があれば、数え直す。
func TestDataPlaneFlappingIsBounded(t *testing.T) {
	h := newDPHarness(t)
	for i := 0; h.dp.doc().State != dpFailed; i++ {
		if i > 50 {
			t.Fatalf("外れては付け直すことを繰り返し続けた: %+v", h.dp.doc())
		}
		h.dev(len(h.devs) - 1).kill()
		h.read() // ここで外れたことに気付く
		h.spin("付け直しかあきらめ", func() bool { s := h.dp.doc().State; return s == dpOK || s == dpFailed })
	}
	d := h.dp.doc()
	if d.ReattachCount != uint64(len(reattachDelays)) || len(h.fatals()) != 1 || !strings.Contains(d.FailReason, "続けて読める状態に戻らない") {
		t.Fatalf("あきらめるまでの付け直し %d 回 (想定 %d 回): %+v", d.ReattachCount, len(reattachDelays), d)
	}

	// 付け直しのたびに reattachStable 以上読めていれば、何度外れても 1 回目から数える
	h = newDPHarness(t)
	for i := 0; i < 3*len(reattachDelays); i++ {
		h.dev(i).kill()
		h.read()
		h.spin("付け直し", func() bool { return h.dp.doc().State == dpOK })
		h.advance(reattachStable)
		h.read() // 安定して読めた
	}
	if d := h.dp.doc(); d.State != dpOK || d.ReattachCount != uint64(3*len(reattachDelays)) || len(h.fatals()) != 0 {
		t.Fatalf("安定して読めていたのに、あきらめた: %+v %v", d, h.fatals())
	}
	if n := strings.Count(h.log(), "付け直し 1/6 回目 成功"); n != 3*len(reattachDelays) {
		t.Fatalf("数え直していない (1 回目としての成功 %d 回):\n%s", n, h.log())
	}
}

// ENXIO 以外の読み取りの失敗は、そのまま返す (付け直さない)。状態は error になり、読めたら ok に戻る。
func TestDataPlaneOtherReadErrors(t *testing.T) {
	h := newDPHarness(t)
	h.dev(0).mu.Lock()
	h.dev(0).readErr = []error{syscall.EIO, syscall.EIO}
	h.dev(0).mu.Unlock()
	for i := 0; i < 2; i++ {
		if _, err := h.dp.ReadFrames(func([]byte) {}); !errors.Is(err, syscall.EIO) {
			t.Fatalf("err=%v", err)
		}
	}
	if d := h.dp.doc(); d.State != dpError || d.ReadErrorCount != 2 || d.ReattachCount != 0 || !strings.Contains(d.LastError, "input/output error") {
		t.Fatalf("読み取りの失敗のあと: %+v", d)
	}
	h.read()
	if d := h.dp.doc(); d.State != dpOK || d.ReadErrorCount != 2 || len(h.opens()) != 1 {
		t.Fatalf("読めたあと: %+v", d)
	}
	if !strings.Contains(h.log(), "読み取りが通るようになった") {
		t.Fatalf("記録:\n%s", h.log())
	}
	// 書き込みの失敗は数えるが、記録に出すのは最初の数回だけ
	h.dev(0).mu.Lock()
	h.dev(0).closed = true
	h.dev(0).mu.Unlock()
	for i := 0; i < 10; i++ {
		if h.dp.WriteFrame([]byte("x")) == nil {
			t.Fatal("失敗が返らない")
		}
	}
	if d := h.dp.doc(); d.WriteErrorCount != 10 || !strings.HasPrefix(d.LastError, "書き込み: ") {
		t.Fatalf("書き込みの失敗のあと: %+v", d)
	}
	if n := strings.Count(h.log(), "書き込みに失敗"); n != dpWriteErrLog {
		t.Fatalf("書き込みの失敗の記録 %d 行 (想定 %d 行)", n, dpWriteErrLog)
	}
}

// 閉じたあとは、開き直さない・エラーを返さない (終了の途中の読み取りを、故障と数えない)。
func TestDataPlaneClose(t *testing.T) {
	h := newDPHarness(t)
	if err := h.dp.Close(); err != nil {
		t.Fatal(err)
	}
	if _, closed := h.dev(0).state(); !closed {
		t.Fatal("デバイスを閉じていない")
	}
	h.dev(0).kill() // 閉じた fd の読み取りは失敗する
	for i := 0; i < 5; i++ {
		h.read()
	}
	if d := h.dp.doc(); d.State != dpOK || d.ReadErrorCount != 0 || len(h.opens()) != 1 || len(h.fatals()) != 0 {
		t.Fatalf("閉じたあとに故障として扱った: %+v opens=%v", d, h.opens())
	}
	if err := h.dp.WriteFrame([]byte("x")); !errors.Is(err, errDataPlaneClosed) {
		t.Fatalf("閉じたあとの書き込み: %v", err)
	}
	if err := h.dp.Close(); err != nil {
		t.Fatal(err)
	}

	// 付け直しの待ちの途中で閉じた場合: 以後は開こうとしない
	h = newDPHarness(t)
	h.openErr = []error{syscall.EBUSY}
	h.dev(0).kill()
	h.read() // 1 回目の付け直しは失敗。待ちに入る
	h.dp.Close()
	before := len(h.opens())
	for i := 0; i < 10; i++ {
		h.read()
	}
	if got := len(h.opens()); got != before || len(h.fatals()) != 0 {
		t.Fatalf("閉じたあとに開こうとした (%d → %d 回) か、あきらめた %v", before, got, h.fatals())
	}
}

// 読み取り側が付け直している間も、別の goroutine からの書き込みと状態の読み出しが安全なこと (-race で確かめる)。
func TestDataPlaneConcurrentWriteDuringReattach(t *testing.T) {
	var mu sync.Mutex
	var devs []*fakeDev
	dp, err := newDataPlane(dpConfig{
		carrierIf: "c", hostIf: "h",
		open: func() (frameDev, string, error) {
			mu.Lock()
			defer mu.Unlock()
			d := newFakeDev(fmt.Sprint("dev", len(devs)))
			devs = append(devs, d)
			return d, d.name, nil
		},
		logf:  func(string, ...any) {},
		snap:  func(name string) ifSnap { return ifSnap{Name: name, Index: 1} },
		sleep: func(time.Duration) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // 書き手
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				dp.WriteFrame([]byte("frame"))
				dp.doc()
				dp.kdrop()
			}
		}
	}()
	go func() { // 読み手 (付け直しもここで起きる)
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				dp.ReadFrames(func([]byte) {})
			}
		}
	}()
	// 安定して読めた扱いにして数え直させながら、何度も外す
	for i := 0; i < 20; i++ {
		time.Sleep(10 * time.Millisecond)
		mu.Lock()
		last := devs[len(devs)-1]
		mu.Unlock()
		dp.mu.Lock()
		dp.attachedAt = dp.attachedAt.Add(-reattachStable)
		dp.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
		last.kill()
	}
	time.Sleep(30 * time.Millisecond)
	close(stop)
	wg.Wait()
	dp.Close()
	if d := dp.doc(); d.ReattachCount < 10 || d.State == dpFailed {
		t.Fatalf("付け直しが進んでいない: %+v", d)
	}
	// 閉じたデバイスに書き込まれていない (差し替えは、進行中の書き込みが終わってから行う)
	mu.Lock()
	defer mu.Unlock()
	for _, d := range devs {
		d.mu.Lock()
		for _, w := range d.wrote {
			if string(w) != "frame" {
				t.Fatalf("壊れた書き込み %q", w)
			}
		}
		d.mu.Unlock()
	}
}

// 実物のインターフェースの様子: 在るもの (lo0) と、無いもの。無いことは「調べられなかった」と区別する。
func TestSnapInterface(t *testing.T) {
	lo := snapInterface("lo0")
	if lo.Missing || lo.Err != "" || lo.Index == 0 || !strings.Contains(lo.Flags, "loopback") {
		t.Fatalf("lo0: %+v", lo)
	}
	if !strings.Contains(lo.String(), fmt.Sprintf("lo0 ifindex=%d flags=", lo.Index)) {
		t.Fatalf("%s", lo)
	}
	if gone := snapInterface("feth64999"); !gone.Missing || gone.Err != "" || gone.String() != "feth64999=無い" {
		t.Fatalf("無いインターフェース: %+v", gone)
	}
}

// トンネルを通した確認: initiator の搬送側が外れて付け直されたあとも、両方向のフレームが運ばれる。
// 外れている間は、鍵がある (established) のにデータ面だけが止まっていることが、状態から分かる。
func TestTunnelSurvivesCarrierReattach(t *testing.T) {
	base := t.TempDir()
	rdir, idir := filepath.Join(base, "r"), filepath.Join(base, "i")
	do := func(args ...string) string {
		t.Helper()
		out, rc := run(t, args...)
		if rc != 0 {
			t.Fatalf("%v: rc=%d\n%s", args, rc, out)
		}
		return out
	}
	do("keygen", "-dir", rdir, "-role", "responder", "-psk")
	do("keygen", "-dir", idir, "-role", "initiator")
	psk, err := os.ReadFile(filepath.Join(rdir, config.PSKName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(idir, config.PSKName), psk, 0o600); err != nil {
		t.Fatal(err)
	}
	ep := fmt.Sprintf("127.0.0.1:%d", freeUDPPort(t))
	do("setpeer", "-dir", rdir, "-pub", strings.TrimSpace(do("pubkey", "-dir", idir)))
	do("setpeer", "-dir", idir, "-pub", strings.TrimSpace(do("pubkey", "-dir", rdir)), "-endpoint", ep)
	do("tune", "-dir", rdir, "-listen", ep)
	do("tune", "-dir", idir, "-keepalive", "1", "-dead", "1")

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	t.Cleanup(func() { cancel(); wg.Wait() })
	type side struct {
		mu   sync.Mutex
		devs []*fakeDev
		dp   *dataPlane
		e    *tunnel.Engine
		mac  net.HardwareAddr
		log  syncBuf
	}
	up := func(dir string, openErr func(n int) error) *side {
		t.Helper()
		l, err := config.Load(dir, config.LoadOpt{})
		if err != nil {
			t.Fatal(err)
		}
		s := &side{}
		s.mac, _ = config.MACs(l.Static.Public)
		s.dp, err = newDataPlane(dpConfig{
			carrierIf: "c", hostIf: "h",
			open: func() (frameDev, string, error) {
				s.mu.Lock()
				defer s.mu.Unlock()
				if err := openErr(len(s.devs)); err != nil {
					return nil, "", err
				}
				d := newFakeDev(fmt.Sprint("dev", len(s.devs)))
				s.devs = append(s.devs, d)
				return d, d.name, nil
			},
			logf: func(format string, args ...any) { fmt.Fprintf(&s.log, format+"\n", args...) },
			snap: func(name string) ifSnap { return ifSnap{Name: name, Index: 7} },
		})
		if err != nil {
			t.Fatal(err)
		}
		conn, err := openConn(l)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		tc := l.Tunnel()
		tc.Logf = func(format string, args ...any) { fmt.Fprintf(&s.log, format+"\n", args...) }
		if tc.Initiator {
			eps := []netip.AddrPort{netip.MustParseAddrPort(ep)}
			tc.Endpoints = func() []netip.AddrPort { return eps }
		}
		if s.e, err = tunnel.New(tc, conn, s.dp, s.dp); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() { defer wg.Done(); s.e.Run(ctx) }()
		return s
	}
	dev := func(s *side, i int) *fakeDev { s.mu.Lock(); defer s.mu.Unlock(); return s.devs[i] }
	never := func(int) error { return nil }
	// initiator の付け直しは、1 回目だけ失敗させる (外れている時間を作り、その間の状態を見る)
	var gate sync.Mutex
	failOnce := true
	r := up(rdir, never)
	i := up(idir, func(n int) error {
		gate.Lock()
		defer gate.Unlock()
		if n == 1 && failOnce {
			failOnce = false
			return syscall.EBUSY
		}
		return nil
	})
	wait := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("時間切れ: %s\n--- initiator ---\n%s\n--- responder ---\n%s", what, i.log.String(), r.log.String())
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	// フレーム: 宛先 MAC・送信元 MAC (自分のホスト側)・種別・中身
	frame := func(from, to *side, body string) []byte {
		f := append(append(append([]byte{}, to.mac...), from.mac...), 0x88, 0xb5)
		return append(f, body...)
	}
	arrived := func(d *fakeDev, f []byte) func() bool {
		return func() bool {
			d.mu.Lock()
			defer d.mu.Unlock()
			for _, w := range d.wrote {
				if bytes.Equal(w, f) {
					return true
				}
			}
			return false
		}
	}
	wait("接続", func() bool { return i.e.Established() && r.e.Established() })

	f1 := frame(i, r, "i→r 外れる前")
	dev(i, 0).in <- f1
	wait("外れる前の i→r", arrived(dev(r, 0), f1))
	f2 := frame(r, i, "r→i 外れる前")
	dev(r, 0).in <- f2
	wait("外れる前の r→i", arrived(dev(i, 0), f2))

	// initiator の搬送側が外れる。付け直しの 1 回目は失敗するので、しばらく recovering のまま
	dev(i, 0).kill()
	wait("recovering", func() bool { return i.dp.doc().State == dpRecovering })
	if !i.e.Established() {
		t.Fatal("搬送側が外れただけで、鍵が無くなった")
	}
	// 鍵はあるのにデータ面が止まっている: 状態 JSON の読み手は「接続中」と答えない
	doc := statusDoc{State: stateRunning, UpdatedAt: time.Now().Format(time.RFC3339Nano), IntervalSec: 5, Established: true, DataPlane: i.dp.doc()}
	if rc := statusCode(&doc, time.Now()); rc != rcStatusNoSession {
		t.Fatalf("データ面が止まっているのに status の終了コードが %d", rc)
	}
	if out := formatStatus(&doc, time.Now()); !strings.Contains(out, "接続中だが通信できない") || !strings.Contains(out, "state=recovering") {
		t.Fatalf("表示:\n%s", out)
	}
	wait("付け直し", func() bool {
		d := i.dp.doc()
		return d.State == dpOK && d.ReattachCount == 1 && d.ReattachFailCount == 1
	})

	f3 := frame(i, r, "i→r 付け直したあと")
	dev(i, 1).in <- f3
	wait("付け直したあとの i→r", arrived(dev(r, 0), f3))
	f4 := frame(r, i, "r→i 付け直したあと")
	dev(r, 0).in <- f4
	wait("付け直したあとの r→i (新しいデバイスへ)", arrived(dev(i, 1), f4))
	if arrived(dev(i, 0), f4)() {
		t.Fatal("外れた古いデバイスへ注入した")
	}
	doc.DataPlane = i.dp.doc()
	if rc := statusCode(&doc, time.Now()); rc != rcStatusConnected {
		t.Fatalf("回復したあとの status の終了コードが %d", rc)
	}
	// ENXIO は dataPlane が受け止めるので、トンネルの読み取りループは「読み取りに失敗」を出し続けない
	if n := strings.Count(i.log.String(), "搬送側の読み取りに失敗"); n != 0 {
		t.Fatalf("トンネルの記録に読み取りの失敗が %d 行:\n%s", n, i.log.String())
	}
	if !strings.Contains(i.log.String(), "付け直し 2/6 回目 成功") {
		t.Fatalf("記録:\n%s", i.log.String())
	}
}

// 状態 JSON の読み手: 鍵があっても、データ面が ok でなければ「接続中」(終了コード 0) と答えない。
// dataplane の項目が無い内容 (古い版が書いたもの) は、従来どおりに読む。
func TestStatusReflectsDataPlane(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	doc := func(dp *dataPlaneDoc) *statusDoc {
		return &statusDoc{Schema: statusSchema, State: stateRunning, UpdatedAt: now.Format(time.RFC3339Nano), IntervalSec: 5, Established: true, DataPlane: dp}
	}
	if rc := statusCode(doc(nil), now); rc != rcStatusConnected {
		t.Fatalf("dataplane の無い内容: rc=%d", rc)
	}
	if out := formatStatus(doc(nil), now); !strings.Contains(out, "接続中\n") || strings.Contains(out, "データ面") {
		t.Fatalf("dataplane の無い内容の表示:\n%s", out)
	}
	ok := &dataPlaneDoc{State: dpOK, Device: "bpf=/dev/bpf2 buflen=524288", CarrierIfindex: 44, AttachedAt: "2030-01-02T03:00:00Z",
		ReadErrorCount: 1, ReattachCount: 1, LastError: "読み取り: device not configured", LastErrorAt: "2030-01-02T03:00:00Z"}
	if rc := statusCode(doc(ok), now); rc != rcStatusConnected {
		t.Fatalf("rc=%d", rc)
	}
	out := formatStatus(doc(ok), now)
	for _, want := range []string{"接続中\n", "state=ok\n", "bpf=/dev/bpf2 buflen=524288 carrier_ifindex=44", "読み取り 1 / 書き込み 0 / 付け直し 成功 1・失敗 0", "読み取り: device not configured (2030-01-02T03:00:00Z)"} {
		if !strings.Contains(out, want) {
			t.Errorf("表示に %q が無い:\n%s", want, out)
		}
	}
	for state, want := range map[string]string{dpRecovering: "付け直しの途中", dpError: "読み取りが失敗し続けている", dpFailed: "回復をあきらめた"} {
		d := doc(&dataPlaneDoc{State: state, FailReason: "理由"})
		if rc := statusCode(d, now); rc != rcStatusNoSession {
			t.Fatalf("dataplane=%s で rc=%d", state, rc)
		}
		out := formatStatus(d, now)
		if !strings.Contains(out, "接続中だが通信できない") || !strings.Contains(out, "(dataplane="+state+")") || !strings.Contains(out, want) || !strings.Contains(out, "あきらめた理由") {
			t.Fatalf("dataplane=%s の表示:\n%s", state, out)
		}
		// 鍵が無いときは、従来どおり「未接続」
		d.Established = false
		if out := formatStatus(d, now); !strings.Contains(out, "未接続") || statusCode(d, now) != rcStatusNoSession {
			t.Fatalf("未接続の表示:\n%s", out)
		}
	}
	// JSON の項目名
	dir := t.TempDir()
	path := filepath.Join(dir, statusName)
	if err := writeStatus(path, *doc(ok)); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(path)
	for _, want := range []string{`"dataplane": {`, `"state": "ok"`, `"carrier_ifindex": 44`, `"reattach_count": 1`, `"reattach_fail_count": 0`, `"read_error_count": 1`, `"write_error_count": 0`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("JSON に %s が無い:\n%s", want, raw)
		}
	}
	if got, err := readStatus(path); err != nil || got.DataPlane == nil || got.DataPlane.ReattachCount != 1 {
		t.Fatalf("読み戻し: %+v %v", got, err)
	}
}

func TestParseFault(t *testing.T) {
	f, err := parseFault("enxio@1500ms,noreopen,missing")
	if err != nil || f.after != 1500*time.Millisecond || !f.noReopen || !f.missing {
		t.Fatalf("%+v %v", f, err)
	}
	for _, bad := range []string{"", "enxio", "enxio@", "enxio@-1s", "eio@1s", "enxio@1s,what"} {
		if _, err := parseFault(bad); err == nil {
			t.Errorf("%q を受け付けた", bad)
		}
	}
}

// 実物のバイナリ (仮想版 vserve) で、データ面の故障を通す: 外れる → 付け直す → 続行 / 回復できない → 片付けて終了コード 1。
// feth・BPF・root は使わない。故障は -fault で起こす (仮想の搬送側が、決めた時間のあと ENXIO を返すようになる)。
func TestServeVirtualDataPlaneFault(t *testing.T) {
	setup := func(t *testing.T) (etc, varDir, id string) {
		t.Helper()
		base := realTemp(t)
		etc, varDir, id = filepath.Join(base, "etc"), mkdir(t, filepath.Join(base, "var"), 0o700), filepath.Join(base, "i")
		do := func(args ...string) string {
			t.Helper()
			out, rc := run(t, args...)
			if rc != 0 {
				t.Fatalf("%v: rc=%d\n%s", args, rc, out)
			}
			return out
		}
		do("keygen", "-dir", etc, "-role", "responder", "-psk")
		do("keygen", "-dir", id, "-role", "initiator")
		psk, err := os.ReadFile(filepath.Join(etc, config.PSKName))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(id, config.PSKName), psk, 0o600); err != nil {
			t.Fatal(err)
		}
		ep := fmt.Sprintf("127.0.0.1:%d", freeUDPPort(t))
		do("setpeer", "-dir", etc, "-pub", strings.TrimSpace(do("pubkey", "-dir", id)))
		do("setpeer", "-dir", id, "-pub", strings.TrimSpace(do("pubkey", "-dir", etc)), "-endpoint", ep)
		do("tune", "-dir", etc, "-listen", ep)
		do("tune", "-dir", id, "-keepalive", "1", "-dead", "1")
		os.Chmod(filepath.Join(etc, config.PublicKeyName), 0o600)
		do("migrate-profiles", "-etc", etc)
		return etc, varDir, id
	}
	type env struct {
		varDir string
		s, i   *proc
	}
	launch := func(t *testing.T, fault string) *env {
		t.Helper()
		etc, varDir, id := setup(t)
		e := &env{varDir: varDir}
		e.i = start(t, "vpeer", "-dir", id)
		e.s = start(t, "vserve", "-etc", etc, "-var", varDir, "-status-interval", "100ms", "-stats-interval", "300ms", "-fault", fault)
		return e
	}
	status := func(e *env) *statusDoc {
		d, err := readStatus(filepath.Join(e.varDir, statusName))
		if err != nil || d.DataPlane == nil {
			return &statusDoc{DataPlane: &dataPlaneDoc{}}
		}
		return d
	}
	logText := func(e *env) string { b, _ := os.ReadFile(filepath.Join(e.varDir, serveLogName)); return string(b) }
	waitExit := func(t *testing.T, e *env, d time.Duration) int {
		t.Helper()
		done := make(chan struct{})
		go func() { e.s.cmd.Wait(); close(done) }()
		select {
		case <-done:
			return e.s.cmd.ProcessState.ExitCode()
		case <-time.After(d):
			t.Fatalf("自分で終わらない:\n%s", logText(e))
			return -1
		}
	}

	t.Run("外れても付け直して続行する", func(t *testing.T) {
		e := launch(t, "enxio@1500ms")
		waitUntil(t, "接続 (外れる前)", 5*time.Second, func() bool {
			d := status(e)
			return d.Established && d.DataPlane.State == dpOK && d.DataPlane.Virtual
		}, e.s, e.i)
		if d := status(e); d.DataPlane.ReattachCount != 0 || d.DataPlane.Device != "virtual(fault)" {
			t.Fatalf("外れる前の状態: %+v", d.DataPlane)
		}
		waitUntil(t, "付け直し", 8*time.Second, func() bool { return status(e).DataPlane.ReattachCount == 1 }, e.s, e.i)
		d := status(e)
		if !d.Established || d.State != stateRunning || d.DataPlane.State != dpOK || d.DataPlane.ReadErrorCount != 1 || d.DataPlane.ReattachFailCount != 0 ||
			d.DataPlane.Device != "virtual(reopened)" || d.DataPlane.CarrierIfindex != 2 || !strings.Contains(d.DataPlane.LastError, "device not configured") {
			t.Fatalf("付け直したあとの状態: %+v / %+v", d, d.DataPlane)
		}
		if out, rc := run(t, "status", "-var", e.varDir); rc != rcStatusConnected || !strings.Contains(out, "接続中\n") || !strings.Contains(out, "付け直し 成功 1・失敗 0") {
			t.Fatalf("付け直したあとの status: rc=%d\n%s", rc, out)
		}
		log := logText(e)
		for _, want := range []string{"データ面: 搬送側の読み取りが ENXIO", "データ面: 結び付けたとき: ", "データ面: 今: ", "ifindex が 1 → 2 に変わっている", "データ面: 付け直し 1/6 回目 成功: virtual(reopened)"} {
			if !strings.Contains(log, want) {
				t.Errorf("記録に %q が無い:\n%s", want, log)
			}
		}
		if strings.Contains(log, "搬送側の読み取りに失敗") {
			t.Errorf("トンネルの読み取りループが失敗を出している:\n%s", log)
		}
		waitUntil(t, "stats の行に dp の項目", 3*time.Second, func() bool { return lastStat(logText(e), "dp_reattach") == 1 }, e.s)
		if rc := e.s.stop(t); rc != 0 {
			t.Fatalf("終了コード %d\n%s", rc, logText(e))
		}
		if d := status(e); d.State != stateStopped || d.DataPlane.State != dpOK {
			t.Fatalf("停止後の状態: %+v / %+v", d, d.DataPlane)
		}
	})

	t.Run("付け直せなければ、片付けて終了コード 1 で終わる", func(t *testing.T) {
		e := launch(t, "enxio@1500ms,noreopen")
		// 鍵はあるのに、データ面が止まっている間: status は「接続中」と答えない
		waitUntil(t, "接続中だがデータ面が停止", 8*time.Second, func() bool {
			d := status(e)
			return d.Established && d.DataPlane.State == dpRecovering
		}, e.s, e.i)
		if out, rc := run(t, "status", "-var", e.varDir); rc != rcStatusNoSession || !strings.Contains(out, "接続中だが通信できない") || !strings.Contains(out, "state=recovering") {
			// 付け直しの合間に読んでいるので、読んだ時点であきらめて終わっていることは無い (あきらめるまで約 8 秒)
			t.Fatalf("データ面が止まっているときの status: rc=%d\n%s", rc, out)
		}
		if rc := waitExit(t, e, 20*time.Second); rc != 1 {
			t.Fatalf("終了コード %d\n%s", rc, logText(e))
		}
		d := status(e)
		if d.State != stateStopped || d.Established || d.DataPlane.State != dpFailed || d.DataPlane.ReattachFailCount != uint64(len(reattachDelays)) ||
			d.DataPlane.ReattachCount != 0 || !strings.Contains(d.DataPlane.FailReason, "すべて失敗した") {
			t.Fatalf("終了後の状態: %+v / %+v", d, d.DataPlane)
		}
		if out, rc := run(t, "status", "-var", e.varDir); rc != rcStatusDown || !strings.Contains(out, "state=failed") || !strings.Contains(out, "あきらめた理由") {
			t.Fatalf("終了後の status: rc=%d\n%s", rc, out)
		}
		log := logText(e)
		for _, want := range []string{"付け直し 1/6 回目 失敗", "付け直し 6/6 回目 失敗", "データ面: 回復できない", "データ面の回復をあきらめて終了する", "vserve 終了 rc=1"} {
			if !strings.Contains(log, want) {
				t.Errorf("記録に %q が無い:\n%s", want, log)
			}
		}
	})

	t.Run("インターフェースが無くなっていたら、すぐ終了コード 1 で終わる", func(t *testing.T) {
		e := launch(t, "enxio@500ms,missing")
		if rc := waitExit(t, e, 8*time.Second); rc != 1 {
			t.Fatalf("終了コード %d\n%s", rc, logText(e))
		}
		d := status(e)
		if d.State != stateStopped || d.DataPlane.State != dpFailed || d.DataPlane.ReattachFailCount != 0 || !strings.Contains(d.DataPlane.FailReason, "無くなっている") {
			t.Fatalf("終了後の状態: %+v / %+v", d, d.DataPlane)
		}
		if log := logText(e); !strings.Contains(log, "=無い") || !strings.Contains(log, "vserve 終了 rc=1") || strings.Contains(log, "回目 失敗") {
			t.Fatalf("記録:\n%s", log)
		}
	})

	// -fault は試験用の vserve だけが受け付ける
	if out, rc := run(t, "serve", "-etc", "/x", "-var", "/y", "-fault", "enxio@1s"); rc != 2 || !strings.Contains(out, "-fault") {
		t.Fatalf("serve が -fault を受け付けた: rc=%d\n%s", rc, out)
	}
}
