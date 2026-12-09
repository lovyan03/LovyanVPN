package tunnel

import (
	"bytes"
	"crypto/rand"
	"net/netip"
	"testing"
	"time"

	"github.com/flynn/noise"
)

// attemptState は initiator の進行中の試行の中身 (Noise の状態の実体・再送の予定) を取り出す。
func attemptState(e *Engine) (hs *noise.HandshakeState, sentAt int64, attempt int) {
	e.hsMu.Lock()
	defer e.hsMu.Unlock()
	if e.hs == nil {
		return nil, 0, e.hsAttempt
	}
	return e.hs.att.hs, e.hs.sentAt, e.hsAttempt
}

// 応答の入口 (wire v3): 検証値の無い・合わない応答は、進行中の試行の索引に当たっていても、Noise の読み取りにも
// 状態の作り直しにも進まずに落ちる。そのあと、同じ試行への正しい応答で確立する。
func TestResponseMACGateDropsForgeriesBeforeNoise(t *testing.T) {
	w := newWorld(t)
	fake := listen(t) // responder の代役
	cfg := w.initiator(addrOf(fake))
	cfg.HSRetry = 30 * time.Second // 試験の間に次の開始メッセージを出させない (同じ試行で確かめる)
	i := startNode(t, cfg, listen(t))
	init, from := readInit(t, fake)
	st := &i.e.St
	hs0, sent0, att0 := attemptState(i.e)
	if hs0 == nil {
		t.Fatal("進行中の試行が無い")
	}

	good := goodResp(t, w, init)
	otherPSK, _ := respMACKey(randKey(t), w.kr.Public)
	otherResp, _ := respMACKey(w.psk, keypair(t).Public)
	initKey, _ := initMACKey(w.psk, w.kr.Public) // 開始メッセージ用の鍵 (用途が違う)
	resign := func(d, key []byte) []byte { return respMAC(d[:respNoiseEnd], key, d) }
	copyOf := func(d []byte) []byte { return append([]byte(nil), d...) }
	random := make([]byte, respLen)
	rand.Read(random)
	random[0], random[1], random[2], random[3] = typeResp, 0, 0, 0
	copy(random[8:12], init[4:8])
	movedMAC := copyOf(good) // 本物の検証値を、中身 (送り手の索引) を 1 ビット変えた別の応答に付けた
	movedMAC[4] ^= 1
	flippedMAC := copyOf(good)
	flippedMAC[respLen-1] ^= 1

	n := uint64(0)
	for _, tc := range []struct {
		name string
		d    []byte
	}{
		{"検証値なし (全ゼロ)・一時公開鍵が全ゼロ", badDHResp(init, 0)},
		{"検証値なし (全ゼロ)・一時公開鍵が u=1", badDHResp(init, 1)},
		{"でたらめな中身", random},
		{"別の事前共有鍵で作った検証値", resign(copyOf(good), otherPSK)},
		{"別の responder の鍵で作った検証値", resign(copyOf(good), otherResp)},
		{"開始メッセージ用の鍵で作った検証値", resign(copyOf(good), initKey)},
		{"本物の検証値を別の中身に付けた", movedMAC},
		{"本物の応答の検証値を 1 ビット変えた", flippedMAC},
	} {
		for k := 0; k < 3; k++ {
			fake.WriteToUDP(tc.d, from)
			n++
		}
		waitFor(t, tc.name, time.Second, func() bool { return st.HsRejectRespMAC.Load() == n })
	}
	// 旧形式 (60 バイト、検証値なし) の応答は長さで落ちる。
	lenBefore := st.DropLen.Load()
	fake.WriteToUDP(good[:respNoiseEnd], from)
	waitFor(t, "旧形式の長さの応答の拒否", time.Second, func() bool { return st.DropLen.Load() == lenBefore+1 })

	// どれも Noise の読み取りへ進んでいない: 認証の拒否は 0、試行の状態は同じ実体のまま、再送の予定も動いていない。
	if st.HsRejectAuth.Load() != 0 || st.HsOK.Load() != 0 || i.e.Established() {
		t.Fatalf("検証値の合わない応答が Noise の読み取りへ進んだ、または確立した: %s", st.Line())
	}
	if hs1, sent1, att1 := attemptState(i.e); hs1 != hs0 || sent1 != sent0 || att1 != att0 {
		t.Fatalf("検証値の合わない応答で、進行中の試行の状態が動いた (Noise の状態を作り直した・試行が入れ替わった)")
	}

	fake.WriteToUDP(good, from)
	waitFor(t, "同じ試行の正しい応答で確立", time.Second, i.e.Established)
	if st.HsInitTx.Load() != 1 || st.HsOK.Load() != 1 || st.HsRejectAuth.Load() != 0 {
		t.Fatalf("別の試行で確立した、または正しい応答が拒否された: %s", st.Line())
	}
	if i.e.Peer() != addrOf(fake) {
		t.Fatalf("相手アドレスが違う: %s", i.e.Peer())
	}
}

