package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/feth"
	"lovyanvpn/internal/initts"
	"lovyanvpn/internal/tunnel"
)

// link は立ち上げた feth の対と搬送側の BPF。片付けは、この実行が作ったものだけを対象にする。
type link struct {
	pair    *feth.Pair
	carrier *dataPlane
	once    sync.Once
	downErr error
}

// down は BPF を閉じて、この実行が作った feth を破棄する。何度呼んでも 1 回だけ実行する。
func (l *link) down() error {
	l.once.Do(func() {
		if l.carrier != nil {
			l.carrier.Close()
		}
		made := l.pair.Created()
		l.downErr = l.pair.Destroy()
		switch {
		case l.downErr != nil:
			logf("cleanup 失敗: %v", l.downErr)
		case len(made) == 0:
			logf("cleanup: この実行は feth を作っていない (何も破棄しない)")
		default:
			logf("cleanup ok: この実行が作った %s は残っていない", strings.Join(made, " "))
		}
	})
	return l.downErr
}

// current は片付けの対象。強制終了の経路からも届くように置く。
var current atomic.Pointer[link]

// withSignals は終了シグナルで取り消される context を返す。feth を作る前に呼ぶ
// (作成の途中でシグナルが来ても、作成が終わった所で片付けに進める)。
// 取り消しから 8 秒たっても本体が戻らなければ、片付けだけ行って終わる。
func withSignals() (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan os.Signal, 2)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		s := <-ch
		logf("signal %v: 終了する", s)
		cancel()
		select {
		case <-ch:
		case <-time.After(8 * time.Second):
		}
		logf("本体が戻らないので片付けて終わる")
		if l := current.Load(); l != nil {
			l.down()
		}
		os.Exit(3)
	}()
	return ctx, cancel
}

// routeInfo は `route -n get` の出力から読み取った経路 1 本。
type routeInfo struct {
	dest, gateway, iface string
	flags                map[string]bool // flags: <UP,GATEWAY,...> の中身
	rawFlags             string          // flags の行の値そのまま (記録用)
}

// String は記録用: 経路の全情報 (拒否した理由・競合と見なさなかった理由を、あとから記録だけで判断できるようにする)。
// 複製経路は netstat -rn に出ない (-a を付けても出ない) ので、起きた時点の記録が唯一の手がかりになる。
func (r routeInfo) String() string {
	gw, flags := r.gateway, r.rawFlags
	if gw == "" {
		gw = "(なし)"
	}
	if flags == "" {
		flags = "(なし)"
	}
	return fmt.Sprintf("destination=%s gateway=%s interface=%s flags=%s", r.dest, gw, r.iface, flags)
}

// parseRoute は `route -n get` の出力から、宛先・ゲートウェイ・出口のインターフェース・フラグを取り出す。
func parseRoute(out string) routeInfo {
	r := routeInfo{flags: map[string]bool{}}
	for _, line := range strings.Split(out, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "destination":
			r.dest = v
		case "gateway":
			r.gateway = v
		case "interface":
			r.iface = v
		case "flags":
			r.rawFlags = v
			for _, f := range strings.Split(strings.Trim(v, "<>"), ",") {
				if f = strings.TrimSpace(f); f != "" {
					r.flags[f] = true
				}
			}
		}
	}
	return r
}

// routeTarget は `route -n get` の出力から、宛先と出口のインターフェースを取り出す。
func routeTarget(out string) (dest, iface string) {
	r := parseRoute(out)
	return r.dest, r.iface
}

// routeQuery は経路の問い合わせ 1 回 (`/sbin/route -n get <args>`) の出力と成否を返す。テストでは代役に差し替える。
type routeQuery func(args ...string) (string, error)

func routeGet(args ...string) (string, error) {
	out, err := exec.Command("/sbin/route", append([]string{"-n", "get"}, args...)...).CombinedOutput()
	return string(out), err
}

// maxRouteProbe は経路の検査で 1 件ずつ引くアドレス数の上限 (/20)。これより広いサブネットは調べきれないので始めない。
const maxRouteProbe = 4096

// errRouteOverlap はサブネット内の宛先に既存の経路があったことを表す (問い合わせの失敗とは区別する)。
var errRouteOverlap = errors.New("トンネルのサブネット宛ての経路が既にある")

