package tunnel

import (
	"context"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func TestSinglePeerDesiredMTUPropagationClampAndRecovery(t *testing.T) {
	w := newWorld(t)
	rc := listen(t)
	rcfg := w.responder()
	rcfg.MaxFrame = 1400 + EthHdrLen
	rcfg.RejectAfter = 400 * time.Millisecond
	rcfg.Tick = 20 * time.Millisecond
	var mu sync.Mutex
	var got []int
	rcfg.OnEffectiveMTU = func(mtu int) {
		mu.Lock()
		got = append(got, mtu)
		mu.Unlock()
	}
	r := startNode(t, rcfg, rc)
	if r.e.EffectiveMTU() != 1400 {
		t.Fatalf("初期実効 MTU = %d, want 1400", r.e.EffectiveMTU())
	}

	// initiator が希望 MTU 1200 で接続 → 両端の実効 MTU が 1200 になる
	icfg := w.initiator(addrOf(rc))
	icfg.MaxFrame = 1200 + EthHdrLen
	icfg.RekeyAfter = 200 * time.Millisecond
	icfg.RejectAfter = 400 * time.Millisecond
	icfg.Tick = 20 * time.Millisecond
	i1 := startNode(t, icfg, listen(t))
	waitFor(t, "MTU 1200 で確立", 2*time.Second, func() bool { return i1.e.Established() && r.e.Established() })
	waitFor(t, "両端の実効 MTU が 1200 に揃う", 2*time.Second, func() bool { return r.e.EffectiveMTU() == 1200 && i1.e.EffectiveMTU() == 1200 })
	i1.stop()

	// 単一ピア停止 → RejectAfter (400ms) 経過で responder が自機上限 1400 に自動復帰
	waitFor(t, "単一ピア期限切れで responder 実効 MTU 1400 に復帰", 2*time.Second, func() bool { return r.e.EffectiveMTU() == 1400 })

	// initiator が responder 上限 (1400) を超える 1500 を希望 → 両端とも 1400 にクランプして双方向配送できる
	icfg2 := w.initiator(addrOf(rc))
	icfg2.MaxFrame = 1500 + EthHdrLen
	var initGot []int
	icfg2.OnEffectiveMTU = func(mtu int) { initGot = append(initGot, mtu) }
	i2 := startNode(t, icfg2, listen(t))
	waitFor(t, "MTU 1500 希望で両端とも実効 MTU 1400", 2*time.Second, func() bool {
		return i2.e.Established() && r.e.EffectiveMTU() == 1400 && i2.e.EffectiveMTU() == 1400
	})
	i2.link.emit(frameFrom(macI, 1400+EthHdrLen, 42))
	waitFor(t, "1400B フレームが responder に届く", 2*time.Second, func() bool { return r.link.received() == 1 })
	i2.stop()

	mu.Lock()
	defer mu.Unlock()
	if len(got) < 2 || got[0] != 1200 || got[1] != 1400 {
		t.Fatalf("responder OnEffectiveMTU 履歴 = %v, want [1200 1400 ...]", got)
	}
	if len(initGot) != 1 || initGot[0] != 1400 {
		t.Fatalf("initiator OnEffectiveMTU 履歴 = %v, want [1400]", initGot)
	}
}

func TestOutOfRangeDesiredMTURejectedAndUnpromotedNextNoEffect(t *testing.T) {
	w := newWorld(t)
	rc := listen(t)
	rcfg := w.responder()
	rcfg.MaxFrame = 1400 + EthHdrLen
	r := startNode(t, rcfg, rc)
	rogue := listen(t)
	to := rc.LocalAddr().(*net.UDPAddr)

	ic := w.initiator(addrOf(rc))
	key, err := ic.macKey()
	if err != nil {
		t.Fatal(err)
	}
	sendCustomInit := func(ts uint64, mtu uint16) {
		hs, err := ic.handshake()
		if err != nil {
			t.Fatal(err)
		}
		msg := make([]byte, 8, initLen)
		msg[0] = typeInit
		be.PutUint32(msg[4:], 0x11223344)
		var pl [initPayloadLen]byte
		be.PutUint64(pl[:tsLen], ts)
		be.PutUint16(pl[tsLen:], mtu)
		msg, _, _, err = hs.WriteMessage(msg, pl[:])
		if err != nil {
			t.Fatal(err)
		}
		msg = append(msg, pl[:tsLen]...)
		msg = initMAC(msg, key, msg)
		rogue.WriteToUDP(msg, to)
	}

	// 範囲外 MTU (575, 1501) は HsRejectAuth で無応答拒否
	for k, badMTU := range []uint16{MinMTU - 1, MaxMTU + 1} {
		sendCustomInit(uint64(1000+k), badMTU)
		waitFor(t, "範囲外 MTU 拒否", 2*time.Second, func() bool { return r.e.St.HsRejectAuth.Load() == uint64(k+1) })
		if r.e.St.HsRespTx.Load() != 0 {
			t.Fatalf("範囲外 MTU %d に応答を返した", badMTU)
		}
	}

	// 有効な 1200 の開始メッセージだけ送り、データパケットを送らない (未昇格 next) → 実効 MTU は変わらない
	sendCustomInit(2000, 1200)
	waitFor(t, "応答送信", 2*time.Second, func() bool { return r.e.St.HsRespTx.Load() == 1 })
	if r.e.EffectiveMTU() != 1400 {
		t.Fatalf("未昇格の next で実効 MTU が変わった: %d", r.e.EffectiveMTU())
	}
}

func TestMultiPeerEffectiveMTUMinAndRecovery(t *testing.T) {
	kr, err := GenerateKeypair()
	if err != nil {
		t.Fatal(err)
	}
	k1, _ := GenerateKeypair()
	k2, _ := GenerateKeypair()
	psk1, psk2 := randKey(t), randKey(t)
	rc := listen(t)
	local := netip.MustParsePrefix("10.99.2.1/24")

	var mu sync.Mutex
	var got []int
	cfg1 := Config{Static: kr, PeerStatic: k1.Public, PSK: psk1, MaxFrame: 1400 + EthHdrLen, RekeyAfter: 2 * time.Second, RejectAfter: 400 * time.Millisecond, Tick: 20 * time.Millisecond}
	cfg1.OnEffectiveMTU = func(mtu int) {
		mu.Lock()
		got = append(got, mtu)
		mu.Unlock()
	}
	cfg2 := Config{Static: kr, PeerStatic: k2.Public, PSK: psk2, MaxFrame: 1400 + EthHdrLen, RekeyAfter: 2 * time.Second, RejectAfter: 400 * time.Millisecond, Tick: 20 * time.Millisecond}

	linkR := &fakeLink{}
	engines, err := NewResponder([]ResponderPeer{
		{Config: cfg1, IP: netip.MustParseAddr("10.99.2.2"), MAC: macI},
		{Config: cfg2, IP: netip.MustParseAddr("10.99.2.3"), MAC: macR},
	}, local, rc, linkR, linkR)
	if err != nil {
		t.Fatal(err)
	}
	rCtx, rCancel := context.WithCancel(context.Background())
	stopR := make(chan struct{})
	go func() {
		defer close(stopR)
		engines[0].Run(rCtx)
	}()
	t.Cleanup(func() {
		rCancel()
		rc.Close()
		<-stopR
	})

	// ピア 1 (MTU 1400) が接続 → 実効 MTU は 1400 のまま
	i1Cfg := Config{Initiator: true, Static: k1, PeerStatic: kr.Public, PSK: psk1, MaxFrame: 1400 + EthHdrLen,
		Endpoints: func() []netip.AddrPort { return []netip.AddrPort{addrOf(rc)} }, RekeyAfter: 200 * time.Millisecond, RejectAfter: 400 * time.Millisecond, Tick: 20 * time.Millisecond}
	i1 := startNode(t, i1Cfg, listen(t))
	waitFor(t, "peer1 確立", 2*time.Second, func() bool { return i1.e.Established() && engines[0].Established() })
	if engines[0].EffectiveMTU() != 1400 {
		t.Fatalf("peer1 のみ確立時の実効 MTU = %d, want 1400", engines[0].EffectiveMTU())
	}

	// ピア 2 (MTU 1200) が接続 → グループ実効 MTU が 1200 へ低下
	i2Cfg := Config{Initiator: true, Static: k2, PeerStatic: kr.Public, PSK: psk2, MaxFrame: 1200 + EthHdrLen,
		Endpoints: func() []netip.AddrPort { return []netip.AddrPort{addrOf(rc)} }, RekeyAfter: 200 * time.Millisecond, RejectAfter: 400 * time.Millisecond, Tick: 20 * time.Millisecond}
	i2 := startNode(t, i2Cfg, listen(t))
	waitFor(t, "peer2 確立で実効 MTU 1200", 2*time.Second, func() bool { return i2.e.Established() && engines[0].EffectiveMTU() == 1200 && engines[1].EffectiveMTU() == 1200 })

	// ピア 2 を停止 → RejectAfter (400ms) 経過でピア 1 (1400) の実効 MTU 1400 へ自動復帰
	i2.stop()
	waitFor(t, "peer2 期限切れで実効 MTU 1400 に復帰", 2*time.Second, func() bool { return engines[0].EffectiveMTU() == 1400 && engines[1].EffectiveMTU() == 1400 })
	i1.stop()

	mu.Lock()
	defer mu.Unlock()
	if len(got) < 2 || got[0] != 1200 || got[len(got)-1] != 1400 {
		t.Fatalf("マルチピア OnEffectiveMTU 履歴 = %v, want [1200 ... 1400]", got)
	}
}

func TestRxLossAndReorderStats(t *testing.T) {
	w, r, i := pair(t)
	_ = w
	for k := 0; k < 3; k++ {
		i.link.emit(frameFrom(macI, 100, byte(k)))
	}
	waitFor(t, "3 フレーム受信", 2*time.Second, func() bool { return r.link.received() == 3 })
	if r.e.St.RxUnique.Load() < 4 {
		t.Fatalf("RxUnique=%d, want >=4", r.e.St.RxUnique.Load())
	}
	if r.e.St.RxGap.Load() != 0 || r.e.St.RxReorder.Load() != 0 {
		t.Fatalf("通常順序で gap=%d reorder=%d (want 0, 0)", r.e.St.RxGap.Load(), r.e.St.RxReorder.Load())
	}

	s := i.e.cur.Load()
	baseCtr := s.sendCtr.Add(3) - 3
	sendWithCtr := func(ctr uint64, b byte) {
		buf := make([]byte, dataHdrLen+100+tagLen)
		hdr := buf[:dataHdrLen]
		hdr[0], hdr[1], hdr[2], hdr[3] = typeData, 0, 0, 0
		be.PutUint32(hdr[4:], s.remoteIdx)
		be.PutUint64(hdr[8:], ctr)
		out := s.send.Encrypt(hdr, ctr, hdr, frameFrom(macI, 100, b))
		if _, err := i.e.conn.WriteToUDPAddrPort(out, i.e.Peer()); err != nil {
			t.Fatalf("WriteToUDPAddrPort failed: %v", err)
		}
	}
	sendWithCtr(baseCtr+2, 10)
	waitFor(t, "gap=2 を観測", 2*time.Second, func() bool { return r.e.St.RxGap.Load() == 2 })
	sendWithCtr(baseCtr+1, 11)
	waitFor(t, "reorder=1 を観測", 2*time.Second, func() bool { return r.e.St.RxReorder.Load() == 1 })
	if missing := r.e.St.RxGap.Load() - r.e.St.RxReorder.Load(); missing != 1 {
		t.Fatalf("残欠番 = %d, want 1 (gap=%d reorder=%d)", missing, r.e.St.RxGap.Load(), r.e.St.RxReorder.Load())
	}
}
