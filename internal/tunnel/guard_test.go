package tunnel

import (
	"bytes"
	"crypto/rand"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// 応答 (78 バイト) は開始 (138 バイト) より短い: 送信元を偽った開始メッセージで、応答を増幅には使えない。
const _ = uint(initLen - respLen)

// readInit は代役の responder のソケットで開始メッセージを 1 通受け取る。
func readInit(t *testing.T, c *net.UDPConn) ([]byte, *net.UDPAddr) {
	t.Helper()
	buf := make([]byte, 2048)
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, from, err := c.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("開始メッセージが届かない: %v", err)
	}
	if n != initLen || buf[0] != typeInit {
		t.Fatalf("開始メッセージでない (len=%d 種別=%d)", n, buf[0])
	}
	return buf[:n], from
}

// goodResp は開始メッセージ init に対する正しい応答を、responder の鍵で作る。
func goodResp(t *testing.T, w *world, init []byte) []byte {
	t.Helper()
	cfg := w.responder()
	hs, err := cfg.handshake()
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := hs.ReadMessage(nil, init[8:initNoiseEnd]); err != nil {
		t.Fatalf("開始メッセージを読めない: %v", err)
	}
	out := make([]byte, 12, respLen)
	out[0] = typeResp
	be.PutUint32(out[4:], 0x01020304)
	copy(out[8:12], init[4:8])
	out, cs1, cs2, err := hs.WriteMessage(out, make([]byte, mtuLen))
	if err != nil || cs1 == nil || cs2 == nil || len(out) != respNoiseEnd {
		t.Fatalf("応答を作れない: %v", err)
	}
	return signResp(t, w, append(out, make([]byte, respMACLen)...))
}

// signResp は応答 d (respLen バイト) の検証値を、正しい鍵で付け直して返す (事前共有鍵を持つ者が作った応答の代役)。
func signResp(t *testing.T, w *world, d []byte) []byte {
	t.Helper()
	key, err := respMACKey(w.psk, w.kr.Public)
	if err != nil {
		t.Fatal(err)
	}
	respMAC(d[:respNoiseEnd], key, d)
	return d
}

// tamperedResp は、正しい応答の Noise の認証タグを 1 ビット変えたもの。signed なら検証値は付け直す
// (検証値は通り、Noise の認証で落ちる)。付け直さなければ検証値で落ちる。
func tamperedResp(t *testing.T, w *world, init []byte, signed bool) []byte {
	t.Helper()
	d := goodResp(t, w, init)
	d[respNoiseEnd-1] ^= 1
	if signed {
		signResp(t, w, d)
	}
	return d
}

// badDHResp は、受け手の索引は正しいが、一時公開鍵が X25519 の拒否する値 (位数の小さい点) の応答を作る。
// 検証値は全ゼロ (事前共有鍵を持たない者が作った偽物)。Noise の読み取りまで進ませる試験では signResp で付け直す。
func badDHResp(init []byte, point byte) []byte {
	out := make([]byte, respLen)
	out[0] = typeResp
	be.PutUint32(out[4:], 0x0badbad0)
	copy(out[8:12], init[4:8])
	out[12] = point // 0 = 全ゼロ、1 = u=1。どちらも DH の結果が全ゼロになり、ライブラリが DH の失敗として返す
	return out
}

// 依存ライブラリの性質の記録: DH の失敗のあと、同じ状態では正しい応答も読めない (これが作り直しの理由)。
// ライブラリが直って読めるようになった場合は、この検査は通し、その旨だけを残す。
func TestNoiseStateIsNotReusableAfterDHError(t *testing.T) {
	w := newWorld(t)
	cfg := w.initiator()
	hs, err := cfg.handshake()
	if err != nil {
		t.Fatal(err)
	}
	init := make([]byte, 8, initLen)
	init, _, _, err = hs.WriteMessage(init, make([]byte, initPayloadLen))
	if err != nil {
		t.Fatal(err)
	}
	good := goodResp(t, w, init)
	if _, _, _, err := hs.ReadMessage(nil, badDHResp(init, 0)[12:respNoiseEnd]); err == nil {
		t.Fatal("全ゼロの一時公開鍵を受け付けた")
	}
	if _, cs1, _, err := hs.ReadMessage(nil, good[12:respNoiseEnd]); err == nil && cs1 != nil {
		t.Log("ライブラリが DH の失敗でも状態を巻き戻すようになっている (作り直しは不要になった可能性)")
	}
}