// routeVerdict は問い合わせ 1 回の結果を読む。found が nil でなければ、既定経路以外の経路に当たった。
// 「調べられなかった」を「重なりなし」と読まない: コマンドの失敗と、読み取れない出力はエラーで返す。
// 経路が 1 本も無い (既定経路も無い) ときの「not in table」は、問い合わせ自体は成功していて重なりも無い
// (起動直後でまだ回線が上がっていない場合がこれに当たる)。
func routeVerdict(what, out string, err error) (found *routeInfo, _ error) {
	if err != nil {
		return nil, fmt.Errorf("%s の経路の問い合わせに失敗: %v %s", what, err, strings.TrimSpace(out))
	}
	r := parseRoute(out)
	switch {
	case r.dest == "default":
		return nil, nil
	case r.dest != "":
		return &r, nil
	case strings.Contains(out, "not in table"):
		return nil, nil
	}
	return nil, fmt.Errorf("%s の経路の問い合わせの出力を読み取れない: %q", what, strings.TrimSpace(out))
}

// routeChecker は経路の検査 1 回分。既定経路の問い合わせの結果を使い回し、競合と見なさなかった複製経路を覚える。
type routeChecker struct {
	query    routeQuery
	dump     routeDump             // 経路表の全体 (複製の下に隠れた経路を見つけるため → routedump.go)
	defaults map[string]*routeInfo // 範囲 (ifscope のインターフェース名。範囲なしは "") → 既定経路。無ければ nil
	ignored  []routeInfo           // 競合と見なさなかった複製経路
}

// defaultRoute は既定経路を返す (無ければ nil)。scope が空でなければ、そのインターフェースに限った既定経路を引く。
func (c *routeChecker) defaultRoute(scope string) (*routeInfo, error) {
	if r, ok := c.defaults[scope]; ok {
		return r, nil
	}
	args, what := []string{"default"}, "既定経路"
	if scope != "" {
		args, what = []string{"-ifscope", scope, "default"}, "既定経路 ("+scope+")"
	}
	out, err := c.query(args...)
	if err != nil {
		return nil, fmt.Errorf("%s の問い合わせに失敗: %v %s", what, err, strings.TrimSpace(out))
	}
	var def *routeInfo
	if r := parseRoute(out); r.dest == "default" {
		def = &r
	} else if r.dest == "" && !strings.Contains(out, "not in table") {
		return nil, fmt.Errorf("%s の問い合わせの出力を読み取れない: %q", what, strings.TrimSpace(out))
	}
	if c.defaults == nil {
		c.defaults = map[string]*routeInfo{}
	}
	c.defaults[scope] = def
	return def, nil
}

// cloneOfDefault は、r が「既定経路の複製にすぎないホスト経路」かどうかを返す。
//
// macOS は、既定経路を通って出ていく宛先ごとに、既定経路を複製したホスト経路を作る (flags に WASCLONED)。
// トンネルが止まっている間に、トンネル内のアドレスへ何かが通信を試みる (画面共有の再接続など) だけで、
// サブネット内の宛先にこの経路ができる:
//
//	destination: 10.99.1.1  gateway: 192.0.2.1  interface: en0
//	flags: <UP,GATEWAY,HOST,DONE,WASCLONED,IFSCOPE,IFREF,GLOBAL>
//
// これは誰かが設定した経路ではなく「この宛先はいま既定経路で出ている」という写しなので、競合と見なさない
// (以前は競合と見なして始めなかった。試みのたびに作り直されるので、再起動のあと launchd の再試行が通らなくなった)。
// 複製と認めるのは、次をすべて満たすものだけ。1 つでも外れたら従来どおり競合として扱う。
//   - WASCLONED と HOST と GATEWAY が付いている。STATIC (手で入れた経路・他の VPN が配った経路) は付いていない
//   - ゲートウェイと出口のインターフェースが、既定経路と同じ。IFSCOPE つきなら、そのインターフェースに限った
//     既定経路と比べる (主でない回線の既定経路から複製されたもの)
//
// インターフェースに直結したサブネットの経路から複製されたもの (ゲートウェイがリンク層のアドレスで、GATEWAY が無い)
// は、そのサブネット自体が競合なので、ここを通らない。
//
// この条件は「親が既定経路である」ことの証明にはならない: カーネルは複製を作るとき、親の STATIC を外して gateway と
// interface を引き継ぐので、既定経路と同じ出口を使う狭い静的経路 (例: 10.99.1.2/31) から作られた複製も、同じ条件を
// 満たす。親が既定経路でない場合は、check が経路表のダンプで親そのものを見つけて拒否する (複製は無視してよいが、
// その親の経路はサブネットと重なっているので競合)。ここの条件を緩めて補うことはしない。
func (c *routeChecker) cloneOfDefault(r *routeInfo) (bool, error) {
	if !r.flags["WASCLONED"] || !r.flags["HOST"] || !r.flags["GATEWAY"] || r.flags["STATIC"] {
		return false, nil
	}
	if r.gateway == "" || r.iface == "" || net.ParseIP(r.dest) == nil {
		return false, nil
	}
	scope := ""
	if r.flags["IFSCOPE"] {
		scope = r.iface
	}
	def, err := c.defaultRoute(scope)
	if err != nil {
		return false, err
	}
	return def != nil && def.flags["GATEWAY"] && def.gateway == r.gateway && def.iface == r.iface, nil
}

