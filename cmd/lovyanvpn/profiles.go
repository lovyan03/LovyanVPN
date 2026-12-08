package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"net/netip"
	"os"
	"path/filepath"
	"strings"

	"lovyanvpn/internal/config"
)

// プロファイルの操作。lovyanvpnctl が root で呼ぶ (設定ディレクトリは root の 700)。
//
//	lovyanvpn profiles         -etc DIR                 一覧と、有効なものを表示する (何も変えない)
//	lovyanvpn switch           -etc DIR 名前            有効なプロファイルを切り替える (再起動は lovyanvpnctl switch が行う)
//	lovyanvpn add-profile      -etc DIR 名前  < JSON    プロファイルを足す (内容は標準入力の JSON)
//	lovyanvpn remove-profile   -etc DIR 名前            プロファイルを消す (有効なものは消せない)
//	lovyanvpn rename-profile   -etc DIR 旧 新           名前を変える (有効なものなら active も追随する)
//	lovyanvpn migrate-profiles -etc DIR                 移行前の設定 (config.json) をプロファイル方式へ移す (install.sh が呼ぶ)
//
// 決まり (set-endpoints / set-listen と同じ):
//   - 設定ディレクトリは、serve が起動のたびに行うのと同じ検査 (checkConfDir) を通った場合だけ触る。
//   - 読んでから書くまで、設定ディレクトリのロック (lockConfDir) を持つ。
//   - 書く前に全体を検査し、通らなければ何も変えない。書いたあとも、serve と同じ検査と読み込みで確かめる。
//   - 相手の公開鍵と事前共有鍵の値は、画面にも記録にも出さない。事前共有鍵は引数で受けない (標準入力だけ)。
//   - サービスの再起動はしない。
//
// 終了コード: 0 = 行った / 2 = 使い方・名前や入力の形の誤り (何も変えていない) / 1 = それ以外の失敗 /
// 3 = switch だけ: 既にそのプロファイルが有効 (何も変えていない。lovyanvpnctl switch は、これを見て再起動を省く)

// rcSwitchSame は、switch が「既にそのプロファイルが有効」で何も変えなかったときの終了コード。
const rcSwitchSame = 3

// profileAfterWrite は試験用: 新しいファイルを置いたあと、確かめる前に呼ぶ (確かめに通らない場合を作る)。
var profileAfterWrite func(path string)

// errUsage は、使い方・名前や入力の形の誤りを表す (終了コード 2)。
var errUsage = errors.New("usage")

func usageErr(format string, a ...any) error {
	return fmt.Errorf("%w%s", errUsage, fmt.Sprintf(format, a...))
}

// profileRC は、プロファイルの操作のエラーを表示して、終了コードを返す。
func profileRC(cmd string, err error) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, errUsage) {
		fmt.Fprintf(os.Stderr, "%s: %s\n", cmd, strings.TrimPrefix(err.Error(), errUsage.Error()))
		return 2
	}
	fmt.Fprintf(os.Stderr, "%s: %v\n", cmd, err)
	return 1
}

