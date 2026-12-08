package main

import (
	"bytes"
	"context"
	"encoding/binary"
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

// ---------------------------------------------------------------- 経路表のダンプ (複製の下に隠れた経路)

// rt は経路表のダンプの 1 本を作る (ホスト経路は "10.99.1.1" のようにマスクなしで書く)。
func rt(dest, gw, ifc, flags string) routeEntry {
	var p netip.Prefix
	switch {
	case dest == "default":
		p = netip.MustParsePrefix("0.0.0.0/0")
	case strings.Contains(dest, "/"):
		p = netip.MustParsePrefix(dest).Masked()
	default:
		p = netip.PrefixFrom(netip.MustParseAddr(dest), 32)
	}
	e := routeEntry{prefix: p, routeInfo: routeInfo{dest: dest, gateway: gw, iface: ifc, flags: map[string]bool{}, rawFlags: "<" + flags + ">"}}
	for _, f := range strings.Split(flags, ",") {
		e.flags[f] = true
	}
	return e
}

// dumpOf は経路表のダンプの代役: 既定経路 (主の回線 en9 と、en0 に限ったもの) と、渡した経路を返す。
func dumpOf(extra ...routeEntry) routeDump {
	return func() ([]routeEntry, error) {
		return append([]routeEntry{
			rt("default", "192.0.2.1", "en9", "UP,GATEWAY,STATIC,PRCLONING,GLOBAL"),
			rt("default", "192.0.2.1", "en0", "UP,GATEWAY,STATIC,PRCLONING,IFSCOPE,GLOBAL"),
		}, extra...), nil
	}
}

// 複製の下に隠れた親の経路: サブネットの一部を覆う狭い経路 (既定経路と同じ出口) があり、その全宛先が複製済み。
// 宛先ごとの問い合わせは複製しか返さない (親は 1 回も返らない)。親は経路表のダンプで見つけて拒否する。
func TestCheckRoutesFindsParentHiddenByClones(t *testing.T) {
	_, subnet, _ := net.ParseCIDR("10.99.1.2/24")
	const cloneFlags = "UP,GATEWAY,HOST,DONE,WASCLONED,IFSCOPE,IFREF,GLOBAL"
	clone := func(ip string) string {
		return "   route to: " + ip + "\ndestination: " + ip + "\n    gateway: 192.0.2.1\n  interface: en0\n      flags: <" + cloneFlags + ">\n"
	}
	// 問い合わせの側: .2 と .3 は複製 (親の STATIC は子に残らない)。サブネット全体と、ほかの宛先は既定経路。
	hidden := func() *tableRoutes {
		return &tableRoutes{out: map[string]string{
			"default": routeDefaultEn9, "-ifscope en0 default": routeDefaultEn0,
			"10.99.1.2": clone("10.99.1.2"), "10.99.1.3": clone("10.99.1.3"),
		}}
	}
	parent := rt("10.99.1.2/31", "192.0.2.1", "en0", "UP,GATEWAY,STATIC")

	t.Run("親の全宛先が複製済みでも、経路表に見える親で止まる", func(t *testing.T) {
		f := hidden()
		ignored, err := (&routeChecker{query: f.query, dump: dumpOf(parent)}).check(subnet)
		want := "経路表の 10.99.1.2/31 → destination=10.99.1.2/31 gateway=192.0.2.1 interface=en0 flags=<UP,GATEWAY,STATIC>"
		if !errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), want) || ignored != nil {
			t.Fatalf("隠れた親を見つけない: ignored=%v err=%v", ignored, err)
		}
		// 問い合わせは親を 1 回も返していない (全部が既定経路か複製)。見つけたのはダンプの側
		if strings.Contains(err.Error(), "10.99.1.2 → ") || strings.Contains(err.Error(), "10.99.1.3 → ") {
			t.Fatalf("複製そのものを競合に数えた: %v", err)
		}
		if err := checkRoutes(subnet, hidden().query, dumpOf(parent)); !errors.Is(err, errRouteOverlap) {
			t.Fatalf("checkRoutes: %v", err)
		}
	})
	// 同じ問い合わせの結果でも、経路表に親が無ければ (= 本当に既定経路の複製) 通す。複製を無視する条件は変えていない
	t.Run("親が経路表に無ければ、同じ複製は通す", func(t *testing.T) {
		ignored, err := (&routeChecker{query: hidden().query, dump: dumpOf()}).check(subnet)
		if err != nil || len(ignored) != 2 || ignored[0].dest != "10.99.1.2" || ignored[1].dest != "10.99.1.3" {
			t.Fatalf("ignored=%v err=%v", ignored, err)
		}
	})

	for name, e := range map[string]routeEntry{
		"広い側の半分 (/25)":                   rt("10.99.1.0/25", "192.0.2.1", "en0", "UP,GATEWAY,STATIC"),
		"サブネットと同じ範囲で、直結":                 rt("10.99.1.0/24", "link#18", "en0", "UP,CLONING,STATIC,IFSCOPE"),
		"サブネットを含む広い経路 (/16)":             rt("10.99.0.0/16", "10.8.0.1", "utun9", "UP,GATEWAY,STATIC"),
		"他の VPN が配る /1":                  rt("0.0.0.0/1", "10.8.0.1", "utun9", "UP,GATEWAY,STATIC"),
		"静的なホスト経路 (複製と同じ宛先・同じ出口)":        rt("10.99.1.2", "192.0.2.1", "en0", "UP,GATEWAY,HOST,STATIC"),
		"複製の形だが、ゲートウェイが既定経路と違うホスト経路":     rt("10.99.1.9", "192.0.2.254", "en0", cloneFlags),
		"直結の経路から複製されたホスト経路 (GATEWAY なし)": rt("10.99.1.9", "aa:bb:cc:dd:ee:ff", "en0", "UP,HOST,LLINFO,WASCLONED,IFSCOPE"),
	} {
		t.Run("経路表の競合: "+name, func(t *testing.T) {
			ignored, err := (&routeChecker{query: hidden().query, dump: dumpOf(e)}).check(subnet)
			if !errors.Is(err, errRouteOverlap) || ignored != nil || !strings.Contains(err.Error(), "経路表の "+e.prefix.String()+" → destination="+e.dest+" ") {
				t.Fatalf("競合として止まらない: ignored=%v err=%v", ignored, err)
			}
		})
	}

	t.Run("サブネットに掛からない経路と既定経路は競合でない", func(t *testing.T) {
		dump := dumpOf(
			rt("10.99.0.0/24", "192.0.2.1", "en0", "UP,GATEWAY,STATIC"), // 隣の範囲
			rt("10.99.2.0/23", "192.0.2.1", "en0", "UP,GATEWAY,STATIC"),
			rt("10.99.2.1", "192.0.2.1", "en0", "UP,GATEWAY,HOST,STATIC"),
			rt("192.0.2.0/24", "link#15", "en9", "UP,CLONING,STATIC"),
			rt("127.0.0.0/8", "127.0.0.1", "lo0", "UP,CLONING,STATIC"),
			rt("224.0.0.0/4", "link#15", "en9", "UP,CLONING,STATIC,MULTICAST"),
			rt("default", "link#38", "utun6", "UP,CLONING,STATIC,IFSCOPE,GLOBAL"), // 範囲つきの既定経路
		)
		if ignored, err := (&routeChecker{query: (&tableRoutes{}).query, dump: dump}).check(subnet); err != nil || len(ignored) != 0 {
			t.Fatalf("ignored=%v err=%v", ignored, err)
		}
	})
	// ダンプに複製そのものが出た場合 (実測では出ない) も、問い合わせと同じ厳格な条件で扱い、同じ経路は 1 回だけ数える
	t.Run("経路表に出た複製は、問い合わせと同じ条件で見なさない", func(t *testing.T) {
		dump := dumpOf(rt("10.99.1.2", "192.0.2.1", "en0", cloneFlags), rt("10.99.1.3", "192.0.2.1", "en0", cloneFlags))
		ignored, err := (&routeChecker{query: hidden().query, dump: dump}).check(subnet)
		if err != nil || len(ignored) != 2 {
			t.Fatalf("ignored=%v err=%v", ignored, err)
		}
	})
	// 経路表を読めなかったら、隠れた親が無いことを確かめられない。「重なりなし」とも「重なり」とも言わず、検査の失敗にする
	t.Run("経路表を読めなければ検査の失敗", func(t *testing.T) {
		bad := func() ([]routeEntry, error) { return nil, errors.New("sysctl NET_RT_DUMP: operation not permitted") }
		for name, dump := range map[string]routeDump{"失敗": bad, "手段なし": nil} {
			f := hidden()
			ignored, err := (&routeChecker{query: f.query, dump: dump}).check(subnet)
			if err == nil || errors.Is(err, errRouteOverlap) || ignored != nil || !strings.Contains(err.Error(), "複製の下に隠れた経路が無いことを確かめられない") {
				t.Fatalf("%s: 失敗として返らない: ignored=%v err=%v", name, ignored, err)
			}
			if err := checkRoutes(subnet, (&fakeRoutes{}).query, dump); err == nil || errors.Is(err, errRouteOverlap) {
				t.Fatalf("%s: 複製が無くても、読めなければ失敗: %v", name, err)
			}
		}
		if _, err := checkOverlap("198.51.100.1/28", (&fakeRoutes{}).query, bad); err == nil || !strings.Contains(err.Error(), "経路表を読めない") {
			t.Fatalf("checkOverlap: %v", err)
		}
	})
	// 削除して引き直す形ではない: 問い合わせは読み取りだけで、宛先ごとに 1 回ずつ
	t.Run("経路を変える問い合わせを出さない", func(t *testing.T) {
		f := hidden()
		(&routeChecker{query: f.query, dump: dumpOf(parent)}).check(subnet)
		seen := map[string]int{}
		for _, a := range f.asked {
			if seen[a]++; seen[a] > 1 || strings.Contains(a, "delete") || strings.Contains(a, "add") {
				t.Fatalf("問い合わせ %q (%d 回目)", a, seen[a])
			}
		}
	})
}

