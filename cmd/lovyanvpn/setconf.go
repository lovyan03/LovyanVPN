package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/tunnel"
)

// 常駐用の設定の書き換え (set-endpoints / set-listen)。lovyanvpnctl が root で呼ぶ。GUI の設定編集も、ここを通す。
//
//	lovyanvpn set-endpoints -etc DIR ホスト:ポート[,ホスト:ポート...]   (initiator 専用)
//	lovyanvpn set-listen    -etc DIR ポート                             (responder 専用)
//
// 書き換える対象は、有効なプロファイル (設定ディレクトリの active が指す profiles/<名前>.json)。以前は config.json が
// 対象だった。プロファイル方式にしたので対象のファイルが変わったが、検査と書き換えの性質は同じ (下の決まり)。
// 書き換える前の内容を残すファイルも、config.json.bak から profiles/<名前>.json.bak に変わった。
//
// 決まり:
//   - 引数は厳密に検査する (parseEndpointList / parsePort)。root が設定に書く値なので、形の違うものは直さずに断る。
//   - 設定ディレクトリは、serve が起動のたびに行うのと同じ検査 (checkManaged・checkEtcFiles) を通った場合だけ触る。
//     管理者 = このコマンドを実行している利用者 (実際の導入では root。試験では一時ディレクトリの持ち主)。
//   - プロファイルの該当の 1 項目だけを差し替える。他の項目は読んだ値のまま書き戻す (相手の公開鍵と事前共有鍵の値も
//     そのまま。画面には出さない。鍵のファイルと active には書かない)。
//   - 書く前に、書き換えたあとの内容が serve の読み込み (config.LoadActive と同じ検証) を通ることを確かめる。
//     通らなければ何も変えない。
//   - 書く順序 (setConfig): ① 今の内容を bak 用の一時ファイルに書く (bak にはまだ触れない) ② 新しい内容を
//     置き換えでプロファイルに置く ③ 置いたファイルを serve と同じ検査と読み込みでもう一度確かめる ④ 通ったら、
//     ① の一時ファイルを bak に置く。bak に触れるのは、書き換えが通ったあとの ④ だけ。
//     **失敗した書き換えは bak を変えない** (bak は「最後に成功した書き換えの、直前の内容」であり続ける)。
//     ② が失敗すれば何も変えていない。③ ④ が失敗すればプロファイルを元の内容に戻して失敗する。
//   - サービスの再起動はしない。動いている serve は起動時に読んだ値で動き続ける。
//
// 終了コード: 0 = 書き換えた (または、既に同じ値で何も変えていない) / 2 = 使い方・引数の形の誤り (何も変えていない) /
// 1 = それ以外の失敗 (役割が合わない・場所や設定が検査を通らない・書けない。メッセージに、変えたかどうかを出す:
// 「何も変えていない」と出すのは、プロファイルにも bak にも触れる前に止まった場合だけ)

// profileBakExt は、書き換える前のプロファイルの内容を残すファイルの、名前の末尾 (profiles/<名前>.json.bak。600)。
// 残すのは直前の 1 世代。プロファイルの名前の一覧 (config.ProfileNames) は、.json で終わる名前だけを数えるので、
// bak をプロファイルとして数えることは無い。
const profileBakExt = ".bak"

// setConfAfterWrite は試験用: 新しいプロファイルを置いたあと、確かめる前に呼ぶ (確かめに通らない場合を作る)。
var setConfAfterWrite func(path string)

// errSetConfBusy は、同じ設定ディレクトリの書き換えが既に動いていることを表す。
var errSetConfBusy = errors.New("同じ設定ディレクトリの書き換えが既に動いている")