// checkRoutes は、サブネット内の宛先が既定経路以外へ向かないことを確かめる。アドレスの付いていない静的経路や、
// 他の VPN が配った経路 (サブネットの一部だけを覆う /32 等も含む) を見つけるため、サブネット全体の経路と、
// サブネット内の全アドレス (ネットワーク・ブロードキャストのアドレスも含む) それぞれの経路を引く。
// 自機のアドレス 1 件だけを引くと、同じサブネットの別のアドレス宛ての経路を見落とす。
// 問い合わせが 1 件でも失敗したら、重なりの有無にかかわらず検査の失敗として返す。
// 既定経路の複製にすぎないホスト経路は重なりに数えない (cloneOfDefault)。
//
// 複製を数えないことにしたので、宛先ごとの問い合わせだけでは、複製の下に隠れた経路 (全宛先が複製済みの狭い経路) を
// 見落とす。そこで、経路表のダンプに見える経路のうち、サブネットと重なるもの (既定経路を除く) も検査する。
// ダンプには複製は出ないが、親になる経路は出る。ダンプを読めなかったら、問い合わせの失敗と同じく検査の失敗にする。
func checkRoutes(subnet *net.IPNet, query routeQuery, dump routeDump) error {
	_, err := (&routeChecker{query: query, dump: dump}).check(subnet)
	return err
}

