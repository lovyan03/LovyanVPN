package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"

	"lovyanvpn/internal/config"
)

// ポートは 1〜65535 の 10 進の整数だけ。
func TestParsePort(t *testing.T) {
	for s, want := range map[string]int{"1": 1, "80": 80, "47800": 47800, "65535": 65535} {
		if got, err := parsePort(s); err != nil || got != want {
			t.Errorf("%q: %d %v (期待 %d)", s, got, err, want)
		}
	}
	for _, s := range []string{"", "0", "65536", "100000", "047800", "00", "+1", "-1", " 1", "1 ", "1\n", "1\t", "1.0", "1e3", "0x10", "abc", "4780a",
		"１２", "1,2", "1 2", "999999999999999999999"} {
		if got, err := parsePort(s); err == nil {
			t.Errorf("%q を受理した (%d)", s, got)
		}
	}
}

// 接続先の一覧: カンマ区切りの「ホスト:ポート」。ホストは DNS 名か IPv4 のアドレス。1 件以上・重複なし・余分な文字なし。
func TestParseEndpointList(t *testing.T) {
	long63 := strings.Repeat("a", 63)
	name253 := strings.Join([]string{long63, long63, long63, strings.Repeat("b", 61)}, ".") // 63*3 + 61 + 3 = 253
	for _, s := range []string{
		"vpn.example.com:47800,backup.example.org:47800",
		"192.0.2.7:47800",
		"localhost:1",
		"a-b.example:65535",
		"xn--abc.jp:1",
		"A.Example:1,b.example:1",
		"a.example:1,a.example:2", // 同じホストでもポートが違えば別
		"192.0.2.7:1,a.example:1,192.0.2.8:1",
		"3com.example:1,1.2.3.example:1",
		long63 + ".example:1",
		name253 + ":1",
	} {
		got, err := parseEndpointList(s)
		if err != nil {
			t.Errorf("%q を拒否した: %v", s, err)
			continue
		}
		if strings.Join(got, ",") != s { // 渡した文字列のまま・順序も同じ
			t.Errorf("%q: 返した一覧が違う: %q", s, got)
		}
	}
	for _, s := range []string{
		"", ",", "a.example:1,", ",a.example:1", "a.example:1,,b.example:2", // 0 件・空の要素
		"a.example", "a.example:", ":47800", "47800", ":", // ホストかポートが無い
		"a.example:0", "a.example:65536", "a.example:047800", "a.example:http", "a.example:-1", "a.example:1.5", // ポート
		" a.example:1", "a.example:1 ", "a.example :1", "a.example: 1", "a.example:1, b.example:2", "a.example:1\n", "a.example:1\x00", "a\texample:1", // 空白・制御文字
		"a_b.example:1", "-a.example:1", "a-.example:1", "a..example:1", ".example:1", "a.example.:1", "日本語.example:1", "a.example:1/x", // 名前の形
		"http://a.example:1", "user@a.example:1", "a.example:1;id", "a.example:1|b", "$(id).example:1", "a.example:1'", "a*.example:1",
		strings.Repeat("a", 64) + ".example:1", name253 + "c:1", // ラベル 64 文字・全体 254 文字
		"[::1]:47800", "::1:47800", "2001:db8::1:47800", "[2001:db8::1]:47800", "[192.0.2.7]:1", // IPv6 と角括弧
		"1.2.3:47800", "256.1.1.1:1", "01.2.3.4:1", "1.2.3.4.5:1", "0x7f.0.0.1:1", "1.2.3.4.:1", "127.1:1", "12345:1", // アドレスの書き損じ
		"a.example:1,a.example:1", "a.example:1,A.EXAMPLE:1", "192.0.2.7:1,192.0.2.7:1", "a.example:1,b.example:2,a.example:1", // 重複
	} {
		if got, err := parseEndpointList(s); err == nil {
			t.Errorf("%q を受理した: %q", s, got)
		}
	}
}

// confFixture は、鍵と相手がそろった (serve が読み込める) 設定ディレクトリを、管理下の条件を満たす場所に作る。
// 返すのは、指定した役割の設定ディレクトリと、その親。設定はプロファイル方式 (有効なプロファイルは default)。
func confFixture(t *testing.T, role string) (etc, base string) {
	t.Helper()
	base = realTemp(t)
	r, i := filepath.Join(base, "r"), filepath.Join(base, "i")
	do := func(args ...string) string {
		t.Helper()
		out, rc := run(t, args...)
		if rc != 0 {
			t.Fatalf("%v: rc=%d\n%s", args, rc, out)
		}
		return out
	}
	do("keygen", "-dir", r, "-role", "responder", "-psk")
	do("keygen", "-dir", i, "-role", "initiator")
	psk, err := os.ReadFile(filepath.Join(r, config.PSKName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(i, config.PSKName), psk, 0o600); err != nil {
		t.Fatal(err)
	}
	do("setpeer", "-dir", r, "-pub", strings.TrimSpace(do("pubkey", "-dir", i)))
	do("setpeer", "-dir", i, "-pub", strings.TrimSpace(do("pubkey", "-dir", r)), "-endpoint", "192.0.2.7:47800", "-endpoint", "old.example:47800")
	for _, d := range []string{r, i} { // 常駐用の設定ディレクトリは、中身が全部 600 (install.sh がそう置く)
		if err := os.Chmod(filepath.Join(d, config.PublicKeyName), 0o600); err != nil {
			t.Fatal(err)
		}
		do("migrate-profiles", "-etc", d) // プロファイル方式へ (install.sh がそうする)
	}
	if role == config.RoleResponder {
		return r, base
	}
	return i, base
}

// dirSnap は、ディレクトリの中身の名前・種類と権限・中身・inode・更新時刻を 1 つの文字列にする (何も変えていないことの比較用)。
func dirSnap(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		st, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		if st.IsDir() { // profiles/ の中身も比べる
			lines = append(lines, fmt.Sprintf("%s/ {%s}", e.Name(), dirSnap(t, p)))
			continue
		}
		b, _ := os.ReadFile(p)
		lines = append(lines, fmt.Sprintf("%s %v ino=%d mtime=%d %x", e.Name(), st.Mode(), st.Sys().(*syscall.Stat_t).Ino, st.ModTime().UnixNano(), b))
	}
	sort.Strings(lines)
	st, _ := os.Lstat(dir)
	return fmt.Sprintf("%v\n%s", st.Mode(), strings.Join(lines, "\n"))
}

