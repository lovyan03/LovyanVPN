package main

import (
	"encoding/binary"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ---------------------------------------------------------------- 経路表のダンプ: 中身が欠けた 1 本を受理しない

// ribCut は、ribMsg で作った 1 本の末尾を n バイト削り、外側の長さ (rtm_msglen) は削ったあとに合わせる。
// 外側の長さの検査は通るが、addrs が言うアドレスの中身が足りない形になる。
func ribCut(b []byte, n int) []byte {
	b = append([]byte(nil), b[:len(b)-n]...)
	binary.NativeEndian.PutUint16(b[ribOffMsglen:], uint16(len(b)))
	return b
}

// ribDeclare は、addrs のビットを書き換える (本体は変えない)。
func ribDeclare(b []byte, addrs uint32) []byte {
	b = append([]byte(nil), b...)
	binary.NativeEndian.PutUint32(b[ribOffAddrs:], addrs)
	return b
}

// addrs が「在る」と言うアドレスの中身が欠けている・足りないものは、「経路なし」や「既定経路」と読まずにエラーにする。
// 外側の長さ (rtm_msglen) はどれも合っている。
func TestParseRIBRejectsIncompleteAddresses(t *testing.T) {
	names := func(int) string { return "en0" }
	mask31 := []byte{8, 255, 255, 255, 255, 255, 255, 254}
	mask24 := []byte{7, 255, 255, 255, 255, 255, 255}
	good := ribMsg(0x803, 18, sin(10, 99, 1, 2), sin(192, 0, 2, 1), mask31)
	if got, err := parseRIB(good, names); err != nil || len(got) != 1 || got[0].prefix.String() != "10.99.1.2/31" {
		t.Fatalf("正しい 1 本: %v %v", got, err)
	}
	v6 := append([]byte{28, syscall.AF_INET6}, make([]byte, 26)...)
	bad := map[string]struct {
		rib  []byte
		want string
	}{
		// レビューの 3 件
		"宛先なし (ゲートウェイと /31 のマスクは在る)":       {ribMsg(0x803, 18, nil, sin(192, 0, 2, 1), mask31), "宛先が無い"},
		"宛先が長さ 2 (AF_INET だけ) で、アドレス本体が無い": {ribMsg(0x803, 18, []byte{2, syscall.AF_INET}), "IPv4 の宛先が短すぎる"},
		"マスクを宣言しているが、本体は宛先とゲートウェイまで":       {ribDeclare(ribMsg(0x803, 18, sin(0, 0, 0, 0), sin(192, 0, 2, 1)), 7), "在るはずの 3 番目のアドレスが無い"},
		// 同じ穴の別の形
		"宛先が長さ 0 (種類を判断できない)": {ribMsg(0x803, 18, []byte{0}, sin(192, 0, 2, 1), mask31), "宛先が短すぎる"},
		"宛先が長さ 1": {ribMsg(0x803, 18, []byte{1}, sin(192, 0, 2, 1), mask31), "宛先が短すぎる"},
		"IPv4 の宛先が長さ 7 (アドレスの最後の 1 バイトが無い)": {ribMsg(0x803, 18, []byte{7, syscall.AF_INET, 0, 0, 10, 99, 1}, sin(192, 0, 2, 1), mask24), "IPv4 の宛先が短すぎる"},
		"宛先だけを宣言して、本体が 1 バイトも無い":            {ribCut(ribMsg(0x803, 18, sin(10, 99, 1, 2)), 16), "在るはずの 1 番目のアドレスが無い"},
		"ゲートウェイを宣言しているが、本体は宛先まで":            {ribDeclare(ribMsg(0x803, 18, sin(10, 99, 1, 2)), 3), "在るはずの 2 番目のアドレスが無い"},
		"IPv4 のゲートウェイが長さ 6":                 {ribMsg(0x803, 18, sin(10, 99, 1, 2), []byte{6, syscall.AF_INET, 0, 0, 192, 168}, mask31), "IPv4 のゲートウェイが短すぎる"},
		"ゲートウェイが長さ 0 (種類を判断できない)":           {ribMsg(0x803, 18, sin(10, 99, 1, 2), []byte{0}, mask31), "ゲートウェイが短すぎる"},
		"リンク層のゲートウェイが長さ 2":                  {ribMsg(0x803, 18, sin(10, 99, 1, 2), []byte{2, syscall.AF_LINK}, mask31), "リンク層のゲートウェイが短すぎる"},
		"マスクの本体が途中で切れている (長さ 8 だが 4 バイトだけ)": {ribCut(good, 4), "3 番目のアドレスが途中で切れている"},
		"マスクの後ろの詰め物が無い (長さ 7 で、7 バイトで終わる)":  {ribCut(ribMsg(0x803, 18, sin(10, 99, 1, 0), sin(192, 0, 2, 1), mask24), 1), "3 番目のアドレスが途中で切れている"},
		"4 番目以降のアドレスを宣言しているが、本体が無い":         {ribDeclare(good, 0x17), "在るはずの 5 番目のアドレスが無い"},
	}
	for name, c := range bad {
		t.Run(name, func(t *testing.T) {
			got, err := parseRIB(c.rib, names)
			if err == nil || got != nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("エラーにならない (または理由が違う): got=%v err=%v (期待する理由: %s)", got, err, c.want)
			}
			// 壊れた 1 本が途中にあれば、その前後の読めた経路も返さない
			if got, err := parseRIB(append(append(append([]byte(nil), good...), c.rib...), good...), names); err == nil || got != nil {
				t.Fatalf("途中の 1 本が壊れているのに、読めた分を返した: got=%v err=%v", got, err)
			}
			// 経路の検査は、開始しない側に倒れる (重なりとも言わない)
			err = checkRoutes(mustSubnet("10.99.1.2/24"), (&tableRoutes{}).query, func() ([]routeEntry, error) { return parseRIB(c.rib, names) })
			if err == nil || strings.Contains(err.Error(), errRouteOverlap.Error()) || !strings.Contains(err.Error(), "経路表を読めない") {
				t.Fatalf("checkRoutes: %v", err)
			}
		})
	}

	// 受理し続けるもの: 正当な別の種類 (IPv6)、末尾の 0 を省いたマスク、長さ 0 のマスク、4 番目以降のアドレスつき
	okRIB := append([]byte(nil), ribMsg(0x803, 18, v6, v6, []byte{0})...)                                                         // IPv6 は読み飛ばす
	okRIB = append(okRIB, ribMsg(0x803, 18, v6)...)                                                                               // IPv6 で、宛先だけ
	okRIB = append(okRIB, ribMsg(0x803, 18, sin(0, 0, 0, 0), sin(192, 0, 2, 1), []byte{0})...)                                 // /0
	okRIB = append(okRIB, ribMsg(0x803, 18, sin(10, 0, 0, 0), sin(192, 0, 2, 1), []byte{5, 0, 0, 0, 255})...)                  // /8
	okRIB = append(okRIB, ribMsg(0x803, 18, sin(10, 99, 1, 0), sdl(18), mask24)...)                                               // /24
	okRIB = append(okRIB, ribMsg(0x803, 18, sin(10, 99, 1, 2), sin(192, 0, 2, 1), mask31, nil, sdl(18), sin(10, 99, 1, 9))...) // 5・6 番目つき
	okRIB = append(okRIB, ribMsg(0x805, 18, sin(10, 99, 1, 7), sin(192, 0, 2, 1))...)                                          // ホスト経路 (マスクなし)
	okRIB = append(okRIB, ribMsg(0x803, 18, []byte{8, syscall.AF_INET, 0, 0, 10, 99, 2, 0}, nil, mask24)...)                      // 宛先がアドレスまでちょうど。ゲートウェイなし
	got, err := parseRIB(okRIB, names)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range got {
		lines = append(lines, e.prefix.String()+" gw="+e.gateway)
	}
	want := "0.0.0.0/0 gw=192.0.2.1|10.0.0.0/8 gw=192.0.2.1|10.99.1.0/24 gw=link#18|10.99.1.2/31 gw=192.0.2.1|10.99.1.7/32 gw=192.0.2.1|10.99.2.0/24 gw="
	if strings.Join(lines, "|") != want {
		t.Fatalf("読み取った経路:\n%s\nwant:\n%s", strings.Join(lines, "|"), want)
	}
}