// check は checkRoutes の本体。競合と見なさなかった複製経路も返す。
func (c *routeChecker) check(subnet *net.IPNet) (ignored []routeInfo, _ error) {
	base := subnet.IP.To4()
	ones, bits := subnet.Mask.Size()
	if base == nil || bits != 32 {
		return nil, fmt.Errorf("%s が IPv4 のサブネットでない", subnet)
	}
	count := 1 << (bits - ones)
	if count > maxRouteProbe {
		return nil, fmt.Errorf("%s は広すぎて経路の重なりを調べきれない (アドレス %d 個。上限 %d 個 = /20)", subnet, count, maxRouteProbe)
	}
	var found []string
	seen := map[string]bool{}
	// judge は、既定経路以外の経路 1 本を、複製として見なさないか、重なりとして数えるかに振り分ける。
	judge := func(what string, r *routeInfo) error {
		clone, err := c.cloneOfDefault(r)
		if err != nil {
			return err
		}
		// 同じ経路 (宛先・ゲートウェイ・出口・フラグがすべて同じ) は 1 回だけ数える。宛先と出口だけで同じと見なすと、
		// 見なさなかった複製と同じ宛先・出口を持つ別の経路 (経路表のダンプに出た静的なホスト経路など) を落とす
		if key := r.String(); seen[key] {
			return nil
		} else {
			seen[key] = true
		}
		if clone {
			c.ignored = append(c.ignored, *r)
			return nil
		}
		found = append(found, fmt.Sprintf("%s → %s", what, r))
		return nil
	}
	probe := func(what string, args ...string) error {
		out, err := c.query(args...)
		r, err := routeVerdict(what, out, err)
		if err != nil || r == nil {
			return err
		}
		return judge(what, r)
	}
	netName := fmt.Sprintf("%s/%d", base, ones)
	if err := probe(netName, "-net", netName); err != nil {
		return nil, err
	}
	start := be32(base)
	for i := 0; i < count; i++ {
		ip := net.IPv4(byte((start+uint32(i))>>24), byte((start+uint32(i))>>16), byte((start+uint32(i))>>8), byte(start+uint32(i))).String()
		if err := probe(ip, ip); err != nil {
			return nil, err
		}
	}
	// 経路表のダンプに見える経路で、サブネットと重なるもの。複製の下に隠れて、上の問い合わせでは返らなかった経路
	// (親の全宛先が複製済みの狭い経路) をここで見つける。上で既に当たった経路は、同じものをもう一度数えるだけで害は無い。
	if c.dump == nil {
		return nil, errors.New("経路表を読む手段が無い (複製の下に隠れた経路が無いことを確かめられない)")
	}
	entries, err := c.dump()
	if err != nil {
		return nil, fmt.Errorf("経路表を読めない (複製の下に隠れた経路が無いことを確かめられない): %v", err)
	}
	want := netip.PrefixFrom(netip.AddrFrom4([4]byte(base)), ones).Masked()
	for i := range entries {
		e := &entries[i]
		if e.prefix.Bits() == 0 || !e.prefix.Overlaps(want) {
			continue // 既定経路 (範囲つきのものも含む) と、サブネットに掛からない経路
		}
		if err := judge("経路表の "+e.prefix.String(), &e.routeInfo); err != nil {
			return nil, err
		}
	}
	if len(found) > 0 {
		const show = 4
		more := ""
		if len(found) > show {
			more = fmt.Sprintf(" ほか %d 件", len(found)-show)
			found = found[:show]
		}
		return nil, fmt.Errorf("%w: %s%s", errRouteOverlap, strings.Join(found, "; "), more)
	}
	return c.ignored, nil
}

// reportClones は、競合と見なさなかった複製経路が、feth を上げたあとにどこへ向いているかを記録に出す。
// サブネットの経路が入ると、その範囲の複製はカーネルが消すので、ホスト側の feth へ向くはず。そうなっていない宛先は、
// 複製が消えるまでトンネルを通らない (相手のアドレスがこれに当たると、接続中でも通信できない)。調べて記録するだけで、経路は変えない。
func reportClones(ignored []routeInfo, hostIf string, query routeQuery, logf func(string, ...any)) {
	const show = 8
	for i, clone := range ignored {
		ip := clone.dest
		if i == show {
			logf("経路: 複製経路の確認は %d 件まで (残り %d 件は省く)", show, len(ignored)-show)
			return
		}
		out, err := query(ip)
		r := parseRoute(out)
		switch {
		case err != nil || r.dest == "":
			logf("経路: 複製経路があった %s の、feth を上げたあとの経路を確かめられない: %v %s", ip, err, strings.TrimSpace(out))
		case r.iface == hostIf:
			logf("経路: 複製経路があった %s は、feth を上げたあと %s へ向いている (複製は消えた)", ip, hostIf)
		default:
			logf("経路: 注意: 複製経路があった %s が、feth を上げたあとも %s へ向いている (%s)。この複製が消えるまで、%s 宛てはトンネルを通らない",
				ip, r.iface, r, ip)
		}
	}
}

func be32(b []byte) uint32 {
	return uint32(b[0])<<24 | uint32(b[1])<<16 | uint32(b[2])<<8 | uint32(b[3])
}