func names(t *testing.T, dir string) string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var ns []string
	for _, e := range ents {
		ns = append(ns, e.Name())
	}
	return strings.Join(ns, " ")
}

func setEndpoints(eps ...string) func(*config.Profile) error {
	return func(f *config.Profile) error { f.Endpoints = eps; return nil }
}

// 試験の設定ディレクトリの中身 (confFixture が作る形)。有効なプロファイルは default。
const (
	profBase    = "default.json"
	profBakBase = "default.json.bak"
	etcNames    = "active config.json.migrated machine.json private.key profiles psk.key public.key"
)

// profPaths は、有効なプロファイル (default) のファイルと、その bak の場所。
func profPaths(etc string) (path, bak string) {
	path = config.ProfilePath(etc, config.DefaultProfile)
	return path, path + profileBakExt
}

// profNames は profiles/ の中身の名前。
func profNames(t *testing.T, etc string) string {
	t.Helper()
	return names(t, filepath.Join(etc, config.ProfilesDir))
}

// 正常系: 該当の項目だけが変わり、他の項目と鍵のファイルはそのまま。プロファイルとその bak は 600 で、
// bak は書き換える前の内容。一時ファイルを残さない。書き換えたあとの設定を serve と同じ読み込みが通す。
func TestSetConfig(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	path, bak := profPaths(etc)
	old := syscall.Umask(0) // umask によらず 600
	defer syscall.Umask(old)

	raw0, _ := os.ReadFile(path)
	f0, err := config.ParseProfile(raw0)
	if err != nil {
		t.Fatal(err)
	}
	keys := map[string]string{}
	for _, n := range []string{config.PrivateKeyName, config.PublicKeyName, config.PSKName} {
		keys[n] = dirSnapOne(t, filepath.Join(etc, n))
	}
	ch, err := setConfig(etc, me, setEndpoints("new.example:47800", "192.0.2.9:47801"))
	if err != nil || !ch.changed {
		t.Fatalf("書き換え: %+v %v", ch, err)
	}
	if !reflect.DeepEqual(ch.old.Endpoints, []string{"192.0.2.7:47800", "old.example:47800"}) || !reflect.DeepEqual(ch.new.Endpoints, []string{"new.example:47800", "192.0.2.9:47801"}) {
		t.Fatalf("前後の値: %v → %v", ch.old.Endpoints, ch.new.Endpoints)
	}
	raw1, _ := os.ReadFile(path)
	want := *f0
	want.Endpoints = []string{"new.example:47800", "192.0.2.9:47801"}
	if wb, _ := want.Encode(); !bytes.Equal(raw1, wb) {
		t.Fatalf("該当の項目のほかが変わった:\n%s\n期待:\n%s", raw1, wb)
	}
	l, err := config.LoadActive(etc)
	if err != nil || !reflect.DeepEqual(l.Endpoints, want.Endpoints) || l.Profile != config.DefaultProfile {
		t.Fatalf("書き換えたあとの読み込み: %v", err)
	}
	if b, _ := os.ReadFile(bak); !bytes.Equal(b, raw0) {
		t.Fatalf("bak が書き換える前の内容でない:\n%s", b)
	}
	for _, p := range []string{path, bak} {
		if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || st.Sys().(*syscall.Stat_t).Uid != me {
			t.Fatalf("%s が、管理者が所有する 600 の通常ファイルでない: %v", p, err)
		}
	}
	for n, before := range keys {
		if after := dirSnapOne(t, filepath.Join(etc, n)); after != before {
			t.Fatalf("%s に触れた:\n前 %s\n後 %s", n, before, after)
		}
	}
	if got, pgot := names(t, etc), profNames(t, etc); got != etcNames || pgot != profBase+" "+profBakBase {
		t.Fatalf("設定ディレクトリの中身: %s / profiles: %s", got, pgot)
	}
	if a := mustRead(t, filepath.Join(etc, config.ActiveName)); string(a) != "default\n" {
		t.Fatalf("active に触れた: %q", a)
	}
	if err := checkConfDir(etc, me); err != nil { // bak があっても、serve の検査は通る
		t.Fatalf("書き換えたあとの設定ディレクトリが serve の検査を通らない: %v", err)
	}

	// 既に同じ値: 何も書かない (bak も前のまま)
	snap := dirSnap(t, etc)
	if ch, err := setConfig(etc, me, setEndpoints("new.example:47800", "192.0.2.9:47801")); err != nil || ch.changed {
		t.Fatalf("同じ値: %+v %v", ch, err)
	}
	if got := dirSnap(t, etc); got != snap {
		t.Fatalf("同じ値なのに何か変えた:\n前\n%s\n後\n%s", snap, got)
	}
	// 2 回目の書き換え: bak は直前の内容 (1 世代)
	if _, err := setConfig(etc, me, setEndpoints("third.example:1")); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(bak); !bytes.Equal(b, raw1) {
		t.Fatalf("2 回目の bak が直前の内容でない:\n%s", b)
	}

	// --- 何も変えずに失敗する場合
	snap = dirSnap(t, etc)
	same := func(what string, err error, word string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), word) || !strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("%s: エラーが違う: %v", what, err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 何か変えた:\n前\n%s\n後\n%s", what, snap, got)
		}
	}
	_, err = setConfig(etc, me, func(*config.Profile) error { return errors.New("役割が違う") })
	same("書き換えを断った (役割違い)", err, "役割が違う")
	_, err = setConfig(etc, me, func(f *config.Profile) error { f.MTU = 9000; return nil })
	same("書き換えたあとの内容が検査を通らない", err, "mtu")
	_, err = setConfig(etc, me, func(f *config.Profile) error { f.Endpoints = nil; return nil })
	same("接続先が無くなる", err, "endpoints")
	lock, err := lockConfDir(etc)
	if err != nil {
		t.Fatal(err)
	}
	_, err = setConfig(etc, me, setEndpoints("busy.example:1"))
	if !errors.Is(err, errSetConfBusy) {
		t.Fatalf("別の書き換えが動いているのに通った: %v", err)
	}
	same("別の書き換えが動いている", err, "既に動いている")
	lock.Close()
	// 設定ディレクトリが管理下の条件を満たさない (serve が始めないのと同じ基準)
	os.Chmod(etc, 0o750)
	_, err = setConfig(etc, me, setEndpoints("x.example:1"))
	os.Chmod(etc, 0o700)
	same("設定ディレクトリが 750", err, "広すぎる")
	os.Chmod(filepath.Join(etc, config.PSKName), 0o640)
	_, err = setConfig(etc, me, setEndpoints("x.example:1"))
	os.Chmod(filepath.Join(etc, config.PSKName), 0o600)
	same("鍵のファイルが 640", err, "広すぎる")
	pdir := filepath.Join(etc, config.ProfilesDir)
	os.Chmod(pdir, 0o750)
	_, err = setConfig(etc, me, setEndpoints("x.example:1"))
	os.Chmod(pdir, 0o700)
	same("profiles が 750", err, "広すぎる")
	os.Chmod(path, 0o640)
	_, err = setConfig(etc, me, setEndpoints("x.example:1"))
	os.Chmod(path, 0o600)
	same("プロファイルが 640", err, "広すぎる")
	if _, err := setConfig(etc, me+1, setEndpoints("x.example:1")); err == nil || !strings.Contains(err.Error(), "管理者") {
		t.Fatalf("所有者が管理者でない設定ディレクトリを通した: %v", err)
	}
	if _, err := setConfig("etc", me, setEndpoints("x.example:1")); err == nil {
		t.Fatal("相対パスを通した")
	}
	link := etc + "-link"
	os.Symlink(etc, link)
	if _, err := setConfig(link, me, setEndpoints("x.example:1")); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink の設定ディレクトリを通した: %v", err)
	}
	if got := dirSnap(t, etc); got != snap {
		t.Fatalf("断ったのに何か変えた:\n前\n%s\n後\n%s", snap, got)
	}
}

