package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/initts"
	"lovyanvpn/internal/pkt"
)

var (
	buildOnce sync.Once
	builtBin  string
	buildErr  error
)

// toolBin はテスト対象のバイナリを 1 度だけビルドして返す。
func toolBin(t *testing.T) string {
	t.Helper()
	buildOnce.Do(func() {
		dir, err := os.MkdirTemp("", "lovyanvpn-test")
		if err != nil {
			buildErr = err
			return
		}
		builtBin = filepath.Join(dir, "lovyanvpn")
		out, err := exec.Command("go", "build", "-o", builtBin, ".").CombinedOutput()
		if err != nil {
			buildErr = fmt.Errorf("%v: %s", err, out)
		}
	})
	if buildErr != nil {
		t.Fatal(buildErr)
	}
	return builtBin
}

func TestMain(m *testing.M) {
	rc := m.Run()
	if builtBin != "" {
		os.RemoveAll(filepath.Dir(builtBin))
	}
	os.Exit(rc)
}

// syncBuf は子プロセスの出力をためる。
type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type proc struct {
	cmd *exec.Cmd
	out *syncBuf
}

func start(t *testing.T, args ...string) *proc {
	t.Helper()
	p := &proc{cmd: exec.Command(toolBin(t), args...), out: &syncBuf{}}
	p.cmd.Stdout, p.cmd.Stderr = p.out, p.out
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { p.cmd.Process.Kill(); p.cmd.Wait() })
	return p
}

// stop は SIGTERM で終わらせ、終了コードを返す。
func (p *proc) stop(t *testing.T) int {
	t.Helper()
	p.cmd.Process.Signal(syscall.SIGTERM)
	done := make(chan error, 1)
	go func() { done <- p.cmd.Wait() }()
	select {
	case <-done:
		return p.cmd.ProcessState.ExitCode()
	case <-time.After(5 * time.Second):
		t.Fatalf("終わらない:\n%s", p.out)
		return -1
	}
}

func run(t *testing.T, args ...string) (string, int) {
	t.Helper()
	out, err := exec.Command(toolBin(t), args...).CombinedOutput()
	rc := 0
	if err != nil {
		ee, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatal(err)
		}
		rc = ee.ExitCode()
	}
	return string(out), rc
}

var statRe = regexp.MustCompile(`(\w+)=(\d+)`)

// lastStat は最後の stats 行から name の値を読む (無ければ -1)。
func lastStat(out, name string) int {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if !strings.Contains(lines[i], " stats ") {
			continue
		}
		for _, m := range statRe.FindAllStringSubmatch(lines[i], -1) {
			if m[1] == name {
				v, _ := strconv.Atoi(m[2])
				return v
			}
		}
		return -1
	}
	return -1
}

func waitUntil(t *testing.T, what string, d time.Duration, cond func() bool, dump ...*proc) {
	t.Helper()
	deadline := time.Now().Add(d)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	msg := "時間切れ: " + what
	for _, p := range dump {
		msg += "\n--- 出力 ---\n" + p.out.String()
	}
	t.Fatal(msg)
}

func freeUDPPort(t *testing.T) int {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	return c.LocalAddr().(*net.UDPAddr).Port
}