// checkOverlap は、トンネルのサブネットが既存のアドレス・経路と重ならないことを確かめる
// (稼働中の VPN の経路を奪わないため)。調べられなかったら始めない。
// 競合と見なさなかった「既定経路の複製」も返す (routeChecker.cloneOfDefault)。
func checkOverlap(cidr string, query routeQuery, dump routeDump) (ignoredClones []routeInfo, _ error) {
	ip, subnet, err := net.ParseCIDR(cidr)
	if err != nil {
		return nil, err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, fmt.Errorf("既存のアドレスを調べられない: %w", err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && (subnet.Contains(n.IP) || n.Contains(ip)) {
			return nil, fmt.Errorf("%s が既存のアドレス %s と重なる", cidr, n)
		}
	}
	return (&routeChecker{query: query, dump: dump}).check(subnet)
}

// resolver は宛先候補 (名前またはアドレス:ポート) を裏で解決して持つ。
// トンネルの処理を名前解決で待たせないため、endpoints は今持っている結果をすぐ返す。
type resolver struct {
	specs []string
	mu    sync.Mutex
	cache map[string][]netip.AddrPort
	last  time.Time
	busy  bool
}

func newResolver(specs []string) *resolver {
	r := &resolver{specs: specs, cache: map[string][]netip.AddrPort{}}
	for _, s := range specs { // アドレスの直書きは解決を待たずに使える
		if ap, err := netip.ParseAddrPort(s); err == nil {
			r.cache[s] = []netip.AddrPort{netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())}
		}
	}
	r.refresh()
	return r
}

func (r *resolver) refresh() {
	r.mu.Lock()
	if r.busy || time.Since(r.last) < 5*time.Second {
		r.mu.Unlock()
		return
	}
	r.busy, r.last = true, time.Now()
	r.mu.Unlock()
	go func() {
		for _, s := range r.specs {
			if _, err := netip.ParseAddrPort(s); err == nil {
				continue
			}
			host, port, err := net.SplitHostPort(s)
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			ips, err := net.DefaultResolver.LookupNetIP(ctx, "ip4", host)
			cancel()
			if err != nil {
				continue // 解決できない間は前回の結果を使い続ける
			}
			pn, err := net.LookupPort("udp", port)
			if err != nil {
				continue
			}
			var aps []netip.AddrPort
			for _, ip := range ips {
				aps = append(aps, netip.AddrPortFrom(ip.Unmap(), uint16(pn)))
			}
			r.mu.Lock()
			r.cache[s] = aps
			r.mu.Unlock()
		}
		r.mu.Lock()
		r.busy = false
		r.mu.Unlock()
	}()
}

// endpoints は今わかっている宛先を重複なしで返し、裏で解決をやり直す (回線が変わると名前の指す先も変わり得る)。
func (r *resolver) endpoints() []netip.AddrPort {
	r.refresh()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []netip.AddrPort
	seen := map[netip.AddrPort]bool{}
	for _, s := range r.specs {
		for _, ap := range r.cache[s] {
			if !seen[ap] {
				seen[ap] = true
				out = append(out, ap)
			}
		}
	}
	return out
}

// openConn は設定に従って UDP を束縛する。initiator は空きポート (接続を始める側なので待ち受けない)。
func openConn(l *config.Loaded) (*net.UDPConn, error) {
	addr, err := udpListenAddr(l)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return nil, fmt.Errorf("UDP の束縛に失敗 (%s): %w", addr, err)
	}
	conn.SetReadBuffer(4 << 20)
	conn.SetWriteBuffer(4 << 20)
	return conn, nil
}

// tunnelConfig は設定からトンネルの設定を作り、initiator なら宛先候補の解決を、responder なら受理時刻の持ち越しを付ける。
// statePath は受理時刻のファイル (run・vpeer は設定ディレクトリの中、serve は状態ディレクトリの中)。
// 返す initTSTracker は受理時刻の保存の成否を数える (状態 JSON 用。initiator は「対象外」のまま)。
func tunnelConfig(l *config.Loaded, statePath string) (tunnel.Config, *initTSTracker) {
	tc := l.Tunnel()
	tc.Logf = logf
	tr := &initTSTracker{}
	if tc.Initiator {
		tc.Endpoints = newResolver(l.Endpoints).endpoints
	} else {
		floor, state, msg := loadInitTS(statePath, time.Now())
		logf("%s", msg)
		tr.start(statePath, state, floor)
		tc.InitTSFloor = floor
		tc.SaveInitTS = tr.save
	}
	return tc, tr
}

// 受理時刻のファイルの状態 (起動の記録の state= と、状態 JSON の init_ts.state)。
const (
	initTSNone       = "none"       // ファイルが無い (初回の起動、または初期化のあと)
	initTSOK         = "ok"         // 読めた・保存できた
	initTSCorrupt    = "corrupt"    // 在るが使えない (形式が違う・長すぎる・symlink・通常ファイルでない)
	initTSUnreadable = "unreadable" // 在るが読めない (権限・I/O)
)