func cmdSetConf(name string, args []string) int {
	fs := flag.NewFlagSet(name, flag.ExitOnError)
	etc := fs.String("etc", "", "設定ディレクトリ (常駐用。管理者だけが読み書きできる場所)")
	fs.Parse(args)
	what := "ホスト:ポート[,ホスト:ポート...]"
	switch name {
	case "set-listen":
		what = "ポート"
	case "set-mtu":
		what = fmt.Sprintf("MTU(%d〜%d)", tunnel.MinMTU, tunnel.MaxMTU)
	}
	if *etc == "" || fs.NArg() != 1 {
		fmt.Fprintf(os.Stderr, "usage: lovyanvpn %s -etc DIR %s\n", name, what)
		return 2
	}
	var edit func(f *config.Profile) error
	switch name {
	case "set-listen":
		port, err := parsePort(fs.Arg(0))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v (何も変えていない)\n", name, err)
			return 2
		}
		edit = func(f *config.Profile) error {
			if f.Role != config.RoleResponder {
				return fmt.Errorf("この設定の役割は %s。待ち受けのポートを持つのは %s だけ", f.Role, config.RoleResponder)
			}
			// 束縛するアドレスの部分 (既定は空 = 全て) は変えない。差し替えるのはポートだけ
			host, _, err := net.SplitHostPort(f.Listen)
			if err != nil {
				return fmt.Errorf("今の listen %q を「アドレス:ポート」として読めない", f.Listen)
			}
			f.Listen = net.JoinHostPort(host, strconv.Itoa(port))
			return nil
		}
	case "set-mtu":
		mtu, err := parseMTU(fs.Arg(0))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v (何も変えていない)\n", name, err)
			return 2
		}
		edit = func(f *config.Profile) error {
			if f.Role != config.RoleInitiator {
				return fmt.Errorf("この設定の役割は %s。MTU の変更は %s 側で行う (%s は接続先の希望 MTU に自動追従する)", f.Role, config.RoleInitiator, config.RoleResponder)
			}
			f.MTU = mtu
			return nil
		}
	default:
		eps, err := parseEndpointList(fs.Arg(0))
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v (何も変えていない)\n", name, err)
			return 2
		}
		edit = func(f *config.Profile) error {
			if f.Role != config.RoleInitiator {
				return fmt.Errorf("この設定の役割は %s。接続先を持つのは %s だけ", f.Role, config.RoleInitiator)
			}
			f.Endpoints = eps
			return nil
		}
	}
	ch, err := setConfigMode(*etc, uint32(os.Geteuid()), edit, name == "set-listen")
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		return 1
	}
	show := func(f *config.Profile) string {
		switch name {
		case "set-listen":
			return f.Listen
		case "set-mtu":
			m := f.MTU
			if m == 0 {
				m = config.DefaultMTU
			}
			return strconv.Itoa(m)
		default:
			return strings.Join(f.Endpoints, ",")
		}
	}
	if ch.changed && ch.name == "" {
		fmt.Printf("マシン共通の待ち受けを書き換えた: %s\n  前: %s\n  後: %s\n", ch.path, show(ch.old), show(ch.new))
		fmt.Println("反映は再起動後 (sudo lovyanvpnctl restart)")
		return 0
	}
	if !ch.changed {
		fmt.Printf("既に同じ値 (%s)。何も変えていない: %s (有効なプロファイル %s)\n", show(ch.new), ch.path, ch.name)
		return 0
	}
	fmt.Printf("設定を書き換えた: %s (有効なプロファイル %s)\n", ch.path, ch.name)
	fmt.Printf("  前: %s\n  後: %s\n", show(ch.old), show(ch.new))
	fmt.Printf("  書き換える前の内容: %s\n", ch.path+profileBakExt)
	fmt.Println("まだ反映されていない: 動いているサービスは、起動時に読んだ値のまま動いている。反映は再起動後 (sudo lovyanvpnctl restart。自動では再起動しない)")
	return 0
}