// ribMsg は NET_RT_DUMP の 1 本を作る。addrs は宛先・ゲートウェイ・マスクの順 (nil は「無い」)。
func ribMsg(flags uint32, index int, addrs ...[]byte) []byte {
	b := make([]byte, syscall.SizeofRtMsghdr)
	b[ribOffVersion] = syscall.RTM_VERSION
	binary.NativeEndian.PutUint16(b[ribOffIndex:], uint16(index))
	binary.NativeEndian.PutUint32(b[ribOffFlags:], flags)
	var bitsSet uint32
	for i, a := range addrs {
		if a == nil {
			continue
		}
		bitsSet |= 1 << i
		pad := max((len(a)+3)&^3, 4)
		b = append(b, a...)
		b = append(b, make([]byte, pad-len(a))...)
	}
	binary.NativeEndian.PutUint32(b[ribOffAddrs:], bitsSet)
	binary.NativeEndian.PutUint16(b[ribOffMsglen:], uint16(len(b)))
	return b
}

func sin(a, b, c, d byte) []byte {
	return []byte{16, syscall.AF_INET, 0, 0, a, b, c, d, 0, 0, 0, 0, 0, 0, 0, 0}
}
func sdl(index byte) []byte {
	return []byte{20, syscall.AF_LINK, index, 0, 6, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}
}