// ---------------------------------------------------------------- デバイスの差し替えと、書き込みの数え上げの境界

// gateDev は、Close と WriteFrame を外から止められるデバイス。
type gateDev struct {
	readErr      error
	writeErr     error
	closeEntered chan struct{} // Close に入ったら閉じる
	closeRelease chan struct{} // 閉じると Close が戻る (nil なら待たない)
	writeEntered chan struct{} // WriteFrame に入るたびに 1 つ送る (nil なら送らない)
	writeRelease chan struct{} // 閉じると WriteFrame が戻る (nil なら待たない)
	once         sync.Once
}

func (d *gateDev) ReadFrames(func([]byte)) (int, error) {
	if d.readErr != nil {
		return 0, d.readErr
	}
	time.Sleep(time.Millisecond)
	return 0, nil
}

func (d *gateDev) WriteFrame([]byte) error {
	if d.writeEntered != nil {
		d.writeEntered <- struct{}{}
	}
	if d.writeRelease != nil {
		<-d.writeRelease
	}
	return d.writeErr
}

func (d *gateDev) Close() error {
	if d.closeEntered != nil {
		d.once.Do(func() { close(d.closeEntered) })
	}
	if d.closeRelease != nil {
		<-d.closeRelease
	}
	return nil
}

// 順序を固定する: 古いデバイスの読み取りが ENXIO → 新しいデバイスを開いて差し替える → 古いデバイスの Close が
// 終わる前に、新しいデバイスへの書き込みが 5 回続けて失敗する (劣化に入る) → 古いデバイスの Close が終わる。
// 新しいデバイスで起きた劣化は、差し替えの後始末で消えない。
func TestDataPlaneReattachKeepsNewDeviceWriteFailures(t *testing.T) {
	old := &gateDev{readErr: syscall.ENXIO, writeErr: syscall.ENXIO, closeEntered: make(chan struct{}), closeRelease: make(chan struct{})}
	fresh := &gateDev{writeErr: syscall.ENETDOWN}
	opens := 0
	var logs syncBuf
	dp, err := newDataPlane(dpConfig{
		open: func() (frameDev, string, error) {
			if opens++; opens == 1 {
				return old, "old", nil
			}
			return fresh, "new", nil
		},
		snap: func(n string) ifSnap { return ifSnap{Name: n, Index: 1} },
		logf: func(format string, args ...any) { logs.Write([]byte(strings.TrimSpace(format) + "\n")) },
	})
	if err != nil {
		t.Fatal(err)
	}
	// 古いデバイスでの失敗 (4 回。劣化の手前) は、差し替えで数え直される
	for i := 0; i < dpWriteFailRun-1; i++ {
		dp.WriteFrame([]byte("old"))
	}
	done := make(chan struct{})
	go func() { dp.ReadFrames(func([]byte) {}); close(done) }()
	select {
	case <-old.closeEntered: // 新しいデバイスは公開済み。古いデバイスの Close の途中
	case <-time.After(5 * time.Second):
		t.Fatal("古いデバイスの Close に達しない")
	}
	if d := dp.doc(); d.WriteFailRun != 0 || d.WriteState != dpOK {
		t.Fatalf("差し替えた時点で、古いデバイスの数え上げが残っている: %+v", d)
	}
	for i := 0; i < dpWriteFailRun; i++ {
		if err := dp.WriteFrame([]byte("new")); err != syscall.ENETDOWN {
			t.Fatalf("新しいデバイスへの書き込み: %v", err)
		}
	}
	before := dp.doc()
	close(old.closeRelease)
	<-done
	after := dp.doc()
	t.Logf("Close の前: write_state=%s run=%d / 後: state=%s write_state=%s run=%d 通算=%d", before.WriteState, before.WriteFailRun, after.State, after.WriteState, after.WriteFailRun, after.WriteErrorCount)
	if before.WriteState != dpError || before.WriteFailRun != dpWriteFailRun {
		t.Fatalf("Close の前: %+v", before)
	}
	if after.State != dpError || after.WriteState != dpError || after.WriteFailRun != dpWriteFailRun || after.WriteDegradedCount != 1 ||
		after.ReattachCount != 1 || after.WriteErrorCount != 2*dpWriteFailRun-1 || after.Device != "new" {
		t.Fatalf("新しいデバイスで起きた書き込みの劣化が、古いデバイスの後始末で消えた: %+v", after)
	}
	now := time.Now()
	sd := &statusDoc{Schema: statusSchema, State: stateRunning, Established: true, UpdatedAt: now.Format(time.RFC3339Nano), IntervalSec: 5, DataPlane: after}
	if rc := statusCode(sd, now); rc != rcStatusNoSession || !strings.Contains(formatStatus(sd, now), "書き込みに失敗し続けている") {
		t.Fatalf("status: rc=%d\n%s", rc, formatStatus(sd, now))
	}
	// 以後、読み取りが通り続けても解けない。新しいデバイスへの書き込みが通れば解ける
	for i := 0; i < 20; i++ {
		dp.ReadFrames(func([]byte) {})
	}
	if d := dp.doc(); d.WriteState != dpError {
		t.Fatalf("読み取りで解けた: %+v", d)
	}
	fresh.writeErr = nil
	if err := dp.WriteFrame([]byte("new")); err != nil {
		t.Fatal(err)
	}
	if d := dp.doc(); d.State != dpOK || d.WriteState != dpOK || d.WriteFailRun != 0 {
		t.Fatalf("書き込みが通ったあと: %+v", d)
	}
}