// initAttempt: 偽の応答 (DH の失敗・認証タグの不一致) が何通あっても、同じ試行の正しい応答は成立する。
func TestInitAttemptSurvivesBadResponses(t *testing.T) {
	w := newWorld(t)
	cfg := w.initiator()
	key, err := cfg.macKey()
	if err != nil {
		t.Fatal(err)
	}
	a, err := cfg.newInitAttempt(key, 7, 12345)
	if err != nil {
		t.Fatal(err)
	}
	sent := append([]byte(nil), a.msg...)
	good := goodResp(t, w, sent)
	tampered := tamperedResp(t, w, sent, true)
	for k := 0; k < 3; k++ {
		for _, bad := range [][]byte{badDHResp(sent, 0), badDHResp(sent, 1), tampered} {
			if _, _, ok := a.readResp(bad[12:respNoiseEnd]); ok {
				t.Fatal("偽の応答が成立した")
			}
			if a.hs == nil {
				t.Fatal("状態を作り直せていない")
			}
		}
	}
	if !bytes.Equal(a.msg, sent) {
		t.Fatal("作り直しで開始メッセージが変わった")
	}
	cs1, cs2, ok := a.readResp(good[12:respNoiseEnd])
	if !ok || cs1 == nil || cs2 == nil {
		t.Fatal("偽の応答のあと、同じ試行の正しい応答が成立しない")
	}
	if a.hs != nil || a.seed != [32]byte{} {
		t.Fatal("成立後に状態・乱数が残っている")
	}
	if _, _, ok := a.readResp(good[12:respNoiseEnd]); ok {
		t.Fatal("成立済みの試行が応答をもう一度受け付けた")
	}
}

// R3 の回帰: 不正な DH 公開鍵を含む応答のあとでも、同じ試行 (同じ開始メッセージ) への正しい応答で確立する。
// wire v3 では、検証値の合わない応答は Noise の読み取りへ進まない。ここで確かめるのは、検証値を通った応答
// (事前共有鍵を持つ者が作った不正な応答) が Noise の読み取りで失敗しても、試行が壊れないこと。
func TestBadDHResponseDoesNotBreakPendingHandshake(t *testing.T) {
	w := newWorld(t)
	fake := listen(t) // responder の代役
	cfg := w.initiator(addrOf(fake))
	cfg.HSRetry = 30 * time.Second // 試験の間に次の開始メッセージを出させない (同じ試行で確かめる)
	i := startNode(t, cfg, listen(t))
	init, from := readInit(t, fake)

	st := &i.e.St
	for k, bad := range [][]byte{badDHResp(init, 0), badDHResp(init, 1)} {
		fake.WriteToUDP(signResp(t, w, bad), from)
		waitFor(t, "不正な DH 応答の拒否", time.Second, func() bool { return st.HsRejectAuth.Load() == uint64(k+1) })
	}
	fake.WriteToUDP(tamperedResp(t, w, init, true), from)
	waitFor(t, "改ざんした応答の拒否", time.Second, func() bool { return st.HsRejectAuth.Load() == 3 })
	if i.e.Established() {
		t.Fatal("偽の応答で確立した")
	}
	if st.HsRejectRespMAC.Load() != 0 {
		t.Fatalf("検証値を付けた応答が検証値で落ちた (Noise の読み取りを確かめられていない): %s", st.Line())
	}

	fake.WriteToUDP(goodResp(t, w, init), from)
	waitFor(t, "同じ試行の正しい応答で確立", time.Second, i.e.Established)
	if st.HsInitTx.Load() != 1 || st.HsOK.Load() != 1 {
		t.Fatalf("別の試行で確立した (同じ試行での復帰を確かめられていない): %s", st.Line())
	}
	if i.e.Peer() != addrOf(fake) {
		t.Fatalf("相手アドレスが違う: %s", i.e.Peer())
	}
}