// parsePort は、ポートを表す 10 進の整数 (1〜65535) だけを受ける。符号・空白・先頭の 0・数字以外の文字は受けない。
func parsePort(s string) (int, error) {
	bad := fmt.Errorf("ポート %q は 1〜65535 の整数でない", s)
	if s == "" || len(s) > 5 || s[0] == '0' {
		return 0, bad
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, bad
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 || n > 65535 {
		return 0, bad
	}
	return n, nil
}

// parseMTU は、MTU を表す 10 進の整数 (576〜1500) だけを受ける。符号・空白・先頭の 0・数字以外の文字は受けない。
func parseMTU(s string) (int, error) {
	bad := fmt.Errorf("MTU %q は %d〜%d の整数でない", s, tunnel.MinMTU, tunnel.MaxMTU)
	if s == "" || len(s) > 4 || s[0] == '0' {
		return 0, bad
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, bad
		}
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < tunnel.MinMTU || n > tunnel.MaxMTU {
		return 0, bad
	}
	return n, nil
}

// 接続先の一覧の上限。一覧は公開用の状態ファイルにそのまま出て (publicStatusDoc.Endpoints)、serve は接続のたびに
// 一覧を順に名前解決するので、際限なく受けない。
//
//   - maxEndpointLen: 1 件の長さ。DNS 名の最大長 253 文字 (RFC 1035 の 255 オクテットの制限を、末尾の . なしの表記に
//     直した長さ。checkDNSName と同じ値) + 区切りの「:」1 文字 + ポートの最大 5 桁 = 259 文字。形の検査を通る要素は
//     これを超えないので、正しい要素を新たに断ることは無い (長すぎる入力を、中身を調べる前に断るための値)。
//   - maxEndpoints: 件数。この VPN は 2 台の間の 1 対 1 で、接続先の候補は「同じ相手へ届く別の宛先」(DDNS 名・LAN の
//     アドレスなど)。実際に使うのは 2〜4 件で、その 4 倍の余裕を取って 16 件。
//
// 最大の一覧 (16 件 × 259 文字) でも、引数は 16×259+15 = 4,159 バイト、公開用の状態ファイルは 6 KiB 未満で、
// 読み手 (アプリ) の上限 1 MiB の 1/170 以下 (TestPublicStatusSizeBound が実際の出力で確かめる)。
const (
	maxEndpointLen = 253 + 1 + 5
	maxEndpoints   = 16
)

// parseEndpointList は、カンマ区切りの「ホスト:ポート」の一覧を受ける。1 件以上 maxEndpoints 件以下で、重複が無く、
// 各要素が parseEndpoint を通ること。空白・空の要素・余分な文字は受けない。返すのは渡された文字列のまま (書き方を直さない)。
func parseEndpointList(s string) ([]string, error) {
	if s == "" {
		return nil, errors.New("接続先が 1 つも無い")
	}
	if n := strings.Count(s, ",") + 1; n > maxEndpoints {
		return nil, fmt.Errorf("接続先が多すぎる (%d 件。%d 件まで)", n, maxEndpoints)
	}
	var eps []string
	seen := map[string]string{}
	for _, e := range strings.Split(s, ",") {
		key, err := parseEndpoint(e)
		if err != nil {
			return nil, err
		}
		if prev, ok := seen[key]; ok {
			return nil, fmt.Errorf("接続先 %q が重複している (%q と同じ)", e, prev)
		}
		seen[key] = e
		eps = append(eps, e)
	}
	return eps, nil
}

// parseEndpoint は「ホスト:ポート」を 1 つ検査し、重複を見分けるための形 (名前は小文字、ポートは数値) を返す。
// ホストは IPv4 のアドレスか DNS 名。IPv6 のアドレスは受けない: このトンネルの UDP は IPv4 だけ (openConn・resolver) で、
// IPv6 の宛先は書けても繋がらない。
func parseEndpoint(e string) (key string, err error) {
	if len(e) > maxEndpointLen { // エラー文に長い入力をそのまま出さない
		return "", fmt.Errorf("接続先 %q… が長すぎる (%d 文字。1 件は %d 文字まで)", e[:32], len(e), maxEndpointLen)
	}
	i := strings.LastIndexByte(e, ':')
	if i < 0 {
		return "", fmt.Errorf("接続先 %q は「ホスト:ポート」の形でない", e)
	}
	host, port := e[:i], e[i+1:]
	if strings.ContainsAny(host, ":[]") {
		return "", fmt.Errorf("接続先 %q: IPv6 のアドレスは使えない (このトンネルの UDP は IPv4 だけ)", e)
	}
	p, err := parsePort(port)
	if err != nil {
		return "", fmt.Errorf("接続先 %q: %v", e, err)
	}
	if a, err := netip.ParseAddr(host); err == nil { // ここへ来るのは IPv4 だけ (: を含まない)
		return fmt.Sprintf("%s:%d", a, p), nil
	}
	if err := checkDNSName(host); err != nil {
		return "", fmt.Errorf("接続先 %q: %v", e, err)
	}
	return fmt.Sprintf("%s:%d", strings.ToLower(host), p), nil
}

// checkDNSName は、host が DNS 名として正しい形であることを確かめる: 全体で 253 文字以内、. で区切った各ラベルが
// 1〜63 文字の英数字と - で、- で始まらず・終わらない。末尾の . は受けない。最後のラベルが数字だけのもの (1.2.3 や
// 256.1.1.1 のような、アドレスの書き損じ) も受けない。
func checkDNSName(host string) error {
	if host == "" {
		return errors.New("ホストが空")
	}
	if len(host) > 253 {
		return errors.New("ホストの名前が長すぎる (253 文字まで)")
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if l == "" || len(l) > 63 || l[0] == '-' || l[len(l)-1] == '-' {
			return fmt.Errorf("ホスト %q は DNS 名としても IPv4 のアドレスとしても正しい形でない", host)
		}
		for i := 0; i < len(l); i++ {
			c := l[i]
			if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-') {
				return fmt.Errorf("ホスト %q に使えない文字がある (英数字と - と . だけ)", host)
			}
		}
	}
	if strings.Trim(labels[len(labels)-1], "0123456789") == "" {
		return fmt.Errorf("ホスト %q は DNS 名としても IPv4 のアドレスとしても正しい形でない", host)
	}
	return nil
}