// 古いデバイスへの書き込みが、差し替えをまたいで遅れて失敗を返しても、その結果は新しいデバイスの数え上げに入らない。
// (書き込みの結果の計上は、差し替えと直列になっている: 進行中の書き込みが計上まで終えてから差し替わる)
func TestDataPlaneLateOldWriteResultDoesNotCountOnNewDevice(t *testing.T) {
	old := &gateDev{readErr: syscall.ENXIO, writeErr: syscall.ENXIO, writeEntered: make(chan struct{}, 16), writeRelease: make(chan struct{})}
	fresh := &gateDev{}
	var mu sync.Mutex
	opens := 0
	dp, err := newDataPlane(dpConfig{
		open: func() (frameDev, string, error) {
			mu.Lock()
			defer mu.Unlock()
			if opens++; opens == 1 {
				return old, "old", nil
			}
			return fresh, "new", nil
		},
		snap: func(n string) ifSnap { return ifSnap{Name: n, Index: 1} },
		logf: func(string, ...any) {},
	})
	if err != nil {
		t.Fatal(err)
	}
	// 古いデバイスへの書き込みを、劣化に入る数だけ、デバイスの中で止めておく
	var wg sync.WaitGroup
	for i := 0; i < dpWriteFailRun; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); dp.WriteFrame([]byte("old")) }()
	}
	for i := 0; i < dpWriteFailRun; i++ {
		<-old.writeEntered
	}
	// 読み取りが ENXIO を受けて、新しいデバイスを開く所まで進む (差し替えは、進行中の書き込みが終わるのを待つ)
	done := make(chan struct{})
	go func() { dp.ReadFrames(func([]byte) {}); close(done) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		mu.Lock()
		n := opens
		mu.Unlock()
		if n == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("新しいデバイスを開く所まで進まない")
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond) // 差し替えが devMu を待つ所まで進ませる (進んでいなくても、下の結果は同じになる)
	select {
	case <-done:
		t.Fatal("進行中の書き込みがあるのに、差し替えが終わった")
	default:
	}
	close(old.writeRelease) // 古いデバイスへの書き込みが、まとめて失敗を返す
	wg.Wait()
	<-done
	d := dp.doc()
	if d.Device != "new" || d.ReattachCount != 1 || d.State != dpOK || d.WriteState != dpOK || d.WriteFailRun != 0 ||
		d.WriteErrorCount != dpWriteFailRun || d.WriteDegradedCount != 1 {
		t.Fatalf("古いデバイスの遅れた失敗が、新しいデバイスの数え上げに入った (または数え落とした): %+v", d)
	}
	// 新しいデバイスは 1 回目の失敗から数える
	fresh.writeErr = syscall.ENETDOWN
	dp.WriteFrame([]byte("new"))
	if d := dp.doc(); d.WriteFailRun != 1 || d.WriteState != dpOK {
		t.Fatalf("新しいデバイスの 1 回目の失敗: %+v", d)
	}
}