// Probe も同じ: 偽の応答が先に届いても、同じ試行の正しい応答で成立する。
func TestProbeSurvivesBadDHResponse(t *testing.T) {
	w := newWorld(t)
	fake := listen(t)
	go func() {
		buf := make([]byte, 2048)
		fake.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, from, err := fake.ReadFromUDP(buf)
		if err != nil || n != initLen {
			return
		}
		init := buf[:n]
		key, _ := respMACKey(w.psk, w.kr.Public)
		sign := func(d []byte) []byte { return respMAC(d[:respNoiseEnd], key, d) }
		fake.WriteToUDP(badDHResp(init, 0), from)       // 検証値なし: 検証値で落ちる
		fake.WriteToUDP(sign(badDHResp(init, 0)), from) // 検証値あり: Noise の読み取りで落ち、状態を作り直す
		fake.WriteToUDP(sign(badDHResp(init, 1)), from)
		cfg := w.responder()
		hs, _ := cfg.handshake()
		if _, _, _, err := hs.ReadMessage(nil, init[8:initNoiseEnd]); err != nil {
			return
		}
		out := make([]byte, 12, respLen)
		out[0] = typeResp
		copy(out[8:12], init[4:8])
		out, _, _, _ = hs.WriteMessage(out, make([]byte, mtuLen))
		fake.WriteToUDP(sign(append(out, make([]byte, respMACLen)...)), from)
	}()
	good := Config{Static: w.ki, PeerStatic: w.kr.Public, PSK: w.psk}
	ok, from, err := Probe(good, listen(t), []netip.AddrPort{addrOf(fake)}, 1, 2*time.Second)
	if err != nil || !ok || from != addrOf(fake) {
		t.Fatalf("偽の応答のあとの正しい応答で成立しない ok=%v from=%s err=%v", ok, from, err)
	}
}

// genuineInit は initiator が実際に送った開始メッセージを 1 通拾う。
func genuineInit(t *testing.T, n *node) []byte {
	t.Helper()
	for _, d := range n.tap.datagrams() {
		if d[0] == typeInit && len(d) == initLen {
			return d
		}
	}
	t.Fatal("開始メッセージの記録が無い")
	return nil
}

// withMAC は開始メッセージの写しを作り、時刻の写しを足し増しして、key で検証値を付け直す (key が nil なら付け直さない)。
func withMAC(init []byte, addTS uint64, key []byte) []byte {
	d := append([]byte(nil), init...)
	be.PutUint64(d[initNoiseEnd:], be.Uint64(d[initNoiseEnd:])+addTS)
	if key != nil {
		initMAC(d[:initMACOff], key, d)
	}
	return d
}