// 経路表のダンプの読み取り。バイト列の形は、実機 (macOS 27) の NET_RT_DUMP で採ったものと同じ (マスクは末尾の 0 を省く)。
func TestParseRIB(t *testing.T) {
	names := func(i int) string { return map[int]string{15: "en9", 18: "en0", 30: "feth1100", 1: "lo0"}[i] }
	var rib []byte
	rib = append(rib, ribMsg(0x40010803, 15, sin(0, 0, 0, 0), sin(192, 0, 2, 1), []byte{0})...)                                 // default (マスクの長さ 0)
	rib = append(rib, ribMsg(0x41010803, 18, sin(0, 0, 0, 0), sin(192, 0, 2, 1), []byte{0})...)                                 // default (en0 に限る)
	rib = append(rib, ribMsg(0x101, 30, sin(10, 99, 1, 0), sdl(30), []byte{7, 255, 255, 255, 255, 255, 255})...)                   // 10.99.1/24
	rib = append(rib, ribMsg(0x901, 15, sin(100, 64, 0, 0), sdl(15), []byte{6, 255, 255, 255, 255, 192})...)                       // 100.64/10
	rib = append(rib, ribMsg(0x901, 1, sin(127, 0, 0, 0), sin(127, 0, 0, 1), []byte{5, 255, 255, 255, 255})...)                    // 127/8
	rib = append(rib, ribMsg(0x800901, 15, sin(224, 0, 0, 0), sdl(15), []byte{5, 255, 255, 255, 240})...)                          // 224.0.0/4
	rib = append(rib, ribMsg(0x901, 15, sin(192, 0, 2, 17), sdl(15), []byte{8, 255, 255, 255, 255, 255, 255, 255})...)          // /32 (マスクつき)
	rib = append(rib, ribMsg(0x200005, 1, sin(127, 0, 0, 1), sin(127, 0, 0, 1), nil)...)                                           // ホスト経路 (マスクなし)
	rib = append(rib, ribMsg(0x803, 18, sin(10, 99, 1, 2), sin(192, 0, 2, 1), []byte{8, 255, 255, 255, 255, 255, 255, 254})...) // 10.99.1.2/31
	v6 := append([]byte{28, syscall.AF_INET6}, make([]byte, 26)...)
	rib = append(rib, ribMsg(0x803, 18, v6, v6, []byte{0})...) // IPv6 は読み飛ばす
	got, err := parseRIB(rib, names)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range got {
		lines = append(lines, e.prefix.String()+" "+e.String())
	}
	want := []string{
		"0.0.0.0/0 destination=default gateway=192.0.2.1 interface=en9 flags=<UP,GATEWAY,STATIC,PRCLONING,GLOBAL>",
		"0.0.0.0/0 destination=default gateway=192.0.2.1 interface=en0 flags=<UP,GATEWAY,STATIC,PRCLONING,IFSCOPE,GLOBAL>",
		"10.99.1.0/24 destination=10.99.1.0/24 gateway=link#30 interface=feth1100 flags=<UP,CLONING>",
		"100.64.0.0/10 destination=100.64.0.0/10 gateway=link#15 interface=en9 flags=<UP,CLONING,STATIC>",
		"127.0.0.0/8 destination=127.0.0.0/8 gateway=127.0.0.1 interface=lo0 flags=<UP,CLONING,STATIC>",
		"224.0.0.0/4 destination=224.0.0.0/4 gateway=link#15 interface=en9 flags=<UP,CLONING,STATIC,MULTICAST>",
		"192.0.2.17/32 destination=192.0.2.17 gateway=link#15 interface=en9 flags=<UP,CLONING,STATIC>",
		"127.0.0.1/32 destination=127.0.0.1 gateway=127.0.0.1 interface=lo0 flags=<UP,HOST,LOCAL>",
		"10.99.1.2/31 destination=10.99.1.2/31 gateway=192.0.2.1 interface=en0 flags=<UP,GATEWAY,STATIC>",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("読み取った経路:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
	if !got[8].flags["STATIC"] || got[8].flags["HOST"] || !got[7].flags["HOST"] {
		t.Fatalf("フラグ: %v / %v", got[8].flags, got[7].flags)
	}
	// 読み取った結果を、そのまま経路の検査に渡せる: 10.99.1.2/31 と feth の /24 が、10.99.1.0/24 と重なる
	_, subnet, _ := net.ParseCIDR("10.99.1.2/24")
	err = checkRoutes(subnet, (&tableRoutes{}).query, func() ([]routeEntry, error) { return got, nil })
	if !errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), "経路表の 10.99.1.2/31") || !strings.Contains(err.Error(), "経路表の 10.99.1.0/24") {
		t.Fatalf("err=%v", err)
	}

	// 読み取れないものは、分かった分を返さずにエラーにする
	ok := ribMsg(0x803, 18, sin(10, 0, 0, 0), sin(192, 0, 2, 1), []byte{5, 255, 255, 255, 255})
	badVersion := append([]byte(nil), ok...)
	badVersion[ribOffVersion] = 99
	shortLen := append([]byte(nil), ok...)
	binary.NativeEndian.PutUint16(shortLen[ribOffMsglen:], 8)
	longAddr := ribMsg(0x803, 18, []byte{200, syscall.AF_INET, 0, 0})
	for name, b := range map[string][]byte{
		"途中で切れている":       append(append([]byte(nil), ok...), ok[:20]...),
		"長さが残りより長い":      ok[:len(ok)-4],
		"長さがヘッダより短い":     shortLen,
		"版が違う":           badVersion,
		"アドレスが途中で切れている":  longAddr,
		"マスクが連続していない":    ribMsg(0x803, 18, sin(10, 0, 0, 0), sin(192, 0, 2, 1), []byte{8, 255, 255, 255, 255, 0, 255, 0}),
		"ホスト経路でなくマスクも無い": ribMsg(0x803, 18, sin(10, 99, 1, 0), sin(192, 0, 2, 1), nil),
	} {
		if got, err := parseRIB(b, names); err == nil || got != nil {
			t.Errorf("%s: エラーにならない: %v", name, got)
		}
	}
	if got, err := parseRIB(nil, names); err != nil || len(got) != 0 {
		t.Fatalf("空: %v %v", got, err)
	}
}