func secret(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// 実物のバイナリで、鍵の作成 → 設定 → 2 つの仮想の相手のトンネル → 鍵の無い相手の拒否 → 片側ずつの再起動、を通す。
// feth と BPF は使わない (root が要らない範囲)。出力のどこにも秘密鍵・事前共有鍵が現れないことも確かめる。
func TestEndToEndWithVirtualPeers(t *testing.T) {
	base := t.TempDir()
	rd, id, xd := filepath.Join(base, "r"), filepath.Join(base, "i"), filepath.Join(base, "rogue")
	var all strings.Builder // 全コマンドの出力 (最後に鍵が混ざっていないか調べる)
	do := func(wantRC int, args ...string) string {
		t.Helper()
		out, rc := run(t, args...)
		all.WriteString(out)
		if rc != wantRC {
			t.Fatalf("%v: rc=%d want %d\n%s", args, rc, wantRC, out)
		}
		return out
	}
	do(0, "keygen", "-dir", rd, "-role", "responder", "-psk")
	do(0, "keygen", "-dir", id, "-role", "initiator")
	rpub := strings.TrimSpace(do(0, "pubkey", "-dir", rd))
	ipub := strings.TrimSpace(do(0, "pubkey", "-dir", id))
	if out := do(1, "check", "-dir", id); !strings.Contains(out, "check=incomplete") {
		t.Fatalf("未完成の設定を完成と判定した:\n%s", out)
	}
	// 事前共有鍵は片方で作って写す (値は表示しない)
	psk, err := os.ReadFile(filepath.Join(rd, config.PSKName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(id, config.PSKName), psk, 0o600); err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)
	ep := fmt.Sprintf("127.0.0.1:%d", port)
	do(0, "setpeer", "-dir", rd, "-pub", ipub)
	do(0, "setpeer", "-dir", id, "-pub", rpub, "-endpoint", ep, "-endpoint", fmt.Sprintf("localhost:%d", port))
	do(0, "tune", "-dir", rd, "-listen", ep)
	do(0, "tune", "-dir", id, "-keepalive", "1", "-dead", "1")
	do(1, "tune", "-dir", id, "-mtu", "9000") // 範囲外の値は保存しない
	for _, d := range []string{rd, id} {
		if out := do(0, "check", "-dir", d); !strings.Contains(out, "check=ok") || !strings.Contains(out, "psk=あり") {
			t.Fatalf("check:\n%s", out)
		}
	}

	r := start(t, "vpeer", "-dir", rd)
	i := start(t, "vpeer", "-dir", id)
	established := func(p *proc) bool { return lastStat(p.out.String(), "established") == 1 }
	waitUntil(t, "ハンドシェイク", 8*time.Second, func() bool { return established(r) && established(i) }, r, i)

	// 正しい鍵の確認用ハンドシェイクは成立する (この仕組みで「成立」を検出できることの確認)
	if out := do(0, "probe", "-dir", id); !strings.Contains(out, "probe result=ok") {
		t.Fatalf("probe:\n%s", out)
	}
	// 鍵の無い相手 (別の鍵ペアと別の事前共有鍵。responder の公開鍵と宛先は知っている) は成立しない
	do(0, "keygen", "-dir", xd, "-role", "initiator", "-psk")
	do(0, "setpeer", "-dir", xd, "-pub", rpub, "-endpoint", ep)
	if out := do(1, "probe", "-dir", xd, "-tries", "2", "-wait", "300ms"); !strings.Contains(out, "probe result=none") {
		t.Fatalf("鍵の無い相手の probe:\n%s", out)
	}
	waitUntil(t, "responder が拒否を数える", 3*time.Second, func() bool { return lastStat(r.out.String(), "hs_rej_mac") >= 2 }, r)
	if !established(r) || !established(i) || lastStat(r.out.String(), "roam") != 0 {
		t.Fatalf("鍵の無い相手・確認用ハンドシェイクのあとでトンネルの状態が変わった\n%s", r.out)
	}

	// responder を再起動する。initiator には触れない
	hsBefore := lastStat(i.out.String(), "hs_ok")
	if rc := r.stop(t); rc != 0 {
		t.Fatalf("responder の終了コード %d\n%s", rc, r.out)
	}
	// 止まった responder は、受理した開始の時刻を設定ディレクトリに残している。最初の起動ではファイルが無かった
	if !strings.Contains(r.out.String(), "init_ts state=none") {
		t.Fatalf("最初の起動の記録に、受理時刻のファイルが無い旨が出ていない\n%s", r.out)
	}
	saved, err := initts.Load(filepath.Join(rd, initts.FileName))
	if err != nil || saved == 0 {
		t.Fatalf("responder が受理時刻を残していない: %d %v", saved, err)
	}
	if st, _ := os.Stat(filepath.Join(rd, initts.FileName)); st.Mode().Perm() != 0o600 {
		t.Fatalf("受理時刻のファイルの権限 %04o", st.Mode().Perm())
	}
	if strings.Contains(i.out.String(), "init_ts") {
		t.Fatal("initiator が受理時刻のファイルを扱った")
	}
	if _, err := os.Stat(filepath.Join(id, initts.FileName)); !os.IsNotExist(err) {
		t.Fatal("initiator の設定ディレクトリに受理時刻のファイルがある")
	}
	r2 := start(t, "vpeer", "-dir", rd)
	waitUntil(t, "responder 再起動後の復帰", 15*time.Second, func() bool {
		return established(r2) && lastStat(i.out.String(), "hs_ok") > hsBefore && established(i)
	}, r2, i)
	if !strings.Contains(r2.out.String(), "init_ts state=loaded") {
		t.Fatalf("再起動の記録に、受理時刻を読み込んだ旨が出ていない\n%s", r2.out)
	}
	if after, err := initts.Load(filepath.Join(rd, initts.FileName)); err != nil || after <= saved {
		t.Fatalf("再起動後の受理で、ファイルの値が進んでいない: %d → %d %v", saved, after, err)
	}

	// initiator を再起動する。responder には触れない
	hsBefore = lastStat(r2.out.String(), "hs_ok")
	if rc := i.stop(t); rc != 0 {
		t.Fatalf("initiator の終了コード %d\n%s", rc, i.out)
	}
	i2 := start(t, "vpeer", "-dir", id)
	waitUntil(t, "initiator 再起動後の復帰", 8*time.Second, func() bool {
		return established(i2) && lastStat(r2.out.String(), "hs_ok") > hsBefore
	}, r2, i2)

	r2.stop(t)
	i2.stop(t)

	// どの出力にも秘密鍵・事前共有鍵の値が現れない
	for _, p := range []*proc{r, i, r2, i2} {
		all.WriteString(p.out.String())
	}
	text := all.String()
	for _, f := range []string{
		filepath.Join(rd, config.PrivateKeyName), filepath.Join(id, config.PrivateKeyName), filepath.Join(xd, config.PrivateKeyName),
		filepath.Join(rd, config.PSKName), filepath.Join(xd, config.PSKName),
	} {
		if strings.Contains(text, secret(t, f)) {
			t.Fatalf("出力に %s の値が現れた", filepath.Base(f))
		}
	}
	if !strings.Contains(text, rpub) || !strings.Contains(text, "handshake 完了") {
		t.Fatal("出力が想定と違う (公開鍵・ハンドシェイクの記録が無い)")
	}
}

func TestRunNeedsRootAndReclaimIsNoopWithoutLeftovers(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root では実物の feth を作ってしまうので走らせない")
	}
	if out, rc := run(t, "run", "-dir", t.TempDir()); rc != 2 || !strings.Contains(out, "root で実行する") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
	if out, rc := run(t, "reclaim", "-host-if", "feth64001", "-carrier-if", "feth64002"); rc != 0 || !strings.Contains(out, "何もしない") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
	if out, rc := run(t, "version"); rc != 0 || !strings.HasPrefix(out, version+" src=") {
		t.Fatalf("rc=%d %q", rc, out)
	}
}