// 開始メッセージの入口: 検証値の無いもの・古いもの・他人のものは、DH の計算の前に落ち、何も返らない。
func TestInitGateRejectsWithoutReply(t *testing.T) {
	w, r, i := pair(t)
	rogue := listen(t)
	to := r.tap.p.Load().LocalAddr().(*net.UDPAddr)
	st := &r.e.St
	gen := genuineInit(t, i)
	trueKey, _ := initMACKey(w.psk, w.kr.Public)
	otherPSK, _ := initMACKey(randKey(t), w.kr.Public)
	otherResp, _ := initMACKey(w.psk, keypair(t).Public)
	const far = uint64(time.Hour) // 今の時刻よりも先の値 (時刻の検査では落ちない)

	noMAC := withMAC(gen, far, nil)
	for k := initMACOff; k < initLen; k++ {
		noMAC[k] = 0
	}
	random := make([]byte, initLen)
	rand.Read(random)
	random[0], random[1], random[2], random[3] = typeInit, 0, 0, 0

	for _, tc := range []struct {
		name string
		d    []byte
		ctr  *atomic.Uint64
	}{
		{"検証値なし (全ゼロ)", noMAC, &st.HsRejectMAC},
		{"でたらめな中身", random, &st.HsRejectMAC},
		{"別の事前共有鍵で作った検証値", withMAC(gen, far, otherPSK), &st.HsRejectMAC},
		{"別の responder 宛ての鍵で作った検証値", withMAC(gen, far, otherResp), &st.HsRejectMAC},
		{"本物の検証値を、時刻だけ進めた別の中身に付けた (他人の検証値の流用)", withMAC(gen, far, nil), &st.HsRejectMAC},
		{"古いもの (受理済みの開始メッセージの流し直し)", gen, &st.HsRejectReplay},
		// 事前共有鍵を持つ者が、取り置いた 1 通目の時刻の写しだけを進めた場合。入口は通るが、Noise が認証した時刻と食い違うので成立しない。
		{"正しい鍵で時刻の写しだけ進めた", withMAC(gen, far, trueKey), &st.HsRejectAuth},
	} {
		before, respBefore := tc.ctr.Load(), st.HsRespTx.Load()
		rogue.WriteToUDP(tc.d, to)
		waitFor(t, tc.name, time.Second, func() bool { return tc.ctr.Load() == before+1 })
		if st.HsRespTx.Load() != respBefore {
			t.Fatalf("%s: 応答を返した", tc.name)
		}
	}
	// 入口で落ちたものは毎秒の枠を使わない: 枠 (20) を大きく超える数を送っても、上限超えにならない。
	macBefore := st.HsRejectMAC.Load()
	for k := 0; k < 10*hsPerSecond; k++ {
		rogue.WriteToUDP(noMAC, to)
		rogue.WriteToUDP(gen, to)
	}
	waitFor(t, "連打の拒否", 2*time.Second, func() bool {
		return st.HsRejectMAC.Load() == macBefore+10*hsPerSecond && st.HsRejectReplay.Load() == 1+10*hsPerSecond
	})
	// 枠を使ったなら、ここまでに DH へ進んだ 2 通 (最初の接続・時刻の写しだけ進めたもの) と合わせて上限超えが出る。
	if st.HsRejectRate.Load() != 0 || st.HsRejectAuth.Load() != 1 {
		t.Fatalf("入口で落ちるはずのものが毎秒の枠を使った、または DH まで進んだ: %s", st.Line())
	}
	// 何も返っていない (増幅どころか 1 バイトも返さない)
	rogue.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, _, err := rogue.ReadFromUDP(make([]byte, 2048)); err == nil {
		t.Fatalf("検証を通っていない送信元へ %d バイト返した", n)
	}
	if st.HsOK.Load() != 1 || r.e.Peer() != addrOf(i.tap.p.Load()) {
		t.Fatalf("鍵世代・相手アドレスが動いた: %s", st.Line())
	}
	i.link.emit(frameFrom(macI, 100, 1))
	waitFor(t, "その後の正規フレーム", time.Second, func() bool { return r.link.received() == 1 })
}

// deliver は from が出したフレームが to に 1 個届くまで出し直す (連打でソケットのバッファからこぼれる分を見込む)。
func deliver(t *testing.T, what string, from, to *node, src net.HardwareAddr) {
	t.Helper()
	before := to.link.received()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		from.link.emit(frameFrom(src, 100, 1))
		time.Sleep(20 * time.Millisecond)
		if to.link.received() > before {
			return
		}
	}
	t.Fatalf("時間切れ: %s", what)
}