func dirSnapOne(t *testing.T, path string) string {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	return fmt.Sprintf("%v ino=%d mtime=%d %x", st.Mode(), st.Sys().(*syscall.Stat_t).Ino, st.ModTime().UnixNano(), b)
}

// 書いたあとの確かめに通らなければ、元の内容に戻して失敗する (プロファイルは元の内容・600。serve の読み込みが通る)。
func TestSetConfigRollback(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	path, bak := profPaths(etc)
	raw0, _ := os.ReadFile(path)
	defer func() { setConfAfterWrite = nil }()
	for what, breakIt := range map[string]func(p string){
		"壊れた JSON": func(p string) { os.WriteFile(p, []byte("{broken"), 0o600) },
		"検査に通らない値": func(p string) {
			os.WriteFile(p, bytes.Replace(mustRead(t, p), []byte(`"mtu": 1400`), []byte(`"mtu": 9000`), 1), 0o600)
		},
		"権限が広い":              func(p string) { os.Chmod(p, 0o644) },
		"書いた内容と違う値":          func(p string) { os.WriteFile(p, raw0, 0o600) },
		"余計なファイル":            func(p string) { os.Mkdir(filepath.Join(etc, "stray"), 0o700) },
		"profiles の下にディレクトリ": func(p string) { os.Mkdir(filepath.Join(filepath.Dir(p), "straydir"), 0o700) },
	} {
		called := 0
		setConfAfterWrite = func(p string) {
			called++
			if b := mustRead(t, p); !bytes.Contains(b, []byte("new.example:47800")) {
				t.Errorf("%s: 確かめる時点で、新しい内容が置かれていない:\n%s", what, b)
			}
			breakIt(p)
		}
		_, err := setConfig(etc, me, setEndpoints("new.example:47800"))
		os.Remove(filepath.Join(etc, "stray"))
		os.Remove(filepath.Join(etc, config.ProfilesDir, "straydir"))
		if called != 1 || err == nil || !strings.Contains(err.Error(), "元の内容に戻した") {
			t.Fatalf("%s: called=%d err=%v", what, called, err)
		}
		if b := mustRead(t, path); !bytes.Equal(b, raw0) {
			t.Fatalf("%s: 元の内容に戻っていない:\n%s", what, b)
		}
		if st, _ := os.Lstat(path); !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: 戻したプロファイルが 600 の通常ファイルでない: %v", what, st.Mode())
		}
		if !strings.Contains(err.Error(), profBakBase+" は変えていない") || !strings.Contains(err.Error(), profBase+" は元の内容に戻した") || strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("%s: エラー文が、変えたものを正しく伝えていない: %v", what, err)
		}
		// 失敗した書き換えは bak を作らない (この設定はまだ一度も書き換えに成功していない)。一時ファイルも残さない
		if _, err := os.Lstat(bak); !os.IsNotExist(err) {
			t.Fatalf("%s: 失敗した書き換えが bak を作った: %v", what, err)
		}
		if got, pgot := names(t, etc), profNames(t, etc); got != etcNames || pgot != profBase {
			t.Fatalf("%s: bak か一時ファイルが残った: %s / profiles: %s", what, got, pgot)
		}
		if l, err := config.LoadActive(etc); err != nil || !reflect.DeepEqual(l.Endpoints, []string{"192.0.2.7:47800", "old.example:47800"}) {
			t.Fatalf("%s: 戻したあとの読み込み: %v", what, err)
		}
		if err := checkConfDir(etc, me); err != nil {
			t.Fatalf("%s: 戻したあとの設定ディレクトリが serve の検査を通らない: %v", what, err)
		}
	}
	// 試験用の割り込みが無ければ、同じ書き換えは通る (ここで初めて bak ができる)
	setConfAfterWrite = nil
	if ch, err := setConfig(etc, me, setEndpoints("new.example:47800")); err != nil || !ch.changed {
		t.Fatalf("割り込みなし: %+v %v", ch, err)
	}
	if b := mustRead(t, bak); !bytes.Equal(b, raw0) {
		t.Fatalf("成功した書き換えの bak が、書き換える前の内容でない:\n%s", b)
	}
}