func TestRouteTarget(t *testing.T) {
	def := "   route to: 10.99.1.1\ndestination: default\n       mask: default\n    gateway: 192.0.2.1\n  interface: en9\n      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING,GLOBAL>\n"
	if d, i := routeTarget(def); d != "default" || i != "en9" {
		t.Fatalf("%q %q", d, i)
	}
	specific := "   route to: 198.51.100.1\ndestination: 198.51.100.0\n       mask: 255.255.255.0\n  interface: feth1100\n"
	if d, i := routeTarget(specific); d != "198.51.100.0" || i != "feth1100" {
		t.Fatalf("%q %q", d, i)
	}
	if d, _ := routeTarget("route: writing to routing socket: not in table\n"); d != "" {
		t.Fatalf("%q", d)
	}
}

// fakeRoutes は経路の問い合わせの代役。specific に載せた宛先だけが既定経路以外へ向き、fail に載せた問い合わせは失敗する。
type fakeRoutes struct {
	specific map[string]string // 問い合わせの引数 (空白区切り) → 出口のインターフェース
	fail     map[string]bool
	noTable  bool // 経路が 1 本も無い状態
	garbage  map[string]bool
	asked    []string
}

func (f *fakeRoutes) query(args ...string) (string, error) {
	key := strings.Join(args, " ")
	f.asked = append(f.asked, key)
	switch {
	case f.fail[key]:
		return "route: socket: Operation not permitted\n", errors.New("exit status 1")
	case f.garbage[key]:
		return "", nil
	case f.specific[key] != "":
		return "   route to: " + args[len(args)-1] + "\ndestination: " + args[len(args)-1] + "\n  interface: " + f.specific[key] + "\n", nil
	case f.noTable:
		return "route: writing to routing socket: not in table\n", nil // 実物もこの文で終了コードは 0
	}
	return "   route to: " + args[len(args)-1] + "\ndestination: default\n       mask: default\n    gateway: 192.0.2.1\n  interface: en9\n", nil
}