// loadInitTS は、前回までのプロセスが受理した開始メッセージの時刻の最大値をファイルから読み、ファイルの状態と、
// 起動の記録に出す文を返す。
// ファイルが無い・壊れている・読めない場合は 0 (時刻の状態なし = このプロセスが受理したものだけを覚える従来の動作) で
// 始める。壊れたファイルは消さない (次に開始を受理したときに、新しい値で置き換わる)。
// 値は相手の時計の時刻。now (この端末の時計) は、値が大きく先に進んでいるときの注意を出すためだけに使い、
// 受け付けるかどうかの判断には使わない (起動直後はこの端末の時計が合っていないことがある)。
func loadInitTS(path string, now time.Time) (floor uint64, state, msg string) {
	floor, err := initts.Load(path)
	switch {
	case err == nil:
	case os.IsNotExist(err):
		return 0, initTSNone, fmt.Sprintf("init_ts state=none 受理時刻のファイル %s が無い。時刻の状態なしで始める (過去に受理した開始の再送を、次に開始を受理するまで拒否できない)", path)
	case errors.Is(err, initts.ErrCorrupt):
		return 0, initTSCorrupt, fmt.Sprintf("init_ts state=corrupt 受理時刻のファイル %s が壊れている (%v)。時刻の状態なしで始める (過去に受理した開始の再送を、次に開始を受理するまで拒否できない)", path, err)
	default:
		return 0, initTSUnreadable, fmt.Sprintf("init_ts state=unreadable 受理時刻のファイル %s を読めない (%v)。時刻の状態なしで始める (過去に受理した開始の再送を、次に開始を受理するまで拒否できない)", path, err)
	}
	at := time.Unix(0, int64(floor))
	msg = fmt.Sprintf("init_ts state=loaded 受理時刻を読み込んだ: これ以下の時刻の開始は受け付けない (相手の時計で %s)", at.Format(time.RFC3339))
	if ahead := at.Sub(now); ahead > 10*time.Minute {
		msg += fmt.Sprintf("。注意: この端末の時計より %s 進んでいる。相手の開始メッセージは、相手の時計がこの値を超えるまで拒否される。相手の時計が正しいのに接続できない場合は、両端を止めてから %s を初期化する (手順は packaging/README.md の復旧手順)", ahead.Round(time.Second), path)
	}
	return floor, initTSOK, msg
}

// statsLoop は every ごとに状態を 1 行出す。extra は呼び出し側が足す項目。
func statsLoop(ctx context.Context, e *tunnel.Engine, every time.Duration, extra func() string) {
	t := time.NewTicker(every)
	defer t.Stop()
	start := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			logf("stats up=%d established=%d %s %s %s", int(time.Since(start).Seconds()), b2i(e.Established()), e.StatusLine(), e.St.Line(), extra())
		}
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func cmdRun(args []string) int {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	blocking := rxModeFlag(fs)
	measure := fs.Bool("measure", false, "SIGUSR1 で計測スナップショットを記録")
	fs.Parse(args)
	if os.Geteuid() != 0 {
		logf("root で実行する (feth の作成と /dev/bpf に要る)")
		return 2
	}
	l, err := config.Load(*dir, config.LoadOpt{})
	if err != nil {
		logf("設定を読めない: %v", err)
		return 2
	}
	return runTunnel(l, runOpts{statePath: filepath.Join(l.Dir, initts.FileName), statsEvery: time.Second, measure: *measure, blocking: *blocking})
}

// runOpts は run と serve の違い。
type runOpts struct {
	blocking    bool
	measure     bool
	peers       []*config.Loaded // serve の起動時スナップショット
	statePath   string           // 受理時刻のファイル
	statsEvery  time.Duration    // 記録に stats を出す間隔
	statusPath  string           // 状態 JSON のファイル (空なら書かない)
	pubPath     string           // 公開用の状態ファイル (空なら書かない。statusPath が空のときも書かない)
	statusEvery time.Duration    // 状態 JSON を書く間隔
	virtual     bool             // feth と BPF の代わりに仮想の相手を使う (vserve。root 不要。経路・feth に触れない)
	fault       *dpFault         // 試験用の故障 (vserve だけ)
}