// confChange は setConfig が行ったこと。
type confChange struct {
	name     string // 書き換えた (有効な) プロファイルの名前
	path     string // そのファイル
	old, new *config.Profile
	changed  bool // 偽なら、既に同じ値で、何も書いていない
}

// lockConfDir は設定ディレクトリそのものをロックする (読んでから書くまでの間に、別の書き換えを挟ませない)。
// ロック用のファイルは作らない: 設定ディレクトリの中身は「600 の通常ファイルだけ」と決めてあり、余計なものを増やさない。
func lockConfDir(dir string) (*os.File, error) {
	d, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		d.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w (%s)", errSetConfBusy, dir)
		}
		return nil, fmt.Errorf("%s をロックできない: %w", dir, err)
	}
	return d, nil
}

// checkConfDir は、設定ディレクトリの場所と中身を、serve が起動のたびに行うのと同じ基準で確かめる。
func checkConfDir(etc string, owner uint32) error {
	if err := checkManaged(etc, owner); err != nil {
		return err
	}
	return checkEtcFiles(etc, owner)
}

// setConfig は、etc の有効なプロファイル (active が指す profiles/<名前>.json) を edit で書き換える。
// 下の説明の「プロファイル」はそのファイル、「bak」は同じ名前に .bak を付けたファイル。
//
// 失敗を返した場合に何が変わっているかは、エラー文に必ず出す:
//   - 「何も変えていない」: プロファイルにも bak にも触れる前に止まった (unchanged で包んだエラー)。
//   - 「<名前>.json は元の内容に戻した」: 新しい内容を置いたあとで失敗し、元の内容を置き直した。bak は変えていない。
//   - 「元の内容に戻せない」: 置き直しにも失敗した。プロファイルは元の内容ではない。元の内容がある場所を出す。
//
// どの失敗でも bak は変えない。bak を置くのは、新しいプロファイルが検査を通ったあとの最後の 1 手だけで、
// 失敗した試行が「戻し先の 1 世代」を消すことは無い。先に bak を置く順序だと、プロファイルの置き換えに失敗した時点で、
// bak は既に今の内容で上書きされていて、直前の成功した書き換えの戻し先が失われる。
//
// 有効なプロファイルが決まらない (active が無い・正しくない・移行前の形) 場合は、何も変えずに失敗する。
func setConfig(etc string, owner uint32, edit func(*config.Profile) error) (*confChange, error) {
	return setConfigMode(etc, owner, edit, false)
}