func TestCheckRoutes(t *testing.T) {
	_, subnet, _ := net.ParseCIDR("10.99.1.2/24")
	t.Run("重なりが無ければ通し、サブネット全体と全アドレスを引く", func(t *testing.T) {
		f := &fakeRoutes{}
		if err := checkRoutes(subnet, f.query, dumpOf()); err != nil {
			t.Fatal(err)
		}
		if len(f.asked) != 257 || f.asked[0] != "-net 10.99.1.0/24" || f.asked[1] != "10.99.1.0" || f.asked[256] != "10.99.1.255" {
			t.Fatalf("問い合わせ %d 件: 先頭=%v 末尾=%v", len(f.asked), f.asked[:2], f.asked[len(f.asked)-1])
		}
	})
	t.Run("経路が 1 本も無い状態は重なりなし", func(t *testing.T) {
		if err := checkRoutes(subnet, (&fakeRoutes{noTable: true}).query, dumpOf()); err != nil {
			t.Fatal(err)
		}
	})
	// 自機のアドレス (10.99.1.2) 宛ては既定経路でも、サブネット内の別のアドレス宛ての経路を見つける。
	for _, key := range []string{"10.99.1.77", "10.99.1.0", "10.99.1.255", "-net 10.99.1.0/24"} {
		t.Run("サブネット内の一部の経路を検出する "+key, func(t *testing.T) {
			f := &fakeRoutes{specific: map[string]string{key: "utun9"}}
			err := checkRoutes(subnet, f.query, dumpOf())
			if !errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), "utun9") {
				t.Fatalf("検出しない: %v", err)
			}
		})
	}
	for _, key := range []string{"10.99.1.2", "10.99.1.200", "-net 10.99.1.0/24"} {
		t.Run("問い合わせの失敗は検査の失敗 "+key, func(t *testing.T) {
			err := checkRoutes(subnet, (&fakeRoutes{fail: map[string]bool{key: true}}).query, dumpOf())
			if err == nil || errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), "問い合わせに失敗") {
				t.Fatalf("失敗として返らない: %v", err)
			}
		})
	}
	t.Run("読み取れない出力は検査の失敗", func(t *testing.T) {
		err := checkRoutes(subnet, (&fakeRoutes{garbage: map[string]bool{"10.99.1.9": true}}).query, dumpOf())
		if err == nil || errors.Is(err, errRouteOverlap) {
			t.Fatalf("失敗として返らない: %v", err)
		}
	})
	// 重なりがあっても、別の問い合わせが失敗していれば「調べられなかった」を優先して返す。
	t.Run("重なりと失敗が両方あれば失敗", func(t *testing.T) {
		f := &fakeRoutes{specific: map[string]string{"10.99.1.5": "utun9"}, fail: map[string]bool{"10.99.1.6": true}}
		if err := checkRoutes(subnet, f.query, dumpOf()); err == nil || errors.Is(err, errRouteOverlap) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("広すぎるサブネットは調べずに止める", func(t *testing.T) {
		_, wide, _ := net.ParseCIDR("10.0.0.1/8")
		f := &fakeRoutes{}
		if err := checkRoutes(wide, f.query, dumpOf()); err == nil || len(f.asked) != 0 {
			t.Fatalf("err=%v asked=%d", err, len(f.asked))
		}
	})
	// checkOverlap が経路の検査の結果をそのまま返す (既存のアドレスと重ならない試験用の範囲を使う)。
	t.Run("checkOverlap は問い合わせの失敗で止まる", func(t *testing.T) {
		f := &fakeRoutes{fail: map[string]bool{"198.51.100.9": true}}
		if _, err := checkOverlap("198.51.100.1/28", f.query, dumpOf()); err == nil || !strings.Contains(err.Error(), "問い合わせに失敗") {
			t.Fatalf("err=%v", err)
		}
		if _, err := checkOverlap("198.51.100.1/28", (&fakeRoutes{}).query, dumpOf()); err != nil {
			t.Fatal(err)
		}
	})
}

// 実機 (macOS 27) で採った `route -n get` の出力。アドレスだけ試験用に置き換えてある。
const (
	// 既定経路を通って出ていく宛先に、macOS が作った複製のホスト経路 (止まっているトンネルの相手へ通信を試みるとできる)
	routeCloneEn0 = "   route to: 10.99.1.1\ndestination: 10.99.1.1\n    gateway: 192.0.2.1\n  interface: en0\n" +
		"      flags: <UP,GATEWAY,HOST,DONE,WASCLONED,IFSCOPE,IFREF,GLOBAL>\n" +
		" recvpipe  sendpipe  ssthresh  rtt,msec    rttvar  hopcount      mtu     expire\n       0         0         0         0         0         0      1500         0 \n"
	// 範囲なしの既定経路 (主の回線 en9) と、en0 に限った既定経路
	routeDefaultEn9 = "   route to: default\ndestination: default\n       mask: default\n    gateway: 192.0.2.1\n  interface: en9\n" +
		"      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING,GLOBAL>\n"
	routeDefaultEn0 = "   route to: default\ndestination: default\n       mask: default\n    gateway: 192.0.2.1\n  interface: en0\n" +
		"      flags: <UP,GATEWAY,DONE,STATIC,PRCLONING,IFSCOPE,GLOBAL>\n"
)

// tableRoutes は経路の問い合わせの代役: 引数 (空白区切り) ごとに決めた出力を返し、載っていない宛先は既定経路 (en9) を返す。
type tableRoutes struct {
	out   map[string]string
	fail  map[string]bool
	asked []string
}

func (f *tableRoutes) query(args ...string) (string, error) {
	key := strings.Join(args, " ")
	f.asked = append(f.asked, key)
	if f.fail[key] {
		return "route: socket: Operation not permitted\n", errors.New("exit status 1")
	}
	if out, ok := f.out[key]; ok {
		return out, nil
	}
	return strings.Replace(routeDefaultEn9, "route to: default", "route to: "+args[len(args)-1], 1), nil
}

func TestParseRoute(t *testing.T) {
	r := parseRoute(routeCloneEn0)
	if r.dest != "10.99.1.1" || r.gateway != "192.0.2.1" || r.iface != "en0" || len(r.flags) != 8 ||
		!r.flags["WASCLONED"] || !r.flags["HOST"] || !r.flags["GATEWAY"] || !r.flags["IFSCOPE"] || r.flags["STATIC"] {
		t.Fatalf("%+v", r)
	}
	if r := parseRoute(routeDefaultEn9); r.dest != "default" || r.gateway != "192.0.2.1" || r.iface != "en9" || !r.flags["STATIC"] || r.flags["WASCLONED"] {
		t.Fatalf("%+v", r)
	}
}

// 既定経路の複製にすぎないホスト経路は競合と見なさない。それ以外 (本物の競合) は、従来どおり拒否する。
func TestCheckRoutesIgnoresClonesOfDefault(t *testing.T) {
	_, subnet, _ := net.ParseCIDR("10.99.1.2/24")
	clone := func(ip, gw, ifc, flags string) string {
		return "   route to: " + ip + "\ndestination: " + ip + "\n    gateway: " + gw + "\n  interface: " + ifc + "\n      flags: <" + flags + ">\n"
	}
	const cloneFlags = "UP,GATEWAY,HOST,DONE,WASCLONED,IFSCOPE,IFREF,GLOBAL"
	defaults := func(extra map[string]string) *tableRoutes {
		f := &tableRoutes{out: map[string]string{"default": routeDefaultEn9, "-ifscope en0 default": routeDefaultEn0}}
		for k, v := range extra {
			f.out[k] = v
		}
		return f
	}

	t.Run("実機で起きた形 (en0 の既定経路の複製) は通す", func(t *testing.T) {
		f := defaults(map[string]string{"10.99.1.1": routeCloneEn0})
		c := &routeChecker{query: f.query, dump: dumpOf()}
		ignored, err := c.check(subnet)
		if err != nil {
			t.Fatalf("複製経路を競合と判定した: %v", err)
		}
		// 見なさなかった複製は、全情報を記録に出せる形で返す
		if len(ignored) != 1 || ignored[0].String() != "destination=10.99.1.1 gateway=192.0.2.1 interface=en0 flags=<UP,GATEWAY,HOST,DONE,WASCLONED,IFSCOPE,IFREF,GLOBAL>" {
			t.Fatalf("見なさなかった複製 %v", ignored)
		}
		// IFSCOPE つきの複製は、その回線に限った既定経路と比べる (主の回線 en9 の既定経路とではない)
		if n := strings.Count(strings.Join(f.asked, "\n"), "-ifscope en0 default"); n != 1 {
			t.Fatalf("en0 の既定経路の問い合わせ %d 回: %v", n, f.asked[len(f.asked)-3:])
		}
		if err := checkRoutes(subnet, f.query, dumpOf()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("複製が何本あっても通し、既定経路は範囲ごとに 1 回だけ引く", func(t *testing.T) {
		f := defaults(map[string]string{
			"10.99.1.1":   routeCloneEn0,
			"10.99.1.7":   clone("10.99.1.7", "192.0.2.1", "en0", cloneFlags),
			"10.99.1.9":   clone("10.99.1.9", "192.0.2.1", "en9", "UP,GATEWAY,HOST,DONE,WASCLONED,IFREF,GLOBAL"), // 範囲なし
			"10.99.1.255": clone("10.99.1.255", "192.0.2.1", "en9", cloneFlags),
		})
		f.out["-ifscope en9 default"] = routeDefaultEn9
		ignored, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet)
		var dests []string
		for _, r := range ignored {
			dests = append(dests, r.dest)
		}
		if err != nil || fmt.Sprint(dests) != "[10.99.1.1 10.99.1.7 10.99.1.9 10.99.1.255]" {
			t.Fatalf("ignored=%v err=%v", ignored, err)
		}
		n := 0
		for _, a := range f.asked {
			if strings.HasSuffix(a, "default") {
				n++
			}
		}
		if n != 3 { // default / -ifscope en0 default / -ifscope en9 default
			t.Fatalf("既定経路の問い合わせ %d 回", n)
		}
	})

	// 本物の競合。どれも errRouteOverlap で止まること
	conflicts := map[string]string{
		"手で入れたホスト経路 (STATIC、WASCLONED なし)":  clone("10.99.1.1", "192.0.2.1", "en0", "UP,GATEWAY,HOST,DONE,STATIC,IFSCOPE,GLOBAL"),
		"STATIC の付いた複製":                     clone("10.99.1.1", "192.0.2.1", "en0", cloneFlags+",STATIC"),
		"ゲートウェイが既定経路と違う":                    clone("10.99.1.1", "192.0.2.254", "en0", cloneFlags),
		"出口のインターフェースが既定経路と違う (他の VPN)":      clone("10.99.1.1", "192.0.2.1", "utun9", cloneFlags),
		"直結のサブネットから複製されたホスト経路 (GATEWAY なし)": clone("10.99.1.1", "aa:bb:cc:dd:ee:ff", "en0", "UP,HOST,DONE,LLINFO,WASCLONED,IFSCOPE,IFREF"),
		"物理インターフェースに直結した、サブネットを覆う経路":        "   route to: 10.99.1.1\ndestination: 10.99.1.0\n       mask: 255.255.255.0\n  interface: en0\n      flags: <UP,DONE,CLONING>\n",
		"WASCLONED だがホスト経路でない":              "   route to: 10.99.1.1\ndestination: 10.99.1.0\n       mask: 255.255.255.0\n    gateway: 192.0.2.1\n  interface: en0\n      flags: <UP,GATEWAY,DONE,WASCLONED,IFSCOPE>\n",
		"フラグの行が無い (従来の fixture の形)":         "   route to: 10.99.1.1\ndestination: 10.99.1.1\n    gateway: 192.0.2.1\n  interface: en0\n",
		"ゲートウェイの行が無い":                       "   route to: 10.99.1.1\ndestination: 10.99.1.1\n  interface: en0\n      flags: <" + cloneFlags + ">\n",
	}
	for name, out := range conflicts {
		t.Run("競合: "+name, func(t *testing.T) {
			f := defaults(map[string]string{"10.99.1.1": out})
			ignored, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet)
			if !errors.Is(err, errRouteOverlap) || len(ignored) != 0 || !strings.Contains(err.Error(), "10.99.1.1 → destination=") {
				t.Fatalf("競合として止まらない: ignored=%v err=%v", ignored, err)
			}
		})
	}
	// 拒否するときは、その経路の全情報を出す (次に実機で起きたとき、記録だけで複製かどうかが分かる)
	t.Run("競合: 拒否の理由に destination・gateway・interface・flags が全部出る", func(t *testing.T) {
		f := defaults(map[string]string{"10.99.1.1": clone("10.99.1.1", "192.0.2.254", "en0", cloneFlags)})
		_, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet)
		want := "10.99.1.1 → destination=10.99.1.1 gateway=192.0.2.254 interface=en0 flags=<" + cloneFlags + ">"
		if !errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), want) {
			t.Fatalf("err=%v\nwant %s", err, want)
		}
		f = defaults(map[string]string{"10.99.1.1": conflicts["フラグの行が無い (従来の fixture の形)"], "10.99.1.2": conflicts["物理インターフェースに直結した、サブネットを覆う経路"]})
		_, err = (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet)
		if err == nil || !strings.Contains(err.Error(), "gateway=192.0.2.1 interface=en0 flags=(なし)") || !strings.Contains(err.Error(), "destination=10.99.1.0 gateway=(なし) interface=en0 flags=<UP,DONE,CLONING>") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("競合: 複製と本物の競合が両方あれば止まる", func(t *testing.T) {
		f := defaults(map[string]string{"10.99.1.1": routeCloneEn0, "10.99.1.5": clone("10.99.1.5", "10.8.0.1", "utun9", "UP,GATEWAY,HOST,DONE,STATIC")})
		if _, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet); !errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), "utun9") || strings.Contains(err.Error(), "en0") {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("競合: 比べる既定経路が無い", func(t *testing.T) {
		f := defaults(map[string]string{"10.99.1.1": routeCloneEn0, "-ifscope en0 default": "route: writing to routing socket: not in table\n"})
		if _, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet); !errors.Is(err, errRouteOverlap) {
			t.Fatalf("err=%v", err)
		}
	})
	t.Run("競合: その回線の既定経路が別のゲートウェイを指している", func(t *testing.T) {
		f := defaults(map[string]string{"10.99.1.1": routeCloneEn0, "-ifscope en0 default": strings.Replace(routeDefaultEn0, "192.0.2.1", "192.168.99.1", 1)})
		if _, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet); !errors.Is(err, errRouteOverlap) {
			t.Fatalf("err=%v", err)
		}
	})
	// 既定経路を調べられなかったら、複製かどうかを決められない。「重なりなし」とも「重なり」とも言わず、検査の失敗にする
	t.Run("既定経路の問い合わせの失敗は検査の失敗", func(t *testing.T) {
		f := defaults(map[string]string{"10.99.1.1": routeCloneEn0})
		f.fail = map[string]bool{"-ifscope en0 default": true}
		if _, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet); err == nil || errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), "既定経路 (en0) の問い合わせに失敗") {
			t.Fatalf("err=%v", err)
		}
		f = defaults(map[string]string{"10.99.1.1": routeCloneEn0, "-ifscope en0 default": "???\n"})
		if _, err := (&routeChecker{query: f.query, dump: dumpOf()}).check(subnet); err == nil || errors.Is(err, errRouteOverlap) || !strings.Contains(err.Error(), "読み取れない") {
			t.Fatalf("err=%v", err)
		}
	})
}