// cmdProfile は、プロファイルの操作のコマンドの入口 (引数の数を確かめて、それぞれの処理を呼ぶ)。
func cmdProfile(cmd string, args []string) int {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	etc := fs.String("etc", "", "設定ディレクトリ (常駐用。管理者だけが読み書きできる場所)")
	fs.Parse(args)
	want, what := 1, " 名前"
	switch cmd {
	case "profiles", "migrate-profiles":
		want, what = 0, ""
	case "rename-profile":
		want, what = 2, " 旧 新"
	case "add-profile":
		what = " 名前 < JSON"
	}
	if *etc == "" || fs.NArg() != want {
		fmt.Fprintf(os.Stderr, "usage: lovyanvpn %s -etc DIR%s\n", cmd, what)
		return 2
	}
	owner := uint32(os.Geteuid())
	switch cmd {
	case "profiles":
		return profileRC(cmd, listProfiles(*etc, owner, os.Stdout))
	case "migrate-profiles":
		return profileRC(cmd, migrateProfiles(*etc, owner, os.Stdout))
	case "switch":
		same, err := switchProfile(*etc, owner, fs.Arg(0))
		if err != nil {
			return profileRC(cmd, err)
		}
		if same {
			fmt.Printf("既に有効: %s。何も変えていない\n", fs.Arg(0))
			return rcSwitchSame
		}
		fmt.Printf("有効なプロファイルを切り替えた: %s\n", fs.Arg(0))
		fmt.Println("まだ反映されていない: 動いているサービスは、起動時に読んだプロファイルのまま動いている。反映は再起動後 (lovyanvpnctl switch は、切り替えに続けて再起動する)")
		return 0
	case "add-profile":
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, addProfileMaxInput+1))
		if err != nil {
			return profileRC(cmd, fmt.Errorf("標準入力を読めない: %w (何も変えていない)", err))
		}
		if err := addProfile(*etc, owner, fs.Arg(0), raw); err != nil {
			return profileRC(cmd, err)
		}
		fmt.Printf("プロファイルを足した: %s (%s)\n", fs.Arg(0), config.ProfilePath(*etc, fs.Arg(0)))
		profile, _ := config.ParseProfile(raw)
		if profile.Role == config.RoleResponder {
			fmt.Println("responder のピアの追加は再起動後に反映する")
		} else {
			fmt.Println("有効なプロファイルは変えていない (切り替えは lovyanvpnctl switch)")
		}
		return 0
	case "remove-profile":
		if err := removeProfile(*etc, owner, fs.Arg(0)); err != nil {
			return profileRC(cmd, err)
		}
		fmt.Printf("プロファイルを消した: %s\n", fs.Arg(0))
		if peers, err := config.LoadService(*etc); err == nil && peers[0].Role == config.RoleResponder {
			fmt.Println("responder のピアの削除は再起動後に反映する")
		}
		return 0
	case "rename-profile":
		active, err := renameProfile(*etc, owner, fs.Arg(0), fs.Arg(1))
		if err != nil {
			return profileRC(cmd, err)
		}
		fmt.Printf("プロファイルの名前を変えた: %s → %s\n", fs.Arg(0), fs.Arg(1))
		if active {
			fmt.Println("有効なプロファイルだったので、active も新しい名前にした (内容は同じ。動いているサービスの状態の表示は、再起動するまで古い名前のまま)")
		}
		return 0
	}
	return 2
}

// withConfDir は、設定ディレクトリを検査し、ロックを取ってから fn を呼ぶ。検査かロックで止まった場合は、
// 「何も変えていない」を付けたエラーを返す。
func withConfDir(etc string, owner uint32, fn func() error) error {
	if err := checkConfDir(etc, owner); err != nil {
		return fmt.Errorf("%w (何も変えていない)", err)
	}
	lock, err := lockConfDir(etc)
	if err != nil {
		return fmt.Errorf("%w (何も変えていない)", err)
	}
	defer lock.Close()
	return fn()
}

func unchangedErr(err error) error { return fmt.Errorf("%w (何も変えていない)", err) }