// runTunnel は読み込み済みの設定でトンネルを立ち上げ、終了シグナルまで動かし、この実行が作った feth を片付ける。
func runTunnel(l *config.Loaded, o runOpts) int {
	hostMAC, carrierMAC := config.MACs(l.Static.Public)
	if peerHost, _ := config.MACs(l.PeerStatic); bytes.Equal(peerHost, hostMAC) {
		logf("自機と相手の MAC が同じ値になった (%s)。どちらかの鍵を作り直す", hostMAC)
		return 2
	}
	var clones []routeInfo
	if !o.virtual {
		var err error
		if clones, err = checkOverlap(l.HostCIDR, routeGet, dumpRoutes); err != nil {
			logf("始めない: %v", err)
			return 1
		}
		for i, c := range clones {
			if i == 8 {
				logf("経路: 既定経路の複製は、ほか %d 件", len(clones)-i)
				break
			}
			logf("経路: サブネット内の宛先に、既定経路の複製にすぎないホスト経路がある (競合と見なさない): %s", c)
		}
	}
	ctx, cancel := withSignals() // feth を作る前に登録する
	defer cancel()
	// データ面が回復をあきらめたら、終了シグナルと同じ経路で止める (片付けて、終了コード 1)。
	dpFatal := func(string) { cancel() }

	conn, err := openConnMode(l, o.blocking)
	if err != nil {
		logf("%v", err)
		return 1
	}
	defer conn.Close()

	var (
		dp        *dataPlane
		extra     func() string
		down      = func() error { return nil }
		onMTU     func(int)
		mtuDone   chan struct{}
	)
	if o.virtual {
		ip, _, _ := net.ParseCIDR(l.HostCIDR)
		v := &vhost{mac: hostMAC, ip: ip.To4(), sinkPort: 47803, q: make(chan []byte, 4096)}
		dev := nopCloseDev{rd: v, wr: v}
		cfg := dpConfig{carrierIf: l.CarrierIf, hostIf: l.HostIf, virtual: true, fatal: dpFatal,
			open: func() (frameDev, string, error) { return dev, "virtual", nil },
			snap: func(name string) ifSnap { return ifSnap{Name: name, Flags: "virtual"} }}
		if o.fault != nil {
			cfg.open, cfg.snap = o.fault.wrap(dev, l.CarrierIf)
		}
		dp, _ = newDataPlane(cfg)
		extra = func() string { return v.line() + " " + dp.line() }
		logf("setup role=%s virtual=1 (feth と BPF を使わない)", l.Role)
	} else {
		lk := &link{pair: &feth.Pair{
			Host: l.HostIf, Carrier: l.CarrierIf, HostMAC: hostMAC, CarrierMAC: carrierMAC,
			HostCIDR: l.HostCIDR, MTU: l.MTU, Logf: logf,
		}}
		current.Store(lk)
		defer lk.down()
		down = lk.down
		logf("setup role=%s host=%s (%s %s) carrier=%s (%s) mtu=%d", l.Role, l.HostIf, l.HostCIDR, hostMAC, l.CarrierIf, carrierMAC, l.MTU)
		if err := lk.pair.Create(); err != nil {
			if errors.Is(err, feth.ErrExists) || errors.Is(err, feth.ErrOwned) || errors.Is(err, feth.ErrLocked) {
				logf("始めない: %v", err)
			} else {
				logf("立ち上げ失敗: %v", err)
			}
			lk.down() // この実行が作った分だけを巻き戻す
			return 1
		}
		reportClones(clones, l.HostIf, routeGet, logf)
		dp, err = newDataPlane(dpConfig{carrierIf: l.CarrierIf, hostIf: l.HostIf, fatal: dpFatal, detail: ifconfigDetail,
			open: func() (frameDev, string, error) { return openBPF(l.CarrierIf) }})
		if err != nil {
			logf("立ち上げ失敗: %v", err)
			lk.down()
			return 1
		}
		lk.carrier = dp
		extra = func() string { return fmt.Sprintf("bpf_kdrop=%d %s", dp.kdrop(), dp.line()) }
		mtuCh := make(chan int, 1)
		mtuDone = make(chan struct{})
		onMTU = func(mtu int) {
			for {
				select {
				case mtuCh <- mtu:
					return
				default:
					select {
					case <-mtuCh:
					default:
					}
				}
			}
		}
		go func() {
			defer close(mtuDone)
			for {
				select {
				case <-ctx.Done():
					return
				case mtu := <-mtuCh:
					if err := lk.pair.SetMTU(mtu); err != nil {
						logf("実効 MTU %d の反映に失敗: %v", mtu, err)
					} else {
						logf("feth MTU を更新: %s %s mtu=%d", l.HostIf, l.CarrierIf, mtu)
					}
				}
			}
		}()
	}
	// ここから先は、この実行が feth を持っている (他の実行は Create で止まる)。run では、受理時刻のファイルを
	// 書くのはこの後だけなので、同じファイルへ書くプロセスは 1 つになる (serve は、これより前に状態ディレクトリの
	// ロックを取っている → serve.go の lockVar)。
	e, tr, running, err := startEngines(l, o, conn, dp, onMTU)
	if err != nil {
		logf("トンネルを作れない: %v", err)
		cancel()
		if mtuDone != nil {
			<-mtuDone
		}
		down()
		return 1
	}
	if o.measure {
		requestMeasurements(ctx, e, extra)
	}
	if o.virtual {
		logf("tunnel up role=%s udp=%s virtual=1 host_mac=%s overlay=%s overhead=%d", l.Role, conn.LocalAddr(), hostMAC, l.HostCIDR, tunnel.Overhead)
	} else {
		hostIdx := 0
		if ifi, err := net.InterfaceByName(l.HostIf); err == nil {
			hostIdx = ifi.Index
		}
		logf("tunnel up role=%s udp=%s host_if=%s host_ifindex=%d host_mac=%s overlay=%s %s overhead=%d",
			l.Role, conn.LocalAddr(), l.HostIf, hostIdx, hostMAC, l.HostCIDR, dp.describe(), tunnel.Overhead)
	}
	var st *statusWriter
	if o.statusPath != "" {
		st = newStatusWriter(o.statusPath, o.statusEvery, l, e, tr, dp)
		st.pubPath = o.pubPath
		st.peers = running
		st.start()
	}
	go statsLoop(ctx, e, o.statsEvery, extra)
	e.Run(ctx)
	cancel()
	if mtuDone != nil {
		<-mtuDone
	}
	logf("final established=%d %s %s %s", b2i(e.Established()), e.StatusLine(), e.St.Line(), extra())
	rc := 0
	if reason := dp.failed(); reason != "" {
		// 終了シグナルではなく、データ面の回復をあきらめて止まった。常駐では launchd が起動し直し、feth の対を作り直す
		logf("データ面の回復をあきらめて終了する: %s", reason)
		rc = 1
	}
	downErr := down()
	if downErr != nil {
		rc = 1
	}
	if st != nil {
		// 定期の書き込みを止めて待ってから、片付けの結果 (成功なら stopped、失敗なら cleanup_failed) を書く
		st.finish(downErr)
	}
	return rc
}