// 実物の経路表を読む (読み取りだけ。root 不要)。`route -n get` の結果と突き合わせて、読み取りの形が合っていることを確かめる。
func TestDumpRoutesReal(t *testing.T) {
	entries, err := dumpRoutes()
	if err != nil {
		t.Fatalf("実物の経路表を読めない: %v", err)
	}
	loop := false
	for _, e := range entries {
		if e.iface == "lo0" && e.prefix.Overlaps(netip.MustParsePrefix("127.0.0.0/8")) && e.prefix.Bits() > 0 {
			loop = true
		}
		if !e.prefix.IsValid() || e.dest == "" || e.iface == "" || !e.flags["UP"] {
			t.Errorf("読み取りがおかしい経路: %s %s", e.prefix, e)
		}
	}
	if !loop {
		t.Errorf("lo0 の 127/8 の経路が見つからない (%d 本)", len(entries))
	}
	// 既定経路があれば、`route -n get default` が返すゲートウェイ・出口と同じものがダンプにもある
	out, err := routeGet("default")
	def := parseRoute(out)
	if err != nil || def.dest != "default" {
		t.Logf("既定経路が無い端末 (突き合わせを省く): %v %q", err, strings.TrimSpace(out))
		return
	}
	for _, e := range entries {
		if e.prefix.Bits() == 0 && e.dest == "default" && e.gateway == def.gateway && e.iface == def.iface && e.flags["GATEWAY"] == def.flags["GATEWAY"] && !e.flags["IFSCOPE"] {
			return
		}
	}
	t.Errorf("`route -n get default` の既定経路 (%s) が、経路表のダンプに無い: %v", def, entries)
}

// ---------------------------------------------------------------- 書き込みの側の劣化