// profileExists は、名前のプロファイルのファイルが在るかどうか (symlink などの「在るが通常ファイルでない」ものも在ると答える)。
func profileExists(etc, name string) (bool, error) {
	if _, err := os.Lstat(config.ProfilePath(etc, name)); err != nil {
		if os.IsNotExist(err) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

// listProfiles は、プロファイルの一覧と有効なものを出す。何も変えない (ロックも取らない: 読むだけ)。
// 出すのは、名前・役割・接続先か待ち受け・トンネル内のアドレスと、serve の検査を通るかどうか。鍵の値は出さない。
func listProfiles(etc string, owner uint32, w io.Writer) error {
	if err := checkConfDir(etc, owner); err != nil {
		return err
	}
	active, aerr := config.ReadActive(etc)
	names, err := config.ProfileNames(etc)
	if err != nil {
		return err
	}
	peers, serviceErr := config.LoadService(etc)
	responder := serviceErr == nil && peers[0].Role == config.RoleResponder
	switch {
	case responder:
		fmt.Fprintln(w, "responder: 全プロファイルをピアとして使う (設定の反映は再起動後)")
	case aerr == nil:
		fmt.Fprintf(w, "有効: %s\n", active)
	default:
		fmt.Fprintf(w, "有効: (決まっていない) %v\n", aerr)
	}
	found := false
	for _, n := range names {
		mark := " "
		if !responder && aerr == nil && n == active {
			mark, found = "*", true
		}
		l, err := config.LoadProfile(etc, n)
		if err != nil {
			fmt.Fprintf(w, "%s %-32s 使えない: %v\n", mark, n, err)
			continue
		}
		where := "listen=" + l.Listen
		if l.Role == config.RoleInitiator {
			where = "endpoints=" + strings.Join(l.Endpoints, ",")
		}
		fmt.Fprintf(w, "%s %-32s role=%s %s host_cidr=%s\n", mark, n, l.Role, where, l.HostCIDR)
	}
	if len(names) == 0 {
		fmt.Fprintln(w, "(プロファイルが 1 つも無い)")
	}
	if !responder && aerr == nil && !found {
		fmt.Fprintf(w, "注意: 有効なプロファイル %s のファイルが無い。このままではサービスは始まらない (lovyanvpnctl switch で、在るものへ切り替える)\n", active)
	}
	return nil
}

// switchProfile は、有効なプロファイルを name に切り替える (active を書き換える)。
// 切り替える前に、name のプロファイルが serve の検査 (config.LoadProfile = 起動時の読み込みと同じ) を通ることを確かめる。
// 通らない・無い場合は、何も変えない。same は、既に name が有効で、何も書かなかったことを表す。
func switchProfile(etc string, owner uint32, name string) (same bool, err error) {
	if err := config.CheckProfileName(name); err != nil {
		return false, usageErr("%v (何も変えていない)", err)
	}
	err = withConfDir(etc, owner, func() error {
		if current, err := config.LoadActive(etc); err == nil && current.Role == config.RoleResponder {
			return unchangedErr(errors.New("responder は全ピアを使うため switch は無効"))
		}
		if service, err := config.LoadService(etc); err == nil && service[0].Role == config.RoleResponder {
			return unchangedErr(errors.New("responder は全ピアを使うため switch は無効"))
		}
		target, err := config.LoadProfile(etc, name)
		if err != nil {
			return unchangedErr(fmt.Errorf("切り替え先が検査を通らない: %w", err))
		}
		if target.Role == config.RoleResponder {
			return unchangedErr(errors.New("responder への移行には responder 専用のピア集合が必要。switch は initiator 専用"))
		}
		path := filepath.Join(etc, config.ActiveName)
		// 今の active が読めなくても (無い・壊れている)、検査を通るプロファイルへの切り替えは行う (復旧の手段)
		old, rerr := os.ReadFile(path)
		if cur, aerr := config.ReadActive(etc); aerr == nil && cur == name {
			same = true
			return nil
		}
		if err := replaceFile(path, config.EncodeActive(name), 0o600, true, nil); err != nil {
			return unchangedErr(fmt.Errorf("%s を書けない: %w", path, err))
		}
		if profileAfterWrite != nil {
			profileAfterWrite(path)
		}
		verr := checkConfDir(etc, owner)
		if verr == nil {
			var l *config.Loaded
			if l, verr = config.LoadActive(etc); verr == nil && l.Profile != name {
				verr = errors.New("読み直した active が、書いた名前と違う")
			}
		}
		if verr == nil {
			return nil
		}
		// 取りやめ: active を元に戻す (元が無かったなら消す)
		var uerr error
		if rerr == nil {
			uerr = replaceFile(path, old, 0o600, true, nil)
		} else {
			uerr = os.Remove(path)
		}
		if uerr != nil {
			return fmt.Errorf("切り替えたあとの検査に通らない (%v)。%s を元に戻せない (%v)。今の %s は %s を指している", verr, config.ActiveName, uerr, config.ActiveName, name)
		}
		return fmt.Errorf("切り替えたあとの検査に通らない (%s は元に戻した): %w", config.ActiveName, verr)
	})
	return same, err
}

// addProfileMaxInput は、add-profile が標準入力から受ける大きさの上限。最大の内容でも 5 KiB に届かない。
const addProfileMaxInput = 64 << 10

// checkNewProfile は、add-profile で足す内容を厳密に検査する (root が設定に書く値なので、形の違うものは直さずに断る)。
// serve の読み込みの検査 (config.CheckProfile) より狭い: 既にある設定を読めなくしないため、読み込みの側は広げたままにし、
// 新しく書く入口だけを狭くする (set-endpoints の parseEndpointList と同じ考え方)。
//
//   - 役割と項目の整合: initiator は接続先が要り、待ち受けを持たない。responder は待ち受けが要り、接続先を持たない。
//   - 相手の公開鍵と事前共有鍵: base64 の 32 バイトで、余分な空白などの無い書き方 (既存の読み込みと同じ DecodeKey を通し、
//     さらに、読んだ値を書き直したものが入力と同じであること)。
//   - 接続先: set-endpoints と同じ検査 (parseEndpoint。上限 maxEndpoints 件・重複なし)。
//   - 待ち受け: 「:ポート」か「IPv4 のアドレス:ポート」。
//   - トンネル内のアドレス: IPv4 の「アドレス/長さ」(長さは 1〜30)。
//   - 時間と MTU: 省くか (0)、範囲内の値。
//
// エラー文に、鍵の値は入れない。
func checkNewProfile(p *config.Profile) error {
	for _, k := range []struct{ name, v string }{{"peer_public_key", p.PeerPublicKey}, {"psk", p.PSK}} {
		b, err := config.DecodeKey(k.v)
		if err != nil {
			if k.v == "" {
				return fmt.Errorf("%s が無い", k.name)
			}
			return fmt.Errorf("%s: %v", k.name, err)
		}
		if config.EncodeKey(b) != k.v {
			return fmt.Errorf("%s: base64 の書き方が正しくない (余分な空白などを入れない)", k.name)
		}
	}
	switch p.Role {
	case config.RoleInitiator:
		if p.Listen != "" {
			return fmt.Errorf("役割が %s のプロファイルは、待ち受け (listen) を持たない", p.Role)
		}
		if len(p.Endpoints) == 0 {
			return fmt.Errorf("役割が %s のプロファイルには、接続先 (endpoints) が 1 つ以上要る", p.Role)
		}
		if len(p.Endpoints) > maxEndpoints {
			return fmt.Errorf("接続先が多すぎる (%d 件。%d 件まで)", len(p.Endpoints), maxEndpoints)
		}
		seen := map[string]string{}
		for _, e := range p.Endpoints {
			key, err := parseEndpoint(e)
			if err != nil {
				return err
			}
			if prev, ok := seen[key]; ok {
				return fmt.Errorf("接続先 %q が重複している (%q と同じ)", e, prev)
			}
			seen[key] = e
		}
	case config.RoleResponder:
		if len(p.Endpoints) != 0 {
			return fmt.Errorf("役割が %s のプロファイルは、接続先 (endpoints) を持たない", p.Role)
		}
		if err := checkListen(p.Listen); err != nil {
			return err
		}
	default:
		return fmt.Errorf("role は %s か %s", config.RoleInitiator, config.RoleResponder)
	}
	if len(p.HostCIDR) > 18 {
		return errors.New("host_cidr が長すぎる")
	}
	pfx, err := netip.ParsePrefix(p.HostCIDR)
	if err != nil || !pfx.Addr().Is4() || pfx.Bits() < 1 || pfx.Bits() > 30 {
		return fmt.Errorf("host_cidr %q が IPv4 の「アドレス/長さ」(長さは 1〜30) でない", p.HostCIDR)
	}
	for _, v := range []struct {
		name        string
		v, min, max int
	}{
		{"keepalive_sec", p.KeepaliveSec, 1, 3600}, {"rekey_sec", p.RekeySec, 10, 86400},
		{"dead_sec", p.DeadSec, 1, 3600}, {"mtu", p.MTU, 576, 1500},
	} {
		if v.v != 0 && (v.v < v.min || v.v > v.max) { // 0 = 省いた (既定値)
			return fmt.Errorf("%s %d が範囲外 (%d〜%d。省けば既定値)", v.name, v.v, v.min, v.max)
		}
	}
	return nil
}

// checkListen は、待ち受け「:ポート」か「IPv4 のアドレス:ポート」を検査する。
func checkListen(s string) error {
	if s == "" {
		return fmt.Errorf("役割が %s のプロファイルには、待ち受け (listen) が要る", config.RoleResponder)
	}
	if len(s) > 21 { // 255.255.255.255:65535
		return errors.New("listen が長すぎる")
	}
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return fmt.Errorf("listen %q は「:ポート」か「IPv4 のアドレス:ポート」の形でない", s)
	}
	if host := s[:i]; host != "" {
		if a, err := netip.ParseAddr(host); err != nil || !a.Is4() {
			return fmt.Errorf("listen %q は「:ポート」か「IPv4 のアドレス:ポート」の形でない", s)
		}
	}
	if _, err := parsePort(s[i+1:]); err != nil {
		return fmt.Errorf("listen %q: %v", s, err)
	}
	return nil
}

// addProfile は、標準入力から受けた JSON (raw) を、name のプロファイルとして足す。
// 書く前に全体を検査し (名前・JSON の形・checkNewProfile・serve と同じ config.CheckProfile)、失敗したら何も書かない。
// 同じ名前が在れば失敗する (置き換えない)。置くのは「在れば失敗する」操作 (link) で行い、既にあるものを上書きしない。
// 置いたあと、profiles/ をディスクへ送る (中身は、置く前に送ってある)。送れなければ、置いたものを取り除いて失敗する:
// 足したプロファイルは、あとで switch が active の参照先にするので、「足せた」と答える時点でディスクに残っていること。
func addProfile(etc string, owner uint32, name string, raw []byte) error {
	if err := config.CheckProfileName(name); err != nil {
		return usageErr("%v (何も変えていない)", err)
	}
	if len(raw) > addProfileMaxInput {
		return usageErr("入力が大きすぎる (上限 %d バイト)。何も変えていない", addProfileMaxInput)
	}
	p, err := config.ParseProfile(raw)
	if err != nil {
		return usageErr("%v (何も変えていない)", err)
	}
	if err := checkNewProfile(p); err != nil {
		return usageErr("%v (何も変えていない)", err)
	}
	b, err := p.Encode()
	if err != nil {
		return unchangedErr(err)
	}
	return withConfDir(etc, owner, func() error {
		if ok, err := profileExists(etc, name); err != nil {
			return unchangedErr(err)
		} else if ok {
			return unchangedErr(fmt.Errorf("プロファイル %s は既にある (置き換えない。内容を変えるなら、別の名前で足すか、消してから足す)", name))
		}
		names, err := config.ProfileNames(etc)
		if err != nil {
			return unchangedErr(err)
		}
		if len(names) >= config.MaxProfiles {
			return unchangedErr(fmt.Errorf("プロファイルが多すぎる (今 %d 件。%d 件まで)", len(names), config.MaxProfiles))
		}
		candidate, err := config.CheckProfile(etc, p)
		if err != nil {
			return unchangedErr(fmt.Errorf("足す内容が検査を通らない: %w", err))
		}
		peers, serviceErr := config.LoadService(etc)
		if serviceErr != nil {
			if active, err := config.LoadActive(etc); err == nil && active.Role == config.RoleResponder {
				return unchangedErr(fmt.Errorf("現在の responder 設定が検査を通らない: %w", serviceErr))
			}
		} else if peers[0].Role == config.RoleResponder {
			m, err := config.ReadMachine(etc)
			if err != nil {
				return unchangedErr(err)
			}
			candidate.Profile = name
			if err := config.ValidateResponder(append(peers, candidate), m.Listen); err != nil {
				return unchangedErr(err)
			}
		}
		dir := filepath.Join(etc, config.ProfilesDir)
		if _, err := os.Lstat(dir); os.IsNotExist(err) {
			return unchangedErr(fmt.Errorf("%s が無い (設定がプロファイル方式になっていない)", dir))
		}
		path := config.ProfilePath(etc, name)
		tmp, err := stageFile(path, b, 0o600, true)
		if err != nil {
			return unchangedErr(fmt.Errorf("%s に書けない: %w", dir, err))
		}
		err = config.Link(tmp, path) // 在れば失敗する (rename と違い、上書きしない)
		os.Remove(tmp)
		if err != nil {
			return unchangedErr(fmt.Errorf("%s を置けない: %w", path, err))
		}
		if err := config.SyncDir(dir); err != nil {
			if rerr := os.Remove(path); rerr != nil {
				return fmt.Errorf("%s をディスクへ送れない (%v)。置いた %s を取り除くこともできない (%v)", dir, err, path, rerr)
			}
			return unchangedErr(fmt.Errorf("%s をディスクへ送れない: %w", dir, err))
		}
		if profileAfterWrite != nil {
			profileAfterWrite(path)
		}
		verr := checkConfDir(etc, owner)
		if verr == nil {
			_, verr = config.LoadProfile(etc, name)
		}
		if verr == nil {
			return nil
		}
		if rerr := os.Remove(path); rerr != nil {
			return fmt.Errorf("足したプロファイルが検査を通らない (%v)。取り除くこともできない (%v)。%s が残っている", verr, rerr, path)
		}
		return fmt.Errorf("足したプロファイルが検査を通らない (取り除いた。何も変えていない): %w", verr)
	})
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// activeForChange は、消す・名前を変える操作の前に、有効なプロファイルの名前を読む。
// active が無い (有効なものが決まっていない) なら空を返す。active が在るのに読めない・正しくない場合は、どれが有効かが
// 分からないので、エラーにする (有効なものを消したり、active を置き去りにしたりしないため)。
func activeForChange(etc string) (string, error) {
	name, err := config.ReadActive(etc)
	switch {
	case err == nil:
		return name, nil
	case errors.Is(err, config.ErrNoActive), errors.Is(err, config.ErrLegacy):
		return "", nil
	}
	return "", fmt.Errorf("どのプロファイルが有効かを確かめられない: %w (先に lovyanvpnctl switch で有効なものを決める)", err)
}

// removeProfile は、name のプロファイルを消す。有効なプロファイルは消せない (先に別のものへ切り替える)。
// 書き換える前の内容を残したファイル (.bak) があれば、それも消す (bak は事前共有鍵の値を含む)。
// 事前共有鍵の完全な消去ではない: 移行で作られたプロファイルの事前共有鍵は、移行前のファイル (psk.key) にも残っている。
func removeProfile(etc string, owner uint32, name string) error {
	if err := config.CheckProfileName(name); err != nil {
		return usageErr("%v (何も変えていない)", err)
	}
	return withConfDir(etc, owner, func() error {
		if ok, err := profileExists(etc, name); err != nil {
			return unchangedErr(err)
		} else if !ok {
			return unchangedErr(fmt.Errorf("プロファイル %s が無い", name))
		}
		if peers, err := config.LoadService(etc); err == nil && peers[0].Role == config.RoleResponder {
			if len(peers) == 1 {
				return unchangedErr(errors.New("responder の最後のピアは消せない"))
			}
		} else {
			active, err := activeForChange(etc)
			if err != nil {
				return unchangedErr(err)
			}
			if active == name {
				return unchangedErr(fmt.Errorf("プロファイル %s は有効なので消せない (先に lovyanvpnctl switch で別のものへ切り替える)", name))
			}
		}
		path := config.ProfilePath(etc, name)
		if err := os.Remove(path); err != nil {
			return unchangedErr(fmt.Errorf("%s を消せない: %w", path, err))
		}
		syncDir(filepath.Dir(path))
		if err := os.Remove(path + profileBakExt); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("プロファイル %s は消したが、書き換える前の内容 %s を消せない: %w", name, path+profileBakExt, err)
		}
		return nil
	})
}

// renameProfile は、プロファイルの名前を oldName から newName に変える。新しい名前の規則と重複を検査する。
// 有効なプロファイルなら、active も新しい名前にする (wasActive)。
//
// 手順は、どこで止まっても・電源が落ちても「active が、在って読めるプロファイルを指している」が崩れない順にしてある:
// ① 新しい名前を、同じファイルへのもう 1 つの名前として置く (link。新しい名前が既に在れば失敗する)
// ② 中身と profiles/ をディスクへ送る (新しい名前を残す)。送れなければ ① を取り消す (何も変えていない)
// ③ 有効なプロファイルなら、active を新しい名前にする (config.PublishActive: 一時ファイルから置き換え、etc をディスクへ送る)。
// 置き換えられなければ ① を取り消す (何も変えていない)。置き換えたあと etc を送れなければ、古い名前を消さずに止まる
// (電源断のあとに active が古い名前へ戻っても、参照先が在る)
// ④ 古い名前を消し、profiles/ をディスクへ送る。書き換える前の内容 (.bak) があれば、名前を合わせて移す。
//
// ② を ③ の前に行うのは、active (etc の中) と新しい名前 (profiles/ の中) が別のディレクトリにあり、etc を送っても
// profiles/ の新しい名前は残らないため。以前は ② が無く、profiles/ を送るのは古い名前を消したあとだった。
func renameProfile(etc string, owner uint32, oldName, newName string) (wasActive bool, err error) {
	for _, n := range []string{oldName, newName} {
		if err := config.CheckProfileName(n); err != nil {
			return false, usageErr("%v (何も変えていない)", err)
		}
	}
	if oldName == newName {
		return false, usageErr("新しい名前が、今の名前と同じ (何も変えていない)")
	}
	err = withConfDir(etc, owner, func() error {
		if ok, err := profileExists(etc, oldName); err != nil {
			return unchangedErr(err)
		} else if !ok {
			return unchangedErr(fmt.Errorf("プロファイル %s が無い", oldName))
		}
		oldPath, newPath := config.ProfilePath(etc, oldName), config.ProfilePath(etc, newName)
		for _, p := range []string{newPath, newPath + profileBakExt} {
			if _, err := os.Lstat(p); err == nil {
				return unchangedErr(fmt.Errorf("プロファイル %s は既にある (%s)", newName, filepath.Base(p)))
			} else if !os.IsNotExist(err) {
				return unchangedErr(err)
			}
		}
		active, err := activeForChange(etc)
		if err != nil {
			return unchangedErr(err)
		}
		wasActive = active == oldName
		if wasActive {
			// 有効なプロファイルは、serve の検査を通るものだけを動かす (通らないものを指したまま名前だけ変えない)
			if _, err := config.LoadProfile(etc, oldName); err != nil {
				return unchangedErr(fmt.Errorf("有効なプロファイルが検査を通らない: %w", err))
			}
		}
		profDir := filepath.Dir(newPath)
		if err := config.Link(oldPath, newPath); err != nil { // ①
			return unchangedErr(fmt.Errorf("%s を置けない: %w", newPath, err))
		}
		// cancel は ① を取り消す (what = できなかったこと)。有効なプロファイルは oldName のまま
		cancel := func(what string, err error) error {
			if rerr := os.Remove(newPath); rerr != nil {
				return fmt.Errorf("%s (%v)。置いた %s を取り除けない (%v)。有効なプロファイルは変えていない (同じ内容のプロファイルが 2 つの名前で在る)", what, err, newPath, rerr)
			}
			return unchangedErr(fmt.Errorf("%s: %w", what, err))
		}
		if err := config.SyncFile(newPath); err != nil { // ②
			return cancel(newPath+" の中身をディスクへ送れない", err)
		}
		if err := config.SyncDir(profDir); err != nil {
			return cancel(profDir+" をディスクへ送れない", err)
		}
		if wasActive { // ③
			apath := filepath.Join(etc, config.ActiveName)
			published, err := config.PublishActive(etc, newName)
			if err != nil && !published {
				return cancel(apath+" を書けない", err)
			}
			if err != nil {
				return fmt.Errorf("%s を新しい名前 %s にしたが、ディスクへ送れない: %w (古い名前 %s は消していない。同じ内容のプロファイルが 2 つの名前で在る)", config.ActiveName, newName, err, oldName)
			}
		}
		if err := config.Remove(oldPath); err != nil { // ④
			return fmt.Errorf("新しい名前 %s は置いたが、古い名前 %s を消せない: %w (同じ内容のプロファイルが 2 つの名前で在る)", newName, oldPath, err)
		}
		if err := config.SyncDir(profDir); err != nil {
			return fmt.Errorf("名前は変えたが、古い名前 %s を消したことをディスクへ送れない: %w (電源が落ちると、古い名前が残ることがある。新しい名前と有効なプロファイルは保存済み)", oldName, err)
		}
		if err := os.Rename(oldPath+profileBakExt, newPath+profileBakExt); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("名前は変えたが、書き換える前の内容 %s を新しい名前へ移せない: %w", oldPath+profileBakExt, err)
		}
		if wasActive {
			if l, err := config.LoadActive(etc); err != nil || l.Profile != newName {
				return fmt.Errorf("名前は変えたが、変えたあとの有効なプロファイルの読み込みに通らない: %v", err)
			}
		}
		return nil
	})
	return wasActive, err
}