// 開始メッセージの連打の下でも、正規の接続・鍵更新・再接続が通る。
func TestInitFloodDoesNotStarveLegitimatePeer(t *testing.T) {
	w := newWorld(t)
	rc := listen(t)
	rcfg, icfg := w.responder(), w.initiator(addrOf(rc))
	for _, c := range []*Config{&rcfg, &icfg} {
		c.RekeyAfter, c.RejectAfter = 150*time.Millisecond, 2*time.Second
	}
	r := startNode(t, rcfg, rc)
	st := &r.e.St

	// 第三者: 鍵を持たずに作った開始メッセージと、盗み見た本物の流し直しを、枠 (毎秒 20) の数百倍の勢いで送り続ける。
	var replay atomic.Pointer[[]byte]
	var sent atomic.Uint64
	stop, done := make(chan struct{}), make(chan struct{})
	rogue := listen(t)
	to := rc.LocalAddr().(*net.UDPAddr)
	go func() {
		defer close(done)
		junk := make([]byte, initLen)
		for {
			select {
			case <-stop:
				return
			default:
			}
			for k := 0; k < 20; k++ {
				rand.Read(junk)
				junk[0], junk[1], junk[2], junk[3] = typeInit, 0, 0, 0
				rogue.WriteToUDP(junk, to)
				if g := replay.Load(); g != nil {
					rogue.WriteToUDP(*g, to)
				}
				sent.Add(1)
			}
			time.Sleep(2 * time.Millisecond)
		}
	}()
	defer func() { close(stop); <-done }()
	start := time.Now()
	waitFor(t, "連打が届いている", 2*time.Second, func() bool { return st.HsRejectMAC.Load() >= 10*hsPerSecond })

	// 接続
	i := startNode(t, icfg, listen(t))
	waitFor(t, "連打の下でのハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	g := genuineInit(t, i)
	replay.Store(&g)
	deliver(t, "連打の下で initiator → responder", i, r, macI)
	deliver(t, "連打の下で responder → initiator", r, i, macR)

	// 鍵更新 (150ms ごと) を 4 回
	waitFor(t, "連打の下での鍵更新", 5*time.Second, func() bool { return i.e.St.HsOK.Load() >= 5 && st.HsOK.Load() >= 4 })
	deliver(t, "鍵更新のあと initiator → responder", i, r, macI)

	// 再接続 (initiator の再起動)
	i.stop()
	okBefore := st.HsOK.Load()
	i2 := startNode(t, icfg, listen(t))
	waitFor(t, "連打の下での再接続", 2*time.Second, func() bool { return i2.e.Established() && st.HsOK.Load() > okBefore })
	deliver(t, "再接続のあと initiator → responder", i2, r, macI)
	deliver(t, "再接続のあと responder → initiator", r, i2, macR)

	secs := time.Since(start).Seconds()
	rej := st.HsRejectMAC.Load()
	t.Logf("連打 %.1f 秒: 送った数=%d 検証値で拒否=%d (毎秒 %.0f) 流し直しで拒否=%d 上限超え=%d", secs, sent.Load(), rej, float64(rej)/secs, st.HsRejectReplay.Load(), st.HsRejectRate.Load())
	if float64(rej)/secs < 10*hsPerSecond {
		t.Fatalf("連打が枠を十分に超えていない (試験として弱い): 毎秒 %.0f", float64(rej)/secs)
	}
	if st.HsRejectReplay.Load() == 0 {
		t.Fatal("流し直しが届いていない (試験として弱い)")
	}
	if st.HsRejectRate.Load() != 0 {
		t.Fatalf("第三者の連打で、正規の開始メッセージが上限超えになった: %s", st.Line())
	}
}

// 入口で落とす 1 通の重さ (検証値の照合) と、通した 1 通の重さ (Noise 1 通目の読み取り = DH 2 回) の比較。
func BenchmarkInitGateReject(b *testing.B) {
	key, _ := initMACKey(make([]byte, 32), make([]byte, 32))
	msg := make([]byte, initLen)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		if initMACOK(key, msg) {
			b.Fatal("通った")
		}
	}
}

func BenchmarkInitNoiseRead(b *testing.B) {
	ki, _ := GenerateKeypair()
	kr, _ := GenerateKeypair()
	psk := make([]byte, 32)
	ci := Config{Initiator: true, Static: ki, PeerStatic: kr.Public, PSK: psk}
	cr := Config{Static: kr, PeerStatic: ki.Public, PSK: psk}
	key, _ := ci.macKey()
	a, err := ci.newInitAttempt(key, 1, 1)
	if err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		hs, _ := cr.handshake()
		if _, _, _, err := hs.ReadMessage(nil, a.msg[8:initNoiseEnd]); err != nil {
			b.Fatal(err)
		}
	}
}