// feth を上げたあと、見なさなかった複製の宛先がどこへ向いているかを記録する (経路は変えない)。
func TestReportClones(t *testing.T) {
	viaFeth := "   route to: 10.99.1.1\ndestination: 10.99.1.0\n       mask: 255.255.255.0\n  interface: feth1100\n      flags: <UP,DONE,CLONING>\n"
	f := &tableRoutes{out: map[string]string{"10.99.1.1": viaFeth, "10.99.1.7": routeCloneEn0}, fail: map[string]bool{"10.99.1.9": true}}
	var lines []string
	reportClones([]routeInfo{{dest: "10.99.1.1"}, {dest: "10.99.1.7"}, {dest: "10.99.1.9"}}, "feth1100", f.query, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	if len(lines) != 3 || !strings.Contains(lines[0], "10.99.1.1 は、feth を上げたあと feth1100 へ向いている") ||
		!strings.Contains(lines[1], "注意: 複製経路があった 10.99.1.7 が、feth を上げたあとも en0 へ向いている (destination=10.99.1.1 gateway=192.0.2.1 interface=en0 flags=<UP,GATEWAY,HOST") || !strings.Contains(lines[2], "確かめられない") {
		t.Fatalf("%q", lines)
	}
	if fmt.Sprint(f.asked) != "[10.99.1.1 10.99.1.7 10.99.1.9]" {
		t.Fatalf("問い合わせ %v (読み取りの問い合わせだけのはず)", f.asked)
	}
	lines = nil
	many := make([]routeInfo, 20)
	for i := range many {
		many[i].dest = fmt.Sprintf("10.99.1.%d", i+1)
	}
	reportClones(many, "feth1100", (&tableRoutes{}).query, func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) })
	if len(lines) != 9 || !strings.Contains(lines[8], "残り 12 件は省く") {
		t.Fatalf("%d 行: %q", len(lines), lines)
	}
}