// 読み取りは通っている (読むものが無いだけ) のに、書き込みだけが失敗し続ける場合。
// 劣化は読み取りの成功では解けず、書き込みの成功で解ける。状態 JSON と status の終了コード・文言に出る。
func TestDataPlaneWriteFailureDegrades(t *testing.T) {
	h := newDPHarness(t)
	now := func() time.Time { h.mu.Lock(); defer h.mu.Unlock(); return h.now }
	status := func() (*statusDoc, int, string) {
		d := &statusDoc{Schema: statusSchema, State: stateRunning, Established: true, UpdatedAt: now().Format(time.RFC3339Nano), IntervalSec: 5, DataPlane: h.dp.doc()}
		return d, statusCode(d, now()), formatStatus(d, now())
	}
	write := func(wantErr bool) {
		t.Helper()
		if err := h.dp.WriteFrame([]byte("frame")); (err != nil) != wantErr {
			t.Fatalf("書き込み: err=%v (失敗するはず=%v)", err, wantErr)
		}
	}
	if d, rc, _ := status(); rc != rcStatusConnected || d.DataPlane.WriteState != dpOK || d.DataPlane.WriteFailRun != 0 {
		t.Fatalf("始めの状態: rc=%d %+v", rc, d.DataPlane)
	}

	// 続けて失敗しても、決めた回数に届くまでは劣化としない。成功すれば数え直す
	h.dev(0).failWrites(syscall.ENOBUFS)
	for i := 0; i < dpWriteFailRun-1; i++ {
		write(true)
	}
	if d, rc, _ := status(); rc != rcStatusConnected || d.DataPlane.State != dpOK || d.DataPlane.WriteState != dpOK || d.DataPlane.WriteFailRun != dpWriteFailRun-1 {
		t.Fatalf("%d 回の失敗で劣化にした: rc=%d %+v", dpWriteFailRun-1, rc, d.DataPlane)
	}
	h.dev(0).failWrites(nil)
	write(false)
	if d := h.dp.doc(); d.WriteFailRun != 0 || d.WriteErrorCount != dpWriteFailRun-1 || d.WriteDegradedCount != 0 {
		t.Fatalf("成功で数え直していない: %+v", d)
	}

	// 書き込みだけが失敗し続ける (読み取りは空で正常)
	h.dev(0).failWrites(syscall.ENETDOWN)
	for i := 0; i < dpWriteFailRun; i++ {
		write(true)
		h.read() // 合間の読み取りは通る
	}
	d, rc, out := status()
	if rc != rcStatusNoSession || d.DataPlane.State != dpError || d.DataPlane.WriteState != dpError || d.DataPlane.WriteFailRun != dpWriteFailRun ||
		d.DataPlane.WriteDegradedCount != 1 || d.DataPlane.ReadErrorCount != 0 || !strings.Contains(d.DataPlane.LastError, "書き込み: network is down") {
		t.Fatalf("書き込みが失敗し続けているのに: rc=%d %+v", rc, d.DataPlane)
	}
	for _, want := range []string{
		"接続中だが通信できない — 鍵はあるが、データ面 (feth + BPF) が書き込みに失敗し続けている (dataplane=error)",
		"state=error ← 劣化: 搬送側への書き込みが失敗し続けている",
		fmt.Sprintf("state=error (続けて失敗 %d 回 / 劣化に入った回数 1)", dpWriteFailRun),
		"書き込み: network is down",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("表示に %q が無い:\n%s", want, out)
		}
	}
	if strings.Contains(out, "読み取りが失敗し続けている") {
		t.Errorf("読み取りの失敗として表示している:\n%s", out)
	}
	// 読み取りがいくら通っても (読むものが無い場合も、フレームが読めた場合も)、書き込みの劣化は解けない
	for i := 0; i < 50; i++ {
		h.read()
	}
	h.dev(0).in <- []byte("in")
	if got := h.read(); len(got) != 1 {
		t.Fatalf("読み取り: %q", got)
	}
	h.advance(time.Hour)
	h.read()
	if d, rc, _ := status(); rc != rcStatusNoSession || d.DataPlane.State != dpError || d.DataPlane.WriteState != dpError {
		t.Fatalf("読み取りが通っただけで、書き込みの劣化が消えた: rc=%d %+v", rc, d.DataPlane)
	}
	if line := h.dp.line(); !strings.HasPrefix(line, fmt.Sprintf("dp=error dp_read_err=0 dp_write_err=%d dp_write_run=%d ", 2*dpWriteFailRun-1, dpWriteFailRun)) {
		t.Fatalf("stats の項目: %s", line)
	}
	// 鍵が無いときは、従来どおり「未接続」
	d, _, _ = status()
	d.Established = false
	if out := formatStatus(d, now()); !strings.Contains(out, "未接続") || statusCode(d, now()) != rcStatusNoSession {
		t.Fatalf("未接続の表示:\n%s", out)
	}

	// 状態 JSON の項目名と、実物のバイナリの status (終了コードと文言)
	dir := t.TempDir()
	path := filepath.Join(dir, statusName)
	bin := func(wantRC int, wants ...string) {
		t.Helper()
		d := statusDoc{Schema: statusSchema, State: stateRunning, Established: true, UpdatedAt: time.Now().Format(time.RFC3339Nano), IntervalSec: 5, DataPlane: h.dp.doc()}
		if err := writeStatus(path, d); err != nil {
			t.Fatal(err)
		}
		out, rc := run(t, "status", "-var", dir)
		if rc != wantRC {
			t.Fatalf("status の終了コード %d (期待 %d)\n%s", rc, wantRC, out)
		}
		for _, want := range wants {
			if !strings.Contains(out, want) {
				t.Errorf("status の出力に %q が無い:\n%s", want, out)
			}
		}
	}
	bin(rcStatusNoSession, "接続中だが通信できない", "書き込みに失敗し続けている (dataplane=error)", "搬送側への書き込みが失敗し続けている")
	raw, _ := os.ReadFile(path)
	for _, want := range []string{`"state": "error"`, `"write_state": "error"`, fmt.Sprintf(`"write_fail_run": %d`, dpWriteFailRun), `"write_degraded_count": 1`, fmt.Sprintf(`"write_error_count": %d`, 2*dpWriteFailRun-1)} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("JSON に %s が無い:\n%s", want, raw)
		}
	}
	if out, rc := run(t, "status", "-var", dir, "-json"); rc != rcStatusNoSession || !strings.Contains(out, `"write_state": "error"`) {
		t.Fatalf("status -json: rc=%d\n%s", rc, out)
	}

	// 書き込みが 1 回通れば回復する
	h.dev(0).failWrites(nil)
	write(false)
	if d, rc, out := status(); rc != rcStatusConnected || d.DataPlane.State != dpOK || d.DataPlane.WriteState != dpOK || d.DataPlane.WriteFailRun != 0 ||
		d.DataPlane.WriteDegradedCount != 1 || !strings.Contains(out, "接続中\n") || !strings.Contains(out, "state=ok (続けて失敗 0 回 / 劣化に入った回数 1)") {
		t.Fatalf("書き込みが通ったのに回復しない: rc=%d %+v\n%s", rc, d.DataPlane, out)
	}
	bin(rcStatusConnected, "接続中\n", "state=ok\n")
	log := h.log()
	for _, want := range []string{
		fmt.Sprintf("搬送側への書き込みが %d 回続けて失敗した (network is down)", dpWriteFailRun),
		fmt.Sprintf("搬送側への書き込みが通るようになった (続けて失敗 %d 回、失敗は通算 %d 回)", dpWriteFailRun, 2*dpWriteFailRun-1),
	} {
		if !strings.Contains(log, want) {
			t.Errorf("記録に %q が無い:\n%s", want, log)
		}
	}
	if f := h.fatals(); len(f) != 0 || len(h.opens()) != 1 {
		t.Fatalf("書き込みの失敗だけで、付け直しか終了に進んだ: fatal=%v open=%d 回", f, len(h.opens()))
	}
}