// ufImmutable は chflags の uchg (所有者でも書き換え・名前の変更・削除ができない)。rename の失敗を作るのに使う。
const ufImmutable = 0x2

// lockFile は path に uchg を付ける (path への rename が失敗するようになる)。試験の終わりに必ず外す。
func lockFile(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Chflags(path, ufImmutable); err != nil {
		t.Skipf("uchg を付けられない (この場所では rename の失敗を作れない): %v", err)
	}
	t.Cleanup(func() { syscall.Chflags(path, 0) })
}

func unlockFile(t *testing.T, path string) {
	t.Helper()
	if err := syscall.Chflags(path, 0); err != nil {
		t.Fatal(err)
	}
}

// 失敗した書き換えは bak (profiles/<名前>.json.bak。以前の config.json.bak) を変えない (SR-1)。bak は「最後に成功した書き換えの、直前の内容」であり続け、
// エラー文は、何を変えて何を変えていないかを正しく伝える。失敗は実際の rename の失敗 (uchg) で作る。
func TestSetConfigFailureKeepsBak(t *testing.T) {
	me := uint32(os.Geteuid())
	defer func() { setConfAfterWrite = nil }()
	// 設定 A を B に書き換えた状態 (config=B / bak=A) を作る
	setup := func(t *testing.T) (etc, path, bak string, rawA, rawB []byte) {
		etc, _ = confFixture(t, config.RoleInitiator)
		path, bak = profPaths(etc)
		rawA = mustRead(t, path)
		if ch, err := setConfig(etc, me, setEndpoints("b.example:47800")); err != nil || !ch.changed {
			t.Fatalf("A → B: %+v %v", ch, err)
		}
		rawB = mustRead(t, path)
		if !bytes.Equal(mustRead(t, bak), rawA) || bytes.Equal(rawA, rawB) {
			t.Fatal("前提: config=B / bak=A")
		}
		return
	}
	const all = profBase + " " + profBakBase
	toC := setEndpoints("c.example:47800")

	// レビューの再現手順: 設定のファイル (今はプロファイル) への置き換えが失敗する。以前は、先に bak を B で上書きしてから失敗し、A が失われた
	t.Run("プロファイルの置き換えに失敗 (bak あり)", func(t *testing.T) {
		etc, path, bak, rawA, rawB := setup(t)
		lockFile(t, path)
		snap := dirSnap(t, etc)
		_, err := setConfig(etc, me, toC)
		if err == nil || !strings.Contains(err.Error(), "何も変えていない") || !strings.Contains(err.Error(), "書けない") {
			t.Fatalf("エラーが違う: %v", err)
		}
		if got := dirSnap(t, etc); got != snap { // 中身・inode・更新時刻・一時ファイルの有無まで同じ
			t.Fatalf("何か変えた:\n前\n%s\n後\n%s", snap, got)
		}
		if !bytes.Equal(mustRead(t, path), rawB) || !bytes.Equal(mustRead(t, bak), rawA) {
			t.Fatal("config=B / bak=A が崩れた")
		}
		// 失敗の原因が無くなれば、同じ書き換えは通り、bak は直前の内容 (B) になる
		unlockFile(t, path)
		if ch, err := setConfig(etc, me, toC); err != nil || !ch.changed {
			t.Fatalf("やり直し: %+v %v", ch, err)
		}
		if !bytes.Equal(mustRead(t, bak), rawB) {
			t.Fatal("成功した書き換えの bak が直前の内容でない")
		}
	})

	t.Run("プロファイルの置き換えに失敗 (bak なし)", func(t *testing.T) {
		etc, _ := confFixture(t, config.RoleInitiator)
		path, _ := profPaths(etc)
		lockFile(t, path)
		snap := dirSnap(t, etc)
		_, err := setConfig(etc, me, toC)
		if err == nil || !strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("エラーが違う: %v", err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("何か変えた (bak を作った・一時ファイルを残した):\n前\n%s\n後\n%s", snap, got)
		}
	})

	t.Run("一時ファイルを作れない", func(t *testing.T) {
		etc, _, _, _, _ := setup(t)
		snap := dirSnap(t, etc)
		pdir := filepath.Join(etc, config.ProfilesDir) // 一時ファイルは、プロファイルと同じディレクトリに作る
		os.Chmod(pdir, 0o500)
		_, err := setConfig(etc, me, toC)
		os.Chmod(pdir, 0o700)
		if err == nil || !strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("エラーが違う: %v", err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("何か変えた:\n前\n%s\n後\n%s", snap, got)
		}
	})

	// bak を置けない: 書き換えごと取りやめる (プロファイルは元の内容に戻る)。「何も変えていない」とは言わない
	t.Run("bak の置き換えに失敗", func(t *testing.T) {
		etc, path, bak, rawA, rawB := setup(t)
		lockFile(t, bak)
		bakSnap := dirSnapOne(t, bak)
		_, err := setConfig(etc, me, toC)
		if err == nil || !strings.Contains(err.Error(), "残せない") || !strings.Contains(err.Error(), "元の内容に戻した") ||
			!strings.Contains(err.Error(), profBakBase+" は変えていない") || strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("エラーが違う: %v", err)
		}
		if !bytes.Equal(mustRead(t, path), rawB) {
			t.Fatal("プロファイルが元の内容に戻っていない")
		}
		if got := dirSnapOne(t, bak); got != bakSnap || !bytes.Equal(mustRead(t, bak), rawA) {
			t.Fatal("bak に触れた")
		}
		if got := profNames(t, etc); got != all || names(t, etc) != etcNames {
			t.Fatalf("一時ファイルが残った: %s", got)
		}
		if st, _ := os.Lstat(path); st.Mode().Perm() != 0o600 {
			t.Fatalf("戻したプロファイルの権限: %v", st.Mode())
		}
		if _, err := config.LoadActive(etc); err != nil {
			t.Fatalf("戻したあとの読み込み: %v", err)
		}
	})

	t.Run("書いたあとの検査に失敗 (bak あり)", func(t *testing.T) {
		etc, path, bak, rawA, rawB := setup(t)
		bakSnap := dirSnapOne(t, bak)
		setConfAfterWrite = func(p string) { os.WriteFile(p, []byte("{broken"), 0o600) }
		_, err := setConfig(etc, me, toC)
		setConfAfterWrite = nil
		if err == nil || !strings.Contains(err.Error(), "元の内容に戻した") || strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("エラーが違う: %v", err)
		}
		if !bytes.Equal(mustRead(t, path), rawB) || !bytes.Equal(mustRead(t, bak), rawA) || dirSnapOne(t, bak) != bakSnap {
			t.Fatal("config=B / bak=A (触れていない) が崩れた")
		}
		if got := profNames(t, etc); got != all || names(t, etc) != etcNames {
			t.Fatalf("一時ファイルが残った: %s", got)
		}
	})

	// 元の内容に戻すこともできない: 「戻した」とも「変えていない」とも言わず、元の内容がある場所を伝える。bak は前のまま
	for what, breakIt := range map[string]func(t *testing.T, path, bak string){
		"bak を置けず、戻せない": func(t *testing.T, path, bak string) { lockFile(t, path); lockFile(t, bak) },
		"検査に通らず、戻せない": func(t *testing.T, path, bak string) {
			os.WriteFile(path, []byte("{broken"), 0o600)
			lockFile(t, path)
		},
	} {
		t.Run(what, func(t *testing.T) {
			etc, path, bak, rawA, rawB := setup(t)
			bakSnap := dirSnapOne(t, bak)
			setConfAfterWrite = func(string) { breakIt(t, path, bak) }
			_, err := setConfig(etc, me, toC)
			setConfAfterWrite = nil
			if err == nil || !strings.Contains(err.Error(), "元の内容に戻せない") || !strings.Contains(err.Error(), profBakBase+" は変えていない") ||
				strings.Contains(err.Error(), "何も変えていない") || strings.Contains(err.Error(), "元の内容に戻した") {
				t.Fatalf("エラーが違う: %v", err)
			}
			if bytes.Equal(mustRead(t, path), rawB) {
				t.Fatal("前提: プロファイルは元の内容に戻っていない")
			}
			unlockFile(t, bak)
			if !bytes.Equal(mustRead(t, bak), rawA) || dirSnapOne(t, bak) != bakSnap {
				t.Fatal("bak に触れた")
			}
			// エラー文が指す場所に、元の内容 (B) が 600 で残っている
			var kept string
			for _, n := range strings.Fields(profNames(t, etc)) {
				if strings.HasPrefix(n, profBakBase+".") {
					kept = filepath.Join(etc, config.ProfilesDir, n)
				}
			}
			if kept == "" || !strings.Contains(err.Error(), kept) {
				t.Fatalf("元の内容の場所がエラー文に無い: %v (中身: %s)", err, profNames(t, etc))
			}
			if st, _ := os.Lstat(kept); !bytes.Equal(mustRead(t, kept), rawB) || st.Mode().Perm() != 0o600 {
				t.Fatalf("残したファイルが、600 の元の内容でない: %v", st.Mode())
			}
		})
	}
}