// 経路の検査を実物の /sbin/route で通す (読み取りだけ。root 不要)。文書用の範囲 198.51.100.0/28 に経路を持つ端末は
// まず無いので、通るか、重なりとして返るかのどちらかで、問い合わせの失敗・読み取れない出力にはならない。
func TestCheckRoutesWithRealRouteCommand(t *testing.T) {
	_, subnet, _ := net.ParseCIDR("198.51.100.1/28")
	if err := checkRoutes(subnet, routeGet, dumpRoutes); err != nil && !errors.Is(err, errRouteOverlap) {
		t.Fatalf("実物の route の出力を扱えない: %v", err)
	}
}

// 受理時刻のファイル: 無い・壊れているなら時刻の状態なしで始め、その旨を起動の記録に出す。
func TestLoadInitTS(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, initts.FileName)
	now := time.Unix(1_800_000_000, 0)
	if v, _, msg := loadInitTS(path, now); v != 0 || !strings.Contains(msg, "state=none") || !strings.Contains(msg, "時刻の状態なしで始める") {
		t.Fatalf("無いファイル: v=%d %q", v, msg)
	}
	os.WriteFile(path, []byte("garbage"), 0o600)
	if v, _, msg := loadInitTS(path, now); v != 0 || !strings.Contains(msg, "state=corrupt") || !strings.Contains(msg, "時刻の状態なしで始める") {
		t.Fatalf("壊れたファイル: v=%d %q", v, msg)
	}
	if b, _ := os.ReadFile(path); string(b) != "garbage" {
		t.Fatal("壊れたファイルを読み込みで書き換えた")
	}
	want := uint64(now.Add(-time.Hour).UnixNano())
	if err := initts.Save(path, want); err != nil {
		t.Fatal(err)
	}
	if v, _, msg := loadInitTS(path, now); v != want || !strings.Contains(msg, "state=loaded") || strings.Contains(msg, "注意") {
		t.Fatalf("読み込み: v=%d %q", v, msg)
	}
	// 値がこの端末の時計より大きく先でも、値はそのまま使う (判断にこの端末の時計を使わない)。注意だけ出す。
	future := uint64(now.Add(48 * time.Hour).UnixNano())
	initts.Save(path, future)
	if v, _, msg := loadInitTS(path, now); v != future || !strings.Contains(msg, "注意") {
		t.Fatalf("先の値: v=%d %q", v, msg)
	}
	// symlink・通常ファイルでないものは、先や中身を読まずに壊れている扱いにする (先が正しい形式でも使わない)。
	elsewhere := filepath.Join(t.TempDir(), "elsewhere.state")
	if err := initts.Save(elsewhere, future+1); err != nil {
		t.Fatal(err)
	}
	os.Remove(path)
	if err := os.Symlink(elsewhere, path); err != nil {
		t.Fatal(err)
	}
	if v, _, msg := loadInitTS(path, now); v != 0 || !strings.Contains(msg, "state=corrupt") {
		t.Fatalf("symlink: v=%d %q", v, msg)
	}
	os.Remove(path)
	os.Mkdir(path, 0o700)
	if v, _, msg := loadInitTS(path, now); v != 0 || !strings.Contains(msg, "state=corrupt") {
		t.Fatalf("ディレクトリ: v=%d %q", v, msg)
	}
	os.Remove(path)
	if os.Getuid() != 0 { // 読めない (権限が無い)
		if err := os.WriteFile(path, []byte("ownvpn-init-ts v1 5\n"), 0o000); err != nil {
			t.Fatal(err)
		}
		if v, _, msg := loadInitTS(path, now); v != 0 || !strings.Contains(msg, "state=unreadable") {
			t.Fatalf("読めないファイル: v=%d %q", v, msg)
		}
	}
}