// 読み取りの側と書き込みの側は、別々に劣化し、別々に回復する。
func TestDataPlaneReadAndWriteRecoverSeparately(t *testing.T) {
	h := newDPHarness(t)
	failWrites := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			if h.dp.WriteFrame([]byte("x")) == nil {
				t.Fatal("書き込みが通った")
			}
		}
	}
	readErr := func() {
		t.Helper()
		h.dev(len(h.opens()) - 1).readErr = []error{syscall.EIO}
		if _, err := h.dp.ReadFrames(func([]byte) {}); !errors.Is(err, syscall.EIO) {
			t.Fatalf("err=%v", err)
		}
	}

	// 読み取りの error は、書き込みの成功では解けない
	readErr()
	if err := h.dp.WriteFrame([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if d := h.dp.doc(); d.State != dpError || d.WriteState != dpOK {
		t.Fatalf("書き込みの成功で、読み取りの error が消えた: %+v", d)
	}
	// 両方が劣化 → 読み取りが通っても、書き込みの側が残る
	h.dev(0).failWrites(syscall.ENETDOWN)
	failWrites(dpWriteFailRun)
	h.read()
	if d := h.dp.doc(); d.State != dpError || d.WriteState != dpError || !strings.Contains(h.log(), "搬送側の読み取りが通るようになった") {
		t.Fatalf("読み取りだけ回復したあと: %+v\n%s", d, h.log())
	}
	// 書き込みが劣化したまま、読み取りがまた失敗 → 書き込みが通っても、読み取りの側が残る
	readErr()
	h.dev(0).failWrites(nil)
	if err := h.dp.WriteFrame([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if d := h.dp.doc(); d.State != dpError || d.WriteState != dpOK {
		t.Fatalf("書き込みだけ回復したあと: %+v", d)
	}
	h.read()
	if d := h.dp.doc(); d.State != dpOK || d.WriteState != dpOK {
		t.Fatalf("両方回復したあと: %+v", d)
	}

	// デバイスを付け直したら、書き込みの失敗は新しいデバイスで数え直す (古いデバイスの失敗を持ち越さない)
	h.dev(0).failWrites(syscall.ENETDOWN)
	failWrites(dpWriteFailRun)
	h.dev(0).kill()
	h.read()
	if d := h.dp.doc(); d.State != dpOK || d.WriteState != dpOK || d.WriteFailRun != 0 || d.ReattachCount != 1 || d.WriteDegradedCount != 2 {
		t.Fatalf("付け直したあと: %+v\n%s", d, h.log())
	}
	// 外れている間 (recovering) は、書き込みが劣化していても全体の状態は recovering
	h.mu.Lock()
	h.openErr = []error{syscall.EBUSY}
	h.mu.Unlock()
	h.dev(1).kill()
	h.read()
	failWrites(dpWriteFailRun)
	d := h.dp.doc()
	if d.State != dpRecovering || d.WriteState != dpError {
		t.Fatalf("外れている間: %+v", d)
	}
	sd := &statusDoc{Schema: statusSchema, State: stateRunning, Established: true, UpdatedAt: time.Now().Format(time.RFC3339Nano), IntervalSec: 5, DataPlane: d}
	if out := formatStatus(sd, time.Now()); statusCode(sd, time.Now()) != rcStatusNoSession || !strings.Contains(out, "止まっている (dataplane=recovering)") {
		t.Fatalf("表示:\n%s", out)
	}
	h.spin("付け直し", func() bool { return h.dp.doc().ReattachCount == 2 })
	if d := h.dp.doc(); d.State != dpOK || d.WriteState != dpOK {
		t.Fatalf("2 回目の付け直しのあと: %+v", d)
	}

	// 閉じたあとの書き込み (終了の途中) は、失敗には数えるが、搬送側の劣化には数えない
	h.dp.Close()
	for i := 0; i < 2*dpWriteFailRun; i++ {
		if err := h.dp.WriteFrame([]byte("x")); !errors.Is(err, errDataPlaneClosed) {
			t.Fatalf("err=%v", err)
		}
	}
	if d := h.dp.doc(); d.State != dpOK || d.WriteState != dpOK || d.WriteFailRun != 0 {
		t.Fatalf("閉じたあと: %+v", d)
	}
}

// 劣化と回復を繰り返しても、記録に出すのは決めた回数まで。状態 JSON の回数は数え続ける。
func TestDataPlaneWriteFlapLogIsBounded(t *testing.T) {
	h := newDPHarness(t)
	const rounds = dpWriteFlapLog + 4
	for r := 0; r < rounds; r++ {
		h.dev(0).failWrites(syscall.ENOBUFS)
		for i := 0; i < dpWriteFailRun+2; i++ {
			h.dp.WriteFrame([]byte("x"))
		}
		if d := h.dp.doc(); d.State != dpError || d.WriteState != dpError {
			t.Fatalf("%d 巡目: %+v", r, d)
		}
		h.dev(0).failWrites(nil)
		if err := h.dp.WriteFrame([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	log := h.log()
	if n := strings.Count(log, "回続けて失敗した"); n != dpWriteFlapLog {
		t.Errorf("劣化の記録 %d 行 (上限 %d)", n, dpWriteFlapLog)
	}
	if n := strings.Count(log, "書き込みが通るようになった"); n != dpWriteFlapLog {
		t.Errorf("回復の記録 %d 行 (上限 %d)", n, dpWriteFlapLog)
	}
	if n := strings.Count(log, "搬送側への書き込みに失敗 ("); n != dpWriteErrLog {
		t.Errorf("失敗の記録 %d 行 (上限 %d)", n, dpWriteErrLog)
	}
	if d := h.dp.doc(); d.WriteDegradedCount != rounds || d.WriteErrorCount != rounds*(dpWriteFailRun+2) || d.State != dpOK {
		t.Fatalf("%+v", d)
	}
}

// 並行の書き込み (失敗と成功が混ざる) と読み取り・状態の読み出しを、-race で通す。
func TestDataPlaneConcurrentWriteFailures(t *testing.T) {
	h := newDPHarness(t)
	var wg sync.WaitGroup
	stop := make(chan struct{})
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 400; i++ {
				h.dp.WriteFrame([]byte("x"))
				h.dp.doc()
				h.dp.line()
			}
		}()
	}
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				h.dev(0).failWrites(syscall.ENETDOWN)
			} else {
				h.dev(0).failWrites(nil)
			}
			h.dp.ReadFrames(func([]byte) {})
		}
	}()
	time.Sleep(50 * time.Millisecond)
	close(stop)
	wg.Wait()
	// 落ち着いたあと: 書き込みが通れば必ず ok に戻る
	h.dev(0).failWrites(nil)
	if err := h.dp.WriteFrame([]byte("x")); err != nil {
		t.Fatal(err)
	}
	if d := h.dp.doc(); d.State != dpOK || d.WriteState != dpOK || d.WriteFailRun != 0 {
		t.Fatalf("%+v", d)
	}
}

// 古い版 (書き込みの側の項目を持たない stage1-10) が書いた状態 JSON は、従来どおりに読む。
func TestStatusOldDataPlaneDocWithoutWriteState(t *testing.T) {
	dir := t.TempDir()
	now := time.Now().Format(time.RFC3339Nano)
	old := fmt.Sprintf(`{"schema": %d, "state": "running", "established": true, "updated_at": %q, "interval_sec": 5,
  "dataplane": {"state": "ok", "device": "bpf=/dev/bpf2 buflen=524288", "carrier_ifindex": 44, "attached_at": "2030-01-02T03:00:00Z",
    "read_error_count": 0, "write_error_count": 7, "reattach_count": 0, "reattach_fail_count": 0}}`, statusSchema, now)
	if err := os.WriteFile(filepath.Join(dir, statusName), []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}
	out, rc := run(t, "status", "-var", dir)
	if rc != rcStatusConnected || !strings.Contains(out, "接続中\n") || !strings.Contains(out, "書き込み 7") || strings.Contains(out, "  書き込み:") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
}

// トンネルを通した確認: initiator の搬送側で、書き込みだけが失敗し続ける (読み取りは通る)。
// 鍵はあり、initiator から相手へのフレームは届くが、相手からのフレームはホスト側へ渡らない。
// この間、状態 JSON の読み手は「接続中」と答えない。書き込みが通れば回復する。
func TestTunnelWriteOnlyFailureShowsInStatus(t *testing.T) {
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
		dev *fakeDev
		dp  *dataPlane
		e   *tunnel.Engine
		mac net.HardwareAddr
		log syncBuf
	}
	up := func(dir string) *side {
		t.Helper()
		l, err := config.Load(dir, config.LoadOpt{})
		if err != nil {
			t.Fatal(err)
		}
		s := &side{dev: newFakeDev("dev0")}
		s.mac, _ = config.MACs(l.Static.Public)
		opened := false
		s.dp, err = newDataPlane(dpConfig{
			carrierIf: "c", hostIf: "h",
			open: func() (frameDev, string, error) {
				if opened {
					return nil, "", errors.New("開き直した (書き込みの失敗だけでは付け直さないはず)")
				}
				opened = true
				return s.dev, s.dev.name, nil
			},
			fatal: func(reason string) { fmt.Fprintf(&s.log, "FATAL %s\n", reason) },
			logf:  func(format string, args ...any) { fmt.Fprintf(&s.log, format+"\n", args...) },
			snap:  func(name string) ifSnap { return ifSnap{Name: name, Index: 7} },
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
	r, i := up(rdir), up(idir)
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
	varDir := t.TempDir()
	status := func() (int, string) {
		t.Helper()
		d := statusDoc{Schema: statusSchema, State: stateRunning, Established: i.e.Established(), UpdatedAt: time.Now().Format(time.RFC3339Nano), IntervalSec: 5, DataPlane: i.dp.doc()}
		if err := writeStatus(filepath.Join(varDir, statusName), d); err != nil {
			t.Fatal(err)
		}
		out, rc := run(t, "status", "-var", varDir)
		return rc, out
	}
	wait("接続", func() bool { return i.e.Established() && r.e.Established() })
	f1 := frame(r, i, "r→i 故障の前")
	r.dev.in <- f1
	wait("故障の前の r→i", arrived(i.dev, f1))
	if rc, out := status(); rc != rcStatusConnected {
		t.Fatalf("故障の前の status: rc=%d\n%s", rc, out)
	}

	// initiator の搬送側: 書き込みだけが ENETDOWN。読み取りは通る
	i.dev.failWrites(syscall.ENETDOWN)
	for n := 0; n < dpWriteFailRun; n++ {
		r.dev.in <- frame(r, i, fmt.Sprint("r→i 故障中 ", n))
	}
	wait("書き込みの劣化", func() bool { return i.dp.doc().WriteState == dpError })
	// 逆向き (initiator の読み取り → 相手) は通っている。それでも「接続中」とは答えない
	f2 := frame(i, r, "i→r 故障中")
	i.dev.in <- f2
	wait("故障中の i→r", arrived(r.dev, f2))
	time.Sleep(300 * time.Millisecond) // この間も initiator の読み取りは (空で) 通り続ける
	if !i.e.Established() {
		t.Fatal("書き込みの失敗だけで、鍵が無くなった")
	}
	rc, out := status()
	if d := i.dp.doc(); rc != rcStatusNoSession || d.State != dpError || d.ReadErrorCount != 0 || d.ReattachCount != 0 ||
		!strings.Contains(out, "接続中だが通信できない") || !strings.Contains(out, "書き込みに失敗し続けている (dataplane=error)") {
		t.Fatalf("書き込みが失敗し続けているときの status: rc=%d %+v\n%s", rc, d, out)
	}

	// 書き込みが通るようになる → 次のフレームで回復する
	i.dev.failWrites(nil)
	f3 := frame(r, i, "r→i 回復のあと")
	r.dev.in <- f3
	wait("回復のあとの r→i", arrived(i.dev, f3))
	wait("書き込みの回復", func() bool { return i.dp.doc().WriteState == dpOK })
	if rc, out := status(); rc != rcStatusConnected || !strings.Contains(out, "接続中\n") {
		t.Fatalf("回復のあとの status: rc=%d\n%s", rc, out)
	}
	if log := i.log.String(); strings.Contains(log, "FATAL") || strings.Contains(log, "付け直し") ||
		!strings.Contains(log, "回続けて失敗した (network is down)") || !strings.Contains(log, "書き込みが通るようになった") {
		t.Fatalf("記録:\n%s", log)
	}
}