// 設計の確認: 検証値は応答の流し直しを防ぐものではなく、防ぐ必要も無い。記録した本物の応答は検証値を通るが、
// 試行ごとに一時鍵が違うので、索引がたまたま同じ別の試行では Noise の復号が通らず、その試行も壊れない。
func TestRecordedGenuineResponseDoesNotFitAnotherAttempt(t *testing.T) {
	w := newWorld(t)
	cfg := w.initiator()
	key, _ := cfg.macKey()
	rkey, _ := cfg.respKey()
	const idx = 7 // 2 つの試行の索引を同じにする (実際には試行ごとに乱数で、これは流す側に最も都合のよい場合)
	a1, err := cfg.newInitAttempt(key, idx, 1000)
	if err != nil {
		t.Fatal(err)
	}
	a2, err := cfg.newInitAttempt(key, idx, 1001)
	if err != nil {
		t.Fatal(err)
	}
	recorded := goodResp(t, w, a1.msg) // 試行 1 への本物の応答を記録したもの
	if !respMACOK(rkey, recorded) {
		t.Fatal("本物の応答の検証値が合わない")
	}
	if be.Uint32(recorded[8:]) != idx {
		t.Fatal("試験の前提: 索引が合っていない")
	}
	for k := 0; k < 3; k++ {
		if _, _, ok := a2.readResp(recorded[12:respNoiseEnd]); ok {
			t.Fatal("別の試行への応答の流し直しで成立した")
		}
		if a2.hs == nil {
			t.Fatal("流し直しで試行の状態を失った")
		}
	}
	if _, _, ok := a2.readResp(goodResp(t, w, a2.msg)[12:respNoiseEnd]); !ok {
		t.Fatal("流し直しのあと、その試行への正しい応答が成立しない")
	}
	if _, _, ok := a1.readResp(recorded[12:respNoiseEnd]); !ok {
		t.Fatal("記録した応答が、元の試行でも成立しない (試験の前提が崩れている)")
	}
}

// 応答の形: responder が実際に返す応答は 76 バイトで、末尾 16 バイトが「それより前の全バイト」への検証値。
// 鍵は開始メッセージの検証値の鍵とは別。
func TestResponderAppendsResponseMAC(t *testing.T) {
	w, r, _ := pair(t)
	var resp []byte
	for _, d := range r.tap.datagrams() {
		if d[0] == typeResp {
			resp = d
		}
	}
	if len(resp) != respLen || respLen != 78 || respNoiseEnd != 62 {
		t.Fatalf("応答の長さ %d (respLen=%d)", len(resp), respLen)
	}
	rkey, _ := respMACKey(w.psk, w.kr.Public)
	ikey, _ := initMACKey(w.psk, w.kr.Public)
	if bytes.Equal(rkey, ikey) {
		t.Fatal("応答用と開始用の検証値の鍵が同じ")
	}
	if !respMACOK(rkey, resp) || respMACOK(ikey, resp) {
		t.Fatal("応答の検証値が、応答用の鍵で作られていない")
	}
	for k := 0; k < respNoiseEnd; k++ { // 検証値より前のどのバイトを変えても合わなくなる
		d := append([]byte(nil), resp...)
		d[k] ^= 0x80
		if respMACOK(rkey, d) {
			t.Fatalf("%d バイト目を変えても検証値が合う", k)
		}
	}
}

// Probe も検証値の合わない応答を Noise の読み取りへ進めない (成立もしない)。
func TestProbeIgnoresResponsesWithoutMAC(t *testing.T) {
	w := newWorld(t)
	fake := listen(t)
	go func() {
		buf := make([]byte, 2048)
		for {
			fake.SetReadDeadline(time.Now().Add(2 * time.Second))
			n, from, err := fake.ReadFromUDP(buf)
			if err != nil {
				return
			}
			if n != initLen {
				continue
			}
			cfg := w.responder()
			hs, _ := cfg.handshake()
			if _, _, _, err := hs.ReadMessage(nil, buf[8:initNoiseEnd]); err != nil {
				continue
			}
			out := make([]byte, 12, respLen)
			out[0] = typeResp
			copy(out[8:12], buf[4:8])
			out, _, _, _ = hs.WriteMessage(out, make([]byte, mtuLen))
			fake.WriteToUDP(append(out, make([]byte, respMACLen)...), from) // Noise としては正しいが、検証値が無い
		}
	}()
	good := Config{Static: w.ki, PeerStatic: w.kr.Public, PSK: w.psk}
	ok, _, err := Probe(good, listen(t), []netip.AddrPort{addrOf(fake)}, 2, 200*time.Millisecond)
	if err != nil || ok {
		t.Fatalf("検証値の無い応答で成立した ok=%v err=%v", ok, err)
	}
}

// 落とす 1 通の重さの比較: 検証値の照合 (wire v3 の偽応答) と、Noise の読み取り + 状態の作り直し (v2 までの偽応答)。
func BenchmarkRespGateReject(b *testing.B) {
	key, _ := respMACKey(make([]byte, 32), make([]byte, 32))
	msg := make([]byte, respLen)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		if respMACOK(key, msg) {
			b.Fatal("通った")
		}
	}
}

func BenchmarkRespNoiseReject(b *testing.B) {
	ki, _ := GenerateKeypair()
	kr, _ := GenerateKeypair()
	ci := Config{Initiator: true, Static: ki, PeerStatic: kr.Public, PSK: make([]byte, 32)}
	key, _ := ci.macKey()
	a, err := ci.newInitAttempt(key, 1, 1)
	if err != nil {
		b.Fatal(err)
	}
	bad := badDHResp(a.msg, 0)
	b.ResetTimer()
	for n := 0; n < b.N; n++ {
		if _, _, ok := a.readResp(bad[12:respNoiseEnd]); ok {
			b.Fatal("通った")
		}
	}
}