// migrateVerifyHook は試験用: 移したあとの検査の代わりに呼ぶ (検査に通らない場合を作る)。
var migrateVerifyHook func() error

// migrateProfiles は、移行前の形 (config.json と鍵のファイル) の設定ディレクトリを、プロファイル方式へ移す。
// 移す前と移したあとに、serve と同じ場所・権限の検査 (checkConfDir) と読み込みを通す。通らなければ、移行前の形に
// 戻して失敗する (config.Migrate)。既にプロファイル方式なら、何も変えない。
func migrateProfiles(etc string, owner uint32, w io.Writer) error {
	return withConfDir(etc, owner, func() error {
		verify := func() error {
			if migrateVerifyHook != nil {
				return migrateVerifyHook()
			}
			return checkConfDir(etc, owner)
		}
		res, err := config.Migrate(etc, verify)
		if err != nil {
			return err
		}
		switch res {
		case config.MigrateNone:
			if _, err := config.LoadActive(etc); err != nil {
				return fmt.Errorf("移すもの (%s) が無く、プロファイル方式としても読めない: %w (何も変えていない)", config.ConfigName, err)
			}
			fmt.Fprintln(w, "既にプロファイル方式。何も変えていない")
		case config.MigrateFinished:
			fmt.Fprintf(w, "前回の移行の続きを行った: %s を %s に名前を変えた (有効なプロファイルは、移行前の設定と同じ内容)\n", config.ConfigName, config.MigratedName)
		case config.MigrateDone:
			fmt.Fprintf(w, "プロファイル方式へ移した: %s → %s (有効 = %s)。feth の名前は %s へ。%s は %s として残した\n",
				config.ConfigName, filepath.Join(config.ProfilesDir, config.DefaultProfile+config.ProfileExt), config.DefaultProfile,
				config.MachineName, config.ConfigName, config.MigratedName)
			fmt.Fprintln(w, "移す前とあとで、読み込まれる設定 (鍵・相手・宛先・アドレス・時間・インターフェース) が同じことを確かめた")
		}
		return nil
	})
}