func TestResolver(t *testing.T) {
	r := newResolver([]string{"192.0.2.17:47800", "localhost:47800", "192.0.2.17:47800"})
	if eps := r.endpoints(); len(eps) < 1 || eps[0] != netip.MustParseAddrPort("192.0.2.17:47800") {
		t.Fatalf("アドレスの直書きがすぐ使えない: %v", eps)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		eps := r.endpoints()
		if len(eps) == 2 && eps[1] == netip.MustParseAddrPort("127.0.0.1:47800") {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("名前を解決できない・重複を除けていない: %v", r.endpoints())
}

func TestVHost(t *testing.T) {
	mac := net.HardwareAddr{2, 0x6f, 0x76, 1, 0xaa, 0xbb}
	peer := net.HardwareAddr{2, 0x6f, 0x76, 1, 0xcc, 0xdd}
	ip, peerIP := net.IPv4(10, 99, 1, 2).To4(), net.IPv4(10, 99, 1, 1).To4()
	v := &vhost{mac: mac, ip: ip, sinkPort: 47803, q: make(chan []byte, 8)}

	// ARP 要求 → 応答
	req := make([]byte, 14+28)
	copy(req[0:6], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	copy(req[6:12], peer)
	binary.BigEndian.PutUint16(req[12:], pkt.EtherTypeARP)
	a := req[14:]
	binary.BigEndian.PutUint16(a[0:], 1)
	binary.BigEndian.PutUint16(a[2:], pkt.EtherTypeIPv4)
	a[4], a[5] = 6, 4
	binary.BigEndian.PutUint16(a[6:], 1)
	copy(a[8:14], peer)
	copy(a[14:18], peerIP)
	copy(a[24:28], ip)
	v.WriteFrame(req)
	var got [][]byte
	if n, _ := v.ReadFrames(func(f []byte) { got = append(got, f) }); n != 1 || !bytes.Equal(got[0][6:12], mac) || !bytes.Equal(got[0][0:6], peer) {
		t.Fatalf("ARP 応答が出ない n=%d", n)
	}
	// 決めたポート宛ての UDP は数えるだけ
	v.WriteFrame(pkt.BuildUDP(mac, peer, peerIP, ip, 40000, 47803, make([]byte, 1000)))
	v.WriteFrame(pkt.BuildUDP(mac, peer, peerIP, ip, 40000, 9, make([]byte, 10)))
	if v.arp.Load() != 1 || v.sinkFrames.Load() != 1 || v.sinkBytes.Load() != 1000 || v.other.Load() != 1 {
		t.Fatalf("%s", v.line())
	}
	if n, _ := v.ReadFrames(func([]byte) {}); n != 0 {
		t.Fatal("応答が要らないフレームに応答した")
	}
}

func TestPcapPackets(t *testing.T) {
	// pcap (リトルエンディアン): 全体ヘッダ 24 + (レコードヘッダ 16 + 中身) × 3
	var b []byte
	hdr := make([]byte, 24)
	binary.LittleEndian.PutUint32(hdr, 0xa1b2c3d4)
	b = append(b, hdr...)
	for _, n := range []int{60, 1446, 14} {
		rec := make([]byte, 16+n)
		binary.LittleEndian.PutUint32(rec[8:], uint32(n))
		binary.LittleEndian.PutUint32(rec[12:], uint32(n))
		b = append(b, rec...)
	}
	if got := pcapPackets(b); got != 3 {
		t.Fatalf("pcap: %d", got)
	}
	// pcapng: Section Header (28) + Interface Description (20) + Enhanced Packet × 2
	block := func(typ uint32, body []byte) []byte {
		l := 12 + len(body)
		out := make([]byte, l)
		binary.LittleEndian.PutUint32(out, typ)
		binary.LittleEndian.PutUint32(out[4:], uint32(l))
		copy(out[8:], body)
		binary.LittleEndian.PutUint32(out[l-4:], uint32(l))
		return out
	}
	shb := make([]byte, 16)
	binary.LittleEndian.PutUint32(shb, 0x1a2b3c4d)
	ng := block(0x0a0d0d0a, shb)
	ng = append(ng, block(1, make([]byte, 8))...)
	ng = append(ng, block(6, make([]byte, 20+64))...)
	ng = append(ng, block(6, make([]byte, 20+128))...)
	if got := pcapPackets(ng); got != 2 {
		t.Fatalf("pcapng: %d", got)
	}
	if pcapPackets([]byte("not a capture file at all....")) != -1 {
		t.Fatal("知らない形式を数えた")
	}

	// pcapscan: 名前=回数 の行を出す
	path := filepath.Join(t.TempDir(), "x.pcap")
	mark := []byte{0x02, 0x6f, 0x76, 0x01, 0xaa, 0xbb}
	copy(b[24+16+5:], mark)
	copy(b[len(b)-10:], mark)
	os.WriteFile(path, b, 0o644)
	out, rc := run(t, "pcapscan", "-file", path, "mac=02:6f:76:01:aa:bb", "none=deadbeefcafe")
	if rc != 0 || !strings.Contains(out, "packets=3 mac=2 none=0") {
		t.Fatalf("rc=%d %s", rc, out)
	}
	if _, rc := run(t, "pcapscan", "-file", path, "short=0102"); rc != 2 {
		t.Fatal("短すぎる (偶然の一致が起きやすい) パターンを受け付けた")
	}
}

func TestCtl(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	flagFile := filepath.Join(t.TempDir(), "restart.flag")
	srv := start(t, "ctl-server", "-listen", addr, "-touch", flagFile)
	waitUntil(t, "待ち受け", 3*time.Second, func() bool { return strings.Contains(srv.out.String(), "listen") }, srv)
	if out, rc := run(t, "ctl-client", "-connect", addr, "-cmd", "bogus"); rc != 1 {
		t.Fatalf("知らない合図が通った: %s", out)
	}
	if _, err := os.Stat(flagFile); err == nil {
		t.Fatal("知らない合図でファイルができた")
	}
	if out, rc := run(t, "ctl-client", "-connect", addr, "-cmd", "restart"); rc != 0 {
		t.Fatalf("rc=%d %s", rc, out)
	}
	if _, err := os.Stat(flagFile); err != nil {
		t.Fatal("合図のファイルができていない")
	}
}