// 実物のバイナリで: プロファイルの置き換えに失敗したら、終了コード 1 で「何も変えていない」と出し、実際に何も変えていない
// (bak は直前の成功した書き換えのまま)。
func TestSetConfCommandFailedWrite(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	path, bak := profPaths(etc)
	rawA := mustRead(t, path)
	if out, rc := run(t, "set-endpoints", "-etc", etc, "b.example:47800"); rc != 0 {
		t.Fatalf("A → B: rc=%d\n%s", rc, out)
	}
	lockFile(t, path)
	snap := dirSnap(t, etc)
	out, rc := run(t, "set-endpoints", "-etc", etc, "c.example:47800")
	if rc != 1 || !strings.Contains(out, "何も変えていない") || strings.Contains(out, "設定を書き換えた") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
	if got := dirSnap(t, etc); got != snap {
		t.Fatalf("何か変えた:\n前\n%s\n後\n%s", snap, got)
	}
	if !bytes.Equal(mustRead(t, bak), rawA) {
		t.Fatal("失敗した書き換えが bak を上書きした")
	}
}

// maxEndpointList は、set-endpoints が受ける最大の一覧: maxEndpoints 件で、どの要素も maxEndpointLen 文字。
func maxEndpointList(t *testing.T) string {
	t.Helper()
	var eps []string
	for i := 0; i < maxEndpoints; i++ {
		l := strings.Repeat(string(rune('a'+i)), 63)
		e := strings.Join([]string{l, l, l, l[:61]}, ".") + ":65535" // 63*3 + 61 + 3 = 253 文字の名前
		if len(e) != maxEndpointLen {
			t.Fatalf("要素の長さ %d (期待 %d)", len(e), maxEndpointLen)
		}
		eps = append(eps, e)
	}
	return strings.Join(eps, ",")
}