func setConfigMode(etc string, owner uint32, edit func(*config.Profile) error, listen bool) (*confChange, error) {
	unchanged := func(err error) error { return fmt.Errorf("%w (何も変えていない)", err) }
	if err := checkConfDir(etc, owner); err != nil {
		return nil, unchanged(err)
	}
	lock, err := lockConfDir(etc)
	if err != nil {
		return nil, unchanged(err)
	}
	defer lock.Close()
	if listen {
		peers, err := config.LoadService(etc)
		if err != nil {
			return nil, unchanged(err)
		}
		if peers[0].Role == config.RoleResponder {
			m, err := config.ReadMachine(etc)
			if err != nil {
				return nil, unchanged(err)
			}
			active, _ := config.ReadActive(etc)
			if len(peers) > 1 || m.Listen != "" || active != peers[0].Profile {
				change, err := setMachineListen(etc, m, peers[0].Listen, edit)
				if err != nil {
					return nil, unchanged(err)
				}
				return change, nil
			}
		}
	}
	name, err := config.ReadActive(etc)
	if err != nil {
		return nil, unchanged(err)
	}
	path := config.ProfilePath(etc, name)
	bak := path + profileBakExt
	base, bakBase := filepath.Base(path), filepath.Base(bak)
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, unchanged(fmt.Errorf("有効なプロファイル %s を読めない: %w", name, err))
	}
	old, err := config.ParseProfile(raw)
	if err != nil {
		return nil, unchanged(fmt.Errorf("%s: %w", base, err))
	}
	nf := *old
	nf.Endpoints = append([]string(nil), old.Endpoints...) // 写しを渡す
	if err := edit(&nf); err != nil {
		return nil, unchanged(err)
	}
	// 書く前に確かめる: 書いてから気づくと、検査に通らない設定が置かれている間に serve が起動するすきまができる
	if _, err := config.CheckProfile(etc, &nf); err != nil {
		return nil, unchanged(fmt.Errorf("書き換えたあとの設定が検査を通らない: %w", err))
	}
	b, err := nf.Encode()
	if err != nil {
		return nil, unchanged(err)
	}
	if ob, err := old.Encode(); err == nil && bytes.Equal(ob, b) { // 値が同じ (ファイルの書き方の違いは見ない)
		return &confChange{name: name, path: path, old: old, new: &nf}, nil
	}
	// ① 今の内容を、bak 用の一時ファイルに書いておく (bak にはまだ触れない)。新しいプロファイルを置く前に
	// 作るのは、置いたあとで「元の内容を残す場所が無い」とならないようにするため
	tmpBak, err := stageFile(bak, raw, 0o600, true)
	if err != nil {
		return nil, unchanged(fmt.Errorf("書き換える前の内容を残すファイルを %s に作れない: %w", filepath.Dir(bak), err))
	}
	// ② 新しい内容を置く。replaceFile がエラーを返すのは、プロファイルを置き換える前に止まった場合だけ
	if err := replaceFile(path, b, 0o600, true, nil); err != nil {
		os.Remove(tmpBak)
		return nil, unchanged(fmt.Errorf("%s を書けない: %w", path, err))
	}
	if setConfAfterWrite != nil {
		setConfAfterWrite(path)
	}
	// ③ 置いたものを、serve が起動時に行うのと同じ検査と読み込みで確かめる
	fail := "書き換えた設定が検査を通らない"
	verr := checkConfDir(etc, owner)
	if verr == nil {
		var l *config.Loaded
		if l, verr = config.LoadActive(etc); verr == nil {
			if got, rerr := os.ReadFile(path); rerr != nil || !bytes.Equal(got, b) || l.Profile != name {
				verr = errors.New("読み直した内容が、書いた内容と違う")
			}
		}
	}
	// ④ 通ったら、書き換える前の内容を bak に置く。置けなければ、書き換えごと取りやめる
	// (「成功した書き換えでは、変更前の内容が bak にある」を崩さない)
	if verr == nil {
		if verr = commitFile(tmpBak, bak, true); verr == nil {
			return &confChange{name: name, path: path, old: old, new: &nf, changed: true}, nil
		}
		fail = fmt.Sprintf("書き換える前の内容を %s に残せない", bak)
	}
	// 取りやめ: プロファイルを元の内容に戻す。bak には触れていない
	if rerr := replaceFile(path, raw, 0o600, true, nil); rerr != nil {
		// 元の内容は tmpBak にある (消さずに残す)
		return nil, fmt.Errorf("%s (%v)。%s を元の内容に戻せない (%v)。%s は今、元の内容ではない。元の内容は %s にある (%s は変えていない)",
			fail, verr, path, rerr, base, tmpBak, bakBase)
	}
	os.Remove(tmpBak)
	return nil, fmt.Errorf("%s (%s は元の内容に戻した。%s は変えていない): %w", fail, base, bakBase, verr)
}

// setMachineListen publishes one machine-wide setting atomically; publication
// never exposes a group with only some profiles updated.
func setMachineListen(etc string, m *config.Machine, current string, edit func(*config.Profile) error) (*confChange, error) {
	old := &config.Profile{Role: config.RoleResponder, Listen: current}
	next := *old
	if err := edit(&next); err != nil {
		return nil, err
	}
	path := filepath.Join(etc, config.MachineName)
	result := &confChange{path: path, old: old, new: &next}
	if current == next.Listen {
		return result, nil
	}
	m.Listen = next.Listen
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := replaceFile(path, append(raw, '\n'), 0o600, true, nil); err != nil {
		return nil, err
	}
	result.changed = true
	return result, nil
}