func cmdReclaim(args []string) int {
	fs := flag.NewFlagSet("reclaim", flag.ExitOnError)
	hostIf := fs.String("host-if", "feth1100", "ホスト側の feth 名")
	carrierIf := fs.String("carrier-if", "feth1200", "搬送側の feth 名")
	unowned := fs.Bool("unowned", false, "所有記録の無い印つきの feth も回収する (このツールのプロセスが動いていないときだけ)")
	fs.Parse(args)
	// 所有記録だけが残っている場合 (作成の途中で死んだ実行など) も回収の対象。記録が残ると次の起動が中止される。
	if !feth.Exists(*hostIf) && !feth.Exists(*carrierIf) && !feth.HasRecord(*hostIf) && !feth.HasRecord(*carrierIf) {
		logf("reclaim: %s %s は無い (何もしない)", *hostIf, *carrierIf)
		return 0
	}
	if os.Geteuid() != 0 {
		logf("reclaim: 残り (feth か所有記録) があるが root でないので回収できない")
		return 1
	}
	r := &feth.Reclaimer{Logf: logf, Unowned: *unowned, SelfPID: os.Getpid()}
	if err := r.Reclaim(*hostIf, *carrierIf); err != nil {
		logf("reclaim: 回収しなかったものがある: %v", err)
		return 1
	}
	logf("reclaim ok")
	return 0
}