// 接続先の一覧の上限 (SR-2): 件数は maxEndpoints まで、1 件は maxEndpointLen 文字まで。上限ちょうどは受け、超えたら断る。
func TestEndpointListLimits(t *testing.T) {
	list := func(n int) string {
		var eps []string
		for i := 0; i < n; i++ {
			eps = append(eps, fmt.Sprintf("h%05d:1", i))
		}
		return strings.Join(eps, ",")
	}
	if got, err := parseEndpointList(list(maxEndpoints)); err != nil || len(got) != maxEndpoints {
		t.Fatalf("上限ちょうど (%d 件) を断った: %v", maxEndpoints, err)
	}
	max := maxEndpointList(t)
	if len(max) != maxEndpoints*maxEndpointLen+maxEndpoints-1 {
		t.Fatalf("最大の一覧の長さ: %d", len(max))
	}
	if got, err := parseEndpointList(max); err != nil || len(got) != maxEndpoints {
		t.Fatalf("最大の一覧 (%d 件 × %d 文字) を断った: %v", maxEndpoints, maxEndpointLen, err)
	}
	// 超過。エラー文は短い (長い入力をそのまま出さない)
	for what, c := range map[string]struct{ in, word string }{
		"1 件多い":          {list(maxEndpoints + 1), "多すぎる"},
		"最大の一覧に 1 件足す":   {max + ",z.example:1", "多すぎる"},
		"レビューの再現 (7 万件)": {list(70000), "多すぎる"},
		"1 件が長すぎる":       {strings.Repeat("a", maxEndpointLen-1) + ":1", "長すぎる"},
		"1 件が 60 万文字":    {strings.Repeat("a.", 300000) + "example:1", "長すぎる"},
	} {
		got, err := parseEndpointList(c.in)
		if err == nil || !strings.Contains(err.Error(), c.word) {
			t.Errorf("%s: 受理した、またはエラーが違う: %d 件 %v", what, len(got), err)
		} else if len(err.Error()) > 200 {
			t.Errorf("%s: エラー文が長い (%d バイト)", what, len(err.Error()))
		}
	}
}