// 差し替え・書き込み (失敗と成功)・状態の読み出し・Close を並行に回す (-race と、ロックの順の確認)。
func TestDataPlaneConcurrentReattachAndWriteAccounting(t *testing.T) {
	h := newDPHarness(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				h.dp.WriteFrame([]byte("x"))
				h.dp.doc()
				h.dp.line()
				h.dp.kdrop()
			}
		}()
	}
	for i := 0; i < 40; i++ {
		d := h.dev(len(h.opens()) - 1)
		if i%2 == 0 {
			d.failWrites(syscall.ENETDOWN)
		}
		d.kill()
		h.spin("付け直し", func() bool { return h.dp.doc().ReattachCount == uint64(i+1) })
		h.advance(reattachStable + time.Second) // 回数を数え直させる (上限に達して終了しないように)
		h.read()
	}
	close(stop)
	wg.Wait()
	if err := h.dp.WriteFrame([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if d := h.dp.doc(); d.State != dpOK || d.WriteState != dpOK || d.WriteFailRun != 0 || d.ReattachCount != 40 || len(h.fatals()) != 0 {
		t.Fatalf("%+v fatal=%v", d, h.fatals())
	}
	h.dp.Close()
}

func mustSubnet(cidr string) *net.IPNet {
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		panic(err)
	}
	return n
}