// 実物のバイナリで: 上限を超える一覧は、他の形の誤りと同じく終了コード 2 で、何も変えない。最大の一覧は書き換えられ、
// その設定で serve が出す公開用の状態ファイルは、読み手の上限 (1 MiB) に遠く及ばない (SR-2)。
func TestSetEndpointsLimitAndPublicSize(t *testing.T) {
	etc, base := confFixture(t, config.RoleInitiator)
	snap := dirSnap(t, etc)
	var many []string
	for i := 0; i < 5000; i++ {
		many = append(many, fmt.Sprintf("h%05d:1", i))
	}
	for what, v := range map[string]string{
		"1 件多い":  strings.Join(many[:maxEndpoints+1], ","),
		"5000 件": strings.Join(many, ","),
		"1 件が長い": strings.Repeat("a", 300) + ":1",
	} {
		if out, rc := run(t, "set-endpoints", "-etc", etc, "--", v); rc != 2 || !strings.Contains(out, "何も変えていない") || len(out) > 400 {
			t.Fatalf("%s: rc=%d\n%.600s", what, rc, out)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 何か変えた", what)
		}
	}
	max := maxEndpointList(t)
	if out, rc := run(t, "set-endpoints", "-etc", etc, "--", max); rc != 0 || !strings.Contains(out, "設定を書き換えた") {
		t.Fatalf("最大の一覧: rc=%d\n%s", rc, out)
	}
	varDir := mkdir(t, filepath.Join(base, "var"), 0o700)
	if out, rc := run(t, "vserve", "-etc", etc, "-var", varDir, "-check"); rc != 0 {
		t.Fatalf("最大の一覧の設定を vserve -check が通さない: rc=%d\n%s", rc, out)
	}
	l, err := config.LoadActive(etc)
	if err != nil || strings.Join(l.Endpoints, ",") != max {
		t.Fatalf("読み込み: %v", err)
	}
	// 公開用の内容: 設定のほかの項目も、取りうる最も長い値にする
	age := int64(1<<63 - 1)
	big := ^uint64(0)
	d := statusDoc{
		Version: version, Src: strings.Repeat("f", 16), PID: 1<<31 - 1, Role: config.RoleInitiator, State: stateCleanupFailed,
		UpdatedAt: "2026-01-01T00:00:00.123456789+14:00", IntervalSec: 5, Established: true, Peer: "255.255.255.255:65535",
		SessionAgeSec: &age, HandshakesOK: big, WakeCount: big,
		DataPlane: &dataPlaneDoc{State: dpError, WriteState: dpError, ReadErrorCount: big, WriteErrorCount: big, ReattachCount: big, ReattachFailCount: big},
	}
	path := filepath.Join(mkdir(t, filepath.Join(base, "pub"), 0o755), pubStatusName)
	if err := writePublicStatus(path, publicStatus(&d, &l.File)); err != nil {
		t.Fatalf("最大の一覧の公開用の状態ファイルを書けない: %v", err)
	}
	size := len(mustRead(t, path))
	const appMax = 1 << 20 // アプリの読み取りの上限 (app/Sources/Core/PublicStatus.swift の statusMaxBytes)
	t.Logf("最大の一覧 (%d 件 × %d 文字 = 引数 %d バイト) の公開用の状態ファイル: %d バイト (書き手の上限 %d、読み手の上限 %d の 1/%d)",
		maxEndpoints, maxEndpointLen, len(max), size, pubStatusMaxBytes, appMax, appMax/size)
	if size >= 6<<10 || size*10 > pubStatusMaxBytes || pubStatusMaxBytes*16 > appMax {
		t.Fatalf("大きさの見積もりが崩れた: %d バイト (書き手の上限 %d、読み手の上限 %d)", size, pubStatusMaxBytes, appMax)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// もともと serve が読み込めない設定 (鍵が欠けている) は、書き換えない: 何も変えず、bak も作らない。
func TestSetConfigBrokenBefore(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	if err := os.Remove(filepath.Join(etc, config.PrivateKeyName)); err != nil {
		t.Fatal(err)
	}
	snap := dirSnap(t, etc)
	_, err := setConfig(etc, me, setEndpoints("new.example:47800"))
	if err == nil || !strings.Contains(err.Error(), "何も変えていない") || !strings.Contains(err.Error(), config.PrivateKeyName) {
		t.Fatalf("鍵が欠けた設定を書き換えた: %v", err)
	}
	if got := dirSnap(t, etc); got != snap {
		t.Fatalf("何か変えた:\n前\n%s\n後\n%s", snap, got)
	}
	// プロファイルが壊れている・知らない項目がある・うしろに余分な内容がある
	path, _ := profPaths(etc)
	for _, body := range []string{"{broken", `{"role":"initiator","unknown_item":1}`, `{"role":"initiator"} {}`} {
		os.WriteFile(path, []byte(body), 0o600)
		snap = dirSnap(t, etc)
		if _, err := setConfig(etc, me, setEndpoints("new.example:47800")); err == nil || !strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("%q を書き換えた: %v", body, err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%q: 何か変えた", body)
		}
	}
}

// 実物のバイナリで: 引数の検査 (終了コード 2)・役割違い (1)・書き換え (0) と、出力の「反映は再起動後」。
// 失敗した場合は、設定ディレクトリが何も変わっていない。書き換えたあとの設定を vserve -check が通す。
func TestSetConfCommand(t *testing.T) {
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	for _, role := range []string{config.RoleInitiator, config.RoleResponder} {
		etc, base := confFixture(t, role)
		varDir := mkdir(t, filepath.Join(base, "var"), 0o700)
		cmd, other, good := "set-endpoints", "set-listen", "new.example:47800,192.0.2.9:47801"
		otherGood := "47801"
		bad := []string{"", ",", "new.example", "new.example:0", "new.example:65536", " new.example:1", "new.example:1 ", "new.example:1,", "a.example:1,a.example:1",
			"[::1]:1", "new_x.example:1", "new.example:1\n", "1.2.3:1"}
		if role == config.RoleResponder {
			cmd, other, good, otherGood = other, cmd, otherGood, good
			bad = []string{"", "0", "65536", "047801", "+47801", " 47801", "47801 ", "47801\n", ":47801", "47801,47802", "abc", "1.5"}
		}
		snap := dirSnap(t, etc)
		unchanged := func(what string) {
			t.Helper()
			if got := dirSnap(t, etc); got != snap {
				t.Fatalf("%s %s: 何か変えた:\n前\n%s\n後\n%s", role, what, snap, got)
			}
		}
		for _, b := range bad {
			if out, rc := run(t, cmd, "-etc", etc, "--", b); rc != 2 || !strings.Contains(out, "何も変えていない") {
				t.Fatalf("%s %s %q: rc=%d\n%s", role, cmd, b, rc, out)
			}
			unchanged(fmt.Sprintf("%s %q", cmd, b))
		}
		for _, args := range [][]string{
			{cmd, "-etc", etc},                 // 値が無い
			{cmd, "-etc", etc, good, "extra"},  // 余分な引数
			{cmd, "-etc", etc, good, good},     // 値が 2 つ
			{cmd, good},                        // -etc が無い
			{cmd, "-etc", etc, "-x", good},     // 知らないフラグ
			{cmd, "-etc", etc, "--", good, ""}, // 余分な空の引数
		} {
			if out, rc := run(t, args...); rc != 2 {
				t.Fatalf("%s %v: rc=%d\n%s", role, args, rc, out)
			}
			unchanged(strings.Join(args, " "))
		}
		// 役割が合わないコマンド: 値が正しくても、何も変えずに失敗する
		if out, rc := run(t, other, "-etc", etc, otherGood); rc != 1 || !strings.Contains(out, "役割") || !strings.Contains(out, "何も変えていない") {
			t.Fatalf("%s に %s: rc=%d\n%s", role, other, rc, out)
		}
		unchanged(other)
		// 設定ディレクトリが管理下の条件を満たさない
		os.Chmod(etc, 0o755)
		out, rc := run(t, cmd, "-etc", etc, good)
		os.Chmod(etc, 0o700)
		if rc != 1 || !strings.Contains(out, "何も変えていない") {
			t.Fatalf("%s 755 の設定ディレクトリ: rc=%d\n%s", role, rc, out)
		}
		unchanged("755 の設定ディレクトリ")

		// 書き換え
		before, _ := run(t, "check", "-etc", etc)
		out, rc = run(t, cmd, "-etc", etc, good)
		if rc != 0 || !strings.Contains(out, "設定を書き換えた") || !strings.Contains(out, "反映は再起動後") || !strings.Contains(out, "自動では再起動しない") ||
			!strings.Contains(out, filepath.Join(etc, config.ProfilesDir, profBakBase)) || !strings.Contains(out, "有効なプロファイル default") {
			t.Fatalf("%s %s: rc=%d\n%s", role, cmd, rc, out)
		}
		after, rc := run(t, "check", "-etc", etc)
		wantLine := "endpoints=" + good
		if role == config.RoleResponder {
			wantLine = "listen=:" + good
		}
		if rc != 0 || !strings.Contains(after, wantLine+"\n") || !strings.Contains(after, "check=ok") {
			t.Fatalf("%s 書き換えたあとの check: rc=%d\n%s", role, rc, after)
		}
		// check の出力で変わったのは、その 1 行だけ (鍵・相手・インターフェース・時間は同じ)
		diff := 0
		bl, al := strings.Split(before, "\n"), strings.Split(after, "\n")
		if len(bl) != len(al) {
			t.Fatalf("check の行数が変わった:\n%s\n---\n%s", before, after)
		}
		for i := range bl {
			if bl[i] != al[i] {
				diff++
				if al[i] != wantLine {
					t.Fatalf("%s: 別の項目が変わった: %q → %q", role, bl[i], al[i])
				}
			}
		}
		if diff != 1 {
			t.Fatalf("%s: 変わった行が %d 行", role, diff)
		}
		for _, n := range []string{profBase, profBakBase} {
			if st, err := os.Lstat(filepath.Join(etc, config.ProfilesDir, n)); err != nil || st.Mode().Perm() != 0o600 || !st.Mode().IsRegular() {
				t.Fatalf("%s %s が 600 の通常ファイルでない: %v", role, n, err)
			}
		}
		if out, rc := run(t, "vserve", "-etc", etc, "-var", varDir, "-check"); rc != 0 || !strings.Contains(out, "check=ok role="+role) {
			t.Fatalf("%s 書き換えたあとの vserve -check: rc=%d\n%s", role, rc, out)
		}
		// 同じ値をもう一度: 何も変えない
		snap = dirSnap(t, etc)
		if out, rc := run(t, cmd, "-etc", etc, good); rc != 0 || !strings.Contains(out, "何も変えていない") {
			t.Fatalf("%s 同じ値: rc=%d\n%s", role, rc, out)
		}
		unchanged("同じ値")
		// 出力に鍵の値が現れない
		for _, n := range []string{config.PrivateKeyName, config.PSKName} { // psk.key の値 = プロファイルの psk の値
			if strings.Contains(out+after+before, secret(t, filepath.Join(etc, n))) {
				t.Fatalf("出力に %s の値が現れた", n)
			}
		}
	}
}

// set-listen が差し替えるのはポートだけ: 束縛するアドレスを書いてある設定では、アドレスの部分を保つ。
func TestSetListenKeepsHost(t *testing.T) {
	etc, _ := confFixture(t, config.RoleResponder)
	path, bak := profPaths(etc)
	raw0 := bytes.Replace(mustRead(t, path), []byte(`"listen": ":47800"`), []byte(`"listen": "127.0.0.1:5000"`), 1)
	if !bytes.Contains(raw0, []byte(`"listen": "127.0.0.1:5000"`)) || bytes.Contains(raw0, []byte("endpoints")) {
		t.Fatalf("前提: responder のプロファイルは listen を持ち、endpoints の項目を持たない:\n%s", raw0)
	}
	if err := os.WriteFile(path, raw0, 0o600); err != nil {
		t.Fatal(err)
	}
	defer func() {
		// 変わったのは listen の行だけ (空の endpoints が null に変わる、などが無い)
		want := bytes.Replace(raw0, []byte(`"listen": "127.0.0.1:5000"`), []byte(`"listen": "127.0.0.1:6000"`), 1)
		if got := mustRead(t, path); !bytes.Equal(got, want) {
			t.Errorf("listen のほかが変わった:\n%s\n期待:\n%s", got, want)
		}
		if got := mustRead(t, bak); !bytes.Equal(got, raw0) {
			t.Errorf("bak が書き換える前の内容でない:\n%s", got)
		}
	}()
	if out, rc := run(t, "set-listen", "-etc", etc, "6000"); rc != 0 || !strings.Contains(out, "前: 127.0.0.1:5000") || !strings.Contains(out, "後: 127.0.0.1:6000") {
		t.Fatalf("rc=%d\n%s", rc, out)
	}
	if l, err := config.LoadActive(etc); err != nil || l.Listen != "127.0.0.1:6000" {
		t.Fatalf("listen: %v", err)
	}
}
