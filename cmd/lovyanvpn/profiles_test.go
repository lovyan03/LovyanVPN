package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"lovyanvpn/internal/config"
)

// legacyFixture は、移行前の形 (config.json と鍵のファイル。中身は全部 600) の設定ディレクトリを作る。
// feth の名前・待ち受け・時間・MTU は、既定と違う値にしておく (移したあとも同じ値で読まれることを見るため)。
func legacyFixture(t *testing.T, role string) (etc, base string) {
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
	if err := os.WriteFile(filepath.Join(i, config.PSKName), mustRead(t, filepath.Join(r, config.PSKName)), 0o600); err != nil {
		t.Fatal(err)
	}
	do("setpeer", "-dir", r, "-pub", strings.TrimSpace(do("pubkey", "-dir", i)))
	do("setpeer", "-dir", i, "-pub", strings.TrimSpace(do("pubkey", "-dir", r)), "-endpoint", "192.0.2.7:47800", "-endpoint", "old.example:47800")
	do("tune", "-dir", r, "-listen", "127.0.0.1:47855", "-rekey", "77", "-mtu", "1380", "-host-cidr", "10.98.7.1/24")
	do("tune", "-dir", i, "-keepalive", "3", "-dead", "9", "-host-cidr", "10.98.7.2/24")
	for _, d := range []string{r, i} {
		p := filepath.Join(d, config.ConfigName)
		b := bytes.Replace(mustRead(t, p), []byte(`"feth1100"`), []byte(`"feth11100"`), 1)
		b = bytes.Replace(b, []byte(`"feth1200"`), []byte(`"feth11200"`), 1)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		os.Chmod(filepath.Join(d, config.PublicKeyName), 0o600)
	}
	if role == config.RoleResponder {
		return r, base
	}
	return i, base
}

// profileJSON は、add-profile に渡す内容を作る。相手の公開鍵と事前共有鍵は、その場で作った試験用の値。
func profileJSON(t *testing.T, role string, edit func(m map[string]any)) []byte {
	t.Helper()
	key := func(seed byte) string { return config.EncodeKey(bytes.Repeat([]byte{seed}, 32)) }
	m := map[string]any{"role": role, "peer_public_key": key(0x41), "psk": key(0x42), "host_cidr": "10.99.2.2/24"}
	if role == config.RoleInitiator {
		m["endpoints"] = []string{"192.0.2.9:47800", "peer.example:47800"}
	} else {
		m["listen"] = ":47801"
	}
	if edit != nil {
		edit(m)
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func readActive(t *testing.T, etc string) string {
	t.Helper()
	return string(mustRead(t, filepath.Join(etc, config.ActiveName)))
}

// 名前の規則: 英小文字・数字・ハイフンで 1〜32 文字、先頭は英小文字か数字。パスの要素として安全なものだけ。
func TestProfileName(t *testing.T) {
	for _, n := range []string{"a", "0", "default", "office-2", "a-", "a--b", "9lives", strings.Repeat("a", 32)} {
		if err := config.CheckProfileName(n); err != nil {
			t.Errorf("%q を断った: %v", n, err)
		}
	}
	for _, n := range []string{"", "-a", "A", "Office", "a b", " a", "a ", "a_b", "a.b", ".", "..", "../a", "a/b", "/a", "a\x00", "a\n", "a.json", "日本", "ａ",
		strings.Repeat("a", 33), strings.Repeat("a", 5000), "a\\b", "a:b", "~a", "$a", "a*"} {
		err := config.CheckProfileName(n)
		if err == nil {
			t.Errorf("%q を受理した", n)
		} else if len(err.Error()) > 300 {
			t.Errorf("%q: エラー文が長い (%d バイト)", n[:8], len(err.Error()))
		}
	}
	// 規則に合う名前のファイルは、必ず profiles/ の直下
	if got := config.ProfilePath("/x/etc", "office-2"); got != "/x/etc/profiles/office-2.json" {
		t.Fatalf("場所: %s", got)
	}
}

// 設定ディレクトリの中身の検査: 600 の通常ファイルと、profiles という名前の 700 のディレクトリ (中身は 600 の通常ファイル) だけ。
func TestCheckEtcFiles(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	pdir := filepath.Join(etc, config.ProfilesDir)
	if err := checkEtcFiles(etc, me); err != nil {
		t.Fatalf("プロファイル方式の設定ディレクトリを通さない: %v", err)
	}
	if err := checkManagedFiles(etc, me); err == nil { // 以前の検査 (ディレクトリを 1 つも許さない) は、そのまま
		t.Fatal("checkManagedFiles が profiles/ を通した")
	}
	bad := func(what, word string, mk, undo func()) {
		t.Helper()
		mk()
		err := checkEtcFiles(etc, me)
		undo()
		if err == nil || !strings.Contains(err.Error(), word) {
			t.Errorf("%s: 通した、またはエラーが違う: %v", what, err)
		}
		if err := checkEtcFiles(etc, me); err != nil {
			t.Fatalf("%s: 元に戻したのに通らない: %v", what, err)
		}
	}
	prof := config.ProfilePath(etc, config.DefaultProfile)
	bad("profiles が 750", "広すぎる", func() { os.Chmod(pdir, 0o750) }, func() { os.Chmod(pdir, 0o700) })
	bad("profiles が 755", "広すぎる", func() { os.Chmod(pdir, 0o755) }, func() { os.Chmod(pdir, 0o700) })
	bad("プロファイルが 640", "広すぎる", func() { os.Chmod(prof, 0o640) }, func() { os.Chmod(prof, 0o600) })
	bad("プロファイルが 700 (実行できる)", "広すぎる", func() { os.Chmod(prof, 0o700) }, func() { os.Chmod(prof, 0o600) })
	bad("profiles の下にディレクトリ", "通常ファイルでない", func() { os.Mkdir(filepath.Join(pdir, "sub"), 0o700) }, func() { os.Remove(filepath.Join(pdir, "sub")) })
	bad("profiles の下に symlink", "通常ファイルでない", func() { os.Symlink(prof, filepath.Join(pdir, "link.json")) }, func() { os.Remove(filepath.Join(pdir, "link.json")) })
	bad("別の名前のディレクトリ", "通常ファイルでない", func() { os.Mkdir(filepath.Join(etc, "other"), 0o700) }, func() { os.Remove(filepath.Join(etc, "other")) })
	bad("active が symlink", "通常ファイルでない", func() {
		os.Rename(filepath.Join(etc, config.ActiveName), filepath.Join(etc, "active.keep"))
		os.Symlink(filepath.Join(etc, "active.keep"), filepath.Join(etc, config.ActiveName))
	}, func() {
		os.Remove(filepath.Join(etc, config.ActiveName))
		os.Rename(filepath.Join(etc, "active.keep"), filepath.Join(etc, config.ActiveName))
	})
	// profiles が symlink (先は条件を満たす別のディレクトリ)
	outside := mkdir(t, filepath.Join(filepath.Dir(etc), "outside"), 0o700)
	bad("profiles が symlink", "実物のディレクトリでない", func() {
		os.Rename(pdir, pdir+".keep")
		os.Symlink(outside, pdir)
	}, func() {
		os.Remove(pdir)
		os.Rename(pdir+".keep", pdir)
	})
	bad("profiles に、読み取りを許す ACL", "ACL", func() { addACL(t, pdir, "everyone allow list,search") }, func() { clearACL(t, pdir) })
	bad("プロファイルに、読み取りを許す ACL", "ACL", func() { addACL(t, prof, "everyone allow read") }, func() { clearACL(t, prof) })
	if err := checkEtcFiles(etc, me+1); err == nil || !strings.Contains(err.Error(), "管理者") {
		t.Fatalf("所有者が管理者でないものを通した: %v", err)
	}
	// pathcheck の etc= は、同じ検査
	if known, err := pathCheck("etc", etc, me); !known || err != nil {
		t.Fatalf("pathcheck etc=: %v %v", known, err)
	}
	os.Chmod(pdir, 0o750)
	_, err := pathCheck("etc", etc, me)
	os.Chmod(pdir, 0o700)
	if err == nil {
		t.Fatal("pathcheck etc= が 750 の profiles を通した")
	}
	if known, err := pathCheck("etc", filepath.Join(etc, "none"), me); !known || err != nil {
		t.Fatalf("pathcheck etc= (無い場所): %v %v", known, err)
	}
}

// 移行: 移す前とあとで、読み込まれる設定が同じ。鍵のファイルには触れず、config.json は config.json.migrated として残る。
func TestMigrateProfiles(t *testing.T) {
	me := uint32(os.Geteuid())
	old := syscall.Umask(0) // umask によらず 600 / 700
	defer syscall.Umask(old)
	for _, role := range []string{config.RoleResponder, config.RoleInitiator} {
		etc, _ := legacyFixture(t, role)
		before, err := config.Load(etc, config.LoadOpt{})
		if err != nil {
			t.Fatal(err)
		}
		rawConf := mustRead(t, filepath.Join(etc, config.ConfigName))
		keys := map[string]string{}
		for _, n := range []string{config.PrivateKeyName, config.PublicKeyName, config.PSKName} {
			keys[n] = dirSnapOne(t, filepath.Join(etc, n))
		}
		// 移す前: serve の読み込みは、移行前の形であることを理由に断る
		if _, err := config.LoadActive(etc); !errors.Is(err, config.ErrLegacy) {
			t.Fatalf("%s: 移行前の形の読み込み: %v", role, err)
		}
		var out bytes.Buffer
		if err := migrateProfiles(etc, me, &out); err != nil || !strings.Contains(out.String(), "プロファイル方式へ移した") {
			t.Fatalf("%s: 移行: %v\n%s", role, err, out.String())
		}
		after, err := config.LoadActive(etc)
		if err != nil {
			t.Fatalf("%s: 移したあとの読み込み: %v", role, err)
		}
		if !config.Equivalent(before, after) || after.Profile != config.DefaultProfile {
			t.Fatalf("%s: 移す前とあとで設定が違う:\n前 %+v\n後 %+v", role, before.File, after.File)
		}
		// 個々の値 (Equivalent 自体の見落としに備えて、要点を直接比べる)
		if after.HostIf != "feth11100" || after.CarrierIf != "feth11200" || after.HostCIDR != before.HostCIDR || after.MTU != before.MTU ||
			after.Listen != before.Listen || !reflect.DeepEqual(after.Endpoints, before.Endpoints) ||
			after.KeepaliveSec != before.KeepaliveSec || after.RekeySec != before.RekeySec || after.DeadSec != before.DeadSec ||
			!bytes.Equal(after.PSK, before.PSK) || !bytes.Equal(after.PeerStatic, before.PeerStatic) || !bytes.Equal(after.Static.Private, before.Static.Private) {
			t.Fatalf("%s: 値が違う:\n前 %+v\n後 %+v", role, before.File, after.File)
		}
		if !reflect.DeepEqual(before.Tunnel(), after.Tunnel()) {
			t.Fatalf("%s: トンネルの設定が違う", role)
		}
		if role == config.RoleResponder && (after.RekeySec != 77 || after.MTU != 1380 || after.Listen != "127.0.0.1:47855") {
			t.Fatalf("前提: 既定と違う値で試している: %+v", after.File)
		}
		if got := names(t, etc); got != etcNames || profNames(t, etc) != profBase {
			t.Fatalf("%s: 移したあとの中身: %s / %s", role, got, profNames(t, etc))
		}
		if !bytes.Equal(mustRead(t, filepath.Join(etc, config.MigratedName)), rawConf) || readActive(t, etc) != "default\n" {
			t.Fatalf("%s: config.json.migrated か active の中身が違う", role)
		}
		for n, snap := range keys {
			if got := dirSnapOne(t, filepath.Join(etc, n)); got != snap {
				t.Fatalf("%s: %s に触れた", role, n)
			}
		}
		for _, p := range []string{config.ActiveName, config.MachineName, config.MigratedName, filepath.Join(config.ProfilesDir, profBase)} {
			if st, err := os.Lstat(filepath.Join(etc, p)); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
				t.Fatalf("%s: %s が 600 の通常ファイルでない: %v", role, p, err)
			}
		}
		if st, err := os.Lstat(filepath.Join(etc, config.ProfilesDir)); err != nil || !st.IsDir() || st.Mode().Perm() != 0o700 {
			t.Fatalf("%s: profiles が 700 のディレクトリでない: %v", role, err)
		}
		if err := checkConfDir(etc, me); err != nil {
			t.Fatalf("%s: 移したあとの設定ディレクトリが serve の検査を通らない: %v", role, err)
		}
		if strings.Contains(out.String(), secret(t, filepath.Join(etc, config.PSKName))) {
			t.Fatalf("%s: 出力に事前共有鍵の値が現れた", role)
		}
		// もう一度: 何も変えない
		snap := dirSnap(t, etc)
		out.Reset()
		if err := migrateProfiles(etc, me, &out); err != nil || !strings.Contains(out.String(), "既にプロファイル方式") {
			t.Fatalf("%s: 2 回目: %v\n%s", role, err, out.String())
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 2 回目が何か変えた", role)
		}
	}
}

// 移行に失敗したら、移行前の形に戻る (中身が同じ・余計なものが残らない・移行前の読み込みが通る)。
func TestMigrateRollback(t *testing.T) {
	me := uint32(os.Geteuid())
	defer func() { migrateVerifyHook = nil }()
	content := func(t *testing.T, etc string) string { // 名前と中身 (inode と時刻は、名前を変えて戻すので比べない)
		var lines []string
		filepath.Walk(etc, func(p string, st os.FileInfo, err error) error {
			if err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(p)
			lines = append(lines, fmt.Sprintf("%s %v %x", strings.TrimPrefix(p, etc), st.Mode(), b))
			return nil
		})
		return strings.Join(lines, "\n")
	}
	t.Run("移したあとの検査に通らない → 戻す", func(t *testing.T) {
		etc, _ := legacyFixture(t, config.RoleResponder)
		before := content(t, etc)
		l0, _ := config.Load(etc, config.LoadOpt{})
		called := 0
		migrateVerifyHook = func() error {
			called++
			// この時点では、プロファイル方式の形がそろっている
			if l, err := config.LoadActive(etc); err != nil || !config.Equivalent(l0, l) {
				t.Errorf("検査の時点で、移した設定が読めない: %v", err)
			}
			// 確かめは、config.json の名前を変える前に行う (確かめていない設定を「移行が済んだ」と記録しない)
			if _, err := os.Lstat(filepath.Join(etc, config.ConfigName)); err != nil {
				t.Errorf("検査の時点で config.json が、もう元の名前でない: %v", err)
			}
			if _, err := os.Lstat(filepath.Join(etc, config.MigratedName)); !os.IsNotExist(err) {
				t.Errorf("検査の時点で config.json.migrated が、もう在る")
			}
			return errors.New("試験: 検査に通らない")
		}
		var out bytes.Buffer
		err := migrateProfiles(etc, me, &out)
		migrateVerifyHook = nil
		if called != 1 || err == nil || !strings.Contains(err.Error(), "移行前の形に戻した") || !strings.Contains(err.Error(), "試験: 検査に通らない") {
			t.Fatalf("called=%d err=%v", called, err)
		}
		if got := content(t, etc); got != before {
			t.Fatalf("移行前の形に戻っていない:\n前\n%s\n後\n%s", before, got)
		}
		if l, err := config.Load(etc, config.LoadOpt{}); err != nil || !config.Equivalent(l0, l) {
			t.Fatalf("戻したあとの読み込み: %v", err)
		}
		if _, err := config.LoadActive(etc); !errors.Is(err, config.ErrLegacy) {
			t.Fatalf("戻したあとは、移行前の形として断るはず: %v", err)
		}
		// 原因が無くなれば、同じ移行は通る
		if err := migrateProfiles(etc, me, &out); err != nil {
			t.Fatalf("やり直し: %v", err)
		}
	})
	t.Run("移す前の設定が検査を通らない → 何も変えない", func(t *testing.T) {
		for what, breakIt := range map[string]func(etc string){
			"秘密鍵が壊れている":     func(etc string) { os.WriteFile(filepath.Join(etc, config.PrivateKeyName), []byte("broken\n"), 0o600) },
			"事前共有鍵が無い":      func(etc string) { os.Remove(filepath.Join(etc, config.PSKName)) },
			"config が壊れている": func(etc string) { os.WriteFile(filepath.Join(etc, config.ConfigName), []byte("{broken"), 0o600) },
			"鍵のファイルが 644":   func(etc string) { os.Chmod(filepath.Join(etc, config.PSKName), 0o644) },
			"前の移行の記録がある":    func(etc string) { os.WriteFile(filepath.Join(etc, config.MigratedName), []byte("{}"), 0o600) },
			"profiles に別のもの": func(etc string) {
				os.Mkdir(filepath.Join(etc, config.ProfilesDir), 0o700)
				os.WriteFile(filepath.Join(etc, config.ProfilesDir, "other.json"), []byte("{}"), 0o600)
			},
		} {
			etc, _ := legacyFixture(t, config.RoleInitiator)
			breakIt(etc)
			snap := dirSnap(t, etc)
			var out bytes.Buffer
			if err := migrateProfiles(etc, me, &out); err == nil {
				t.Fatalf("%s: 移した", what)
			}
			if got := dirSnap(t, etc); got != snap {
				t.Fatalf("%s: 何か変えた:\n前\n%s\n後\n%s", what, snap, got)
			}
		}
	})
	t.Run("途中で止まった移行の残り (active の手前) → 作り直す", func(t *testing.T) {
		etc, _ := legacyFixture(t, config.RoleInitiator)
		l0, _ := config.Load(etc, config.LoadOpt{})
		os.Mkdir(filepath.Join(etc, config.ProfilesDir), 0o700)
		os.WriteFile(filepath.Join(etc, config.MachineName), []byte(`{"host_if":"x1","carrier_if":"x2"}`), 0o600)
		os.WriteFile(config.ProfilePath(etc, config.DefaultProfile), []byte("{half"), 0o600)
		var out bytes.Buffer
		if err := migrateProfiles(etc, me, &out); err != nil {
			t.Fatalf("作り直し: %v", err)
		}
		if l, err := config.LoadActive(etc); err != nil || !config.Equivalent(l0, l) {
			t.Fatalf("作り直したあとの読み込み: %v", err)
		}
	})
	t.Run("名前の変更の手前で止まった移行 → 続きだけ / 食い違えば止まる", func(t *testing.T) {
		etc, _ := legacyFixture(t, config.RoleInitiator)
		rawConf := mustRead(t, filepath.Join(etc, config.ConfigName))
		var out bytes.Buffer
		if err := migrateProfiles(etc, me, &out); err != nil {
			t.Fatal(err)
		}
		os.Rename(filepath.Join(etc, config.MigratedName), filepath.Join(etc, config.ConfigName))
		// 両方ある形でも、serve は active の指すプロファイルを読む (config.json は見ない)
		if l, err := config.LoadActive(etc); err != nil || l.Profile != config.DefaultProfile {
			t.Fatalf("両方ある形の読み込み: %v", err)
		}
		prof := dirSnapOne(t, config.ProfilePath(etc, config.DefaultProfile))
		out.Reset()
		if err := migrateProfiles(etc, me, &out); err != nil || !strings.Contains(out.String(), "続きを行った") {
			t.Fatalf("続き: %v\n%s", err, out.String())
		}
		if got := names(t, etc); got != etcNames || dirSnapOne(t, config.ProfilePath(etc, config.DefaultProfile)) != prof {
			t.Fatalf("続きのあとの中身: %s", got)
		}
		// 食い違う config.json が戻ってきた形: 移さずに止まる (どちらが今の設定かを、黙って決めない)
		os.Remove(filepath.Join(etc, config.MigratedName))
		os.WriteFile(filepath.Join(etc, config.ConfigName), bytes.Replace(rawConf, []byte("old.example"), []byte("other.example"), 1), 0o600)
		snap := dirSnap(t, etc)
		if err := migrateProfiles(etc, me, &out); err == nil || !strings.Contains(err.Error(), "同じ設定でない") {
			t.Fatalf("食い違う設定を移した: %v", err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatal("食い違う場合に何か変えた")
		}
	})
	t.Run("設定ディレクトリが検査を通らない → 何も変えない", func(t *testing.T) {
		etc, _ := legacyFixture(t, config.RoleResponder)
		os.Chmod(etc, 0o750)
		var out bytes.Buffer
		err := migrateProfiles(etc, me, &out)
		os.Chmod(etc, 0o700)
		if err == nil || !strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("750 の設定ディレクトリ: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(etc, config.ConfigName)); err != nil {
			t.Fatal("config.json が無くなった")
		}
	})
}

// serve の読み込み: active が無い・指す先が無い・内容が正しくない場合は、理由を返す。別のプロファイルへは倒れない。
func TestLoadActiveErrors(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	// 使えるプロファイルがもう 1 つ在っても、そちらへは倒れない
	if err := addProfile(etc, me, "spare", profileJSON(t, config.RoleInitiator, nil)); err != nil {
		t.Fatal(err)
	}
	apath, ppath := filepath.Join(etc, config.ActiveName), config.ProfilePath(etc, config.DefaultProfile)
	rawA, rawP := mustRead(t, apath), mustRead(t, ppath)
	restore := func() {
		os.WriteFile(apath, rawA, 0o600)
		os.WriteFile(ppath, rawP, 0o600)
		os.Chmod(ppath, 0o600)
	}
	sub := func(old, new string) func() {
		return func() { os.WriteFile(ppath, bytes.Replace(rawP, []byte(old), []byte(new), 1), 0o600) }
	}
	for what, c := range map[string]struct {
		breakIt func()
		word    string
	}{
		"active が無い":          {func() { os.Remove(apath) }, "active が無い"},
		"active が空":           {func() { os.WriteFile(apath, nil, 0o600) }, "規則に合わない"},
		"active が改行だけ":        {func() { os.WriteFile(apath, []byte("\n"), 0o600) }, "規則に合わない"},
		"active に余分な空白":       {func() { os.WriteFile(apath, []byte(" default\n"), 0o600) }, "規則に合わない"},
		"active に 2 行":        {func() { os.WriteFile(apath, []byte("default\nspare\n"), 0o600) }, "規則に合わない"},
		"active がパス":          {func() { os.WriteFile(apath, []byte("../profiles/default\n"), 0o600) }, "規則に合わない"},
		"active が大きい":         {func() { os.WriteFile(apath, bytes.Repeat([]byte("a"), 4096), 0o600) }, "正しくない"},
		"active の指す先が無い":      {func() { os.WriteFile(apath, []byte("gone\n"), 0o600) }, "プロファイル gone が無い"},
		"プロファイルが無い":           {func() { os.Remove(ppath) }, "プロファイル default が無い"},
		"プロファイルが壊れた JSON":     {func() { os.WriteFile(ppath, []byte("{broken"), 0o600) }, "形式が正しくない"},
		"プロファイルに知らない項目":       {sub(`"role"`, `"unknown_item": 1, "role"`), "形式が正しくない"},
		"プロファイルが 644":         {func() { os.Chmod(ppath, 0o644) }, "広すぎる"},
		"役割が正しくない":            {sub(`"initiator"`, `"hub"`), "role は"},
		"事前共有鍵が無い":            {func() { os.WriteFile(ppath, dropLine(rawP, `"psk"`), 0o600) }, "psk"},
		"事前共有鍵の形":             {func() { os.WriteFile(ppath, replaceLine(rawP, `"psk"`, `  "psk": "AAAA",`), 0o600) }, "psk"},
		"相手の公開鍵が無い":           {func() { os.WriteFile(ppath, dropLine(rawP, `"peer_public_key"`), 0o600) }, "peer_public_key"},
		"接続先が無い":              {sub(`"192.0.2.7:47800",`, ``), ""}, // 1 件残るので通る (下で別に扱う)
		"接続先の形":               {sub(`"192.0.2.7:47800"`, `"192.0.2.7"`), "endpoints"},
		"アドレスの形":              {sub(`"10.99.1.2/24"`, `"10.99.1.2"`), "host_cidr"},
		"MTU が範囲外":            {sub(`"mtu": 1400`, `"mtu": 9000`), "mtu"},
		"machine.json が無い":    {func() { os.Rename(filepath.Join(etc, config.MachineName), filepath.Join(etc, "m.keep")) }, config.MachineName},
		"秘密鍵が無い":              {func() { os.Rename(filepath.Join(etc, config.PrivateKeyName), filepath.Join(etc, "k.keep")) }, config.PrivateKeyName},
		"active がディレクトリ (形式)": {func() { os.Remove(apath); os.Mkdir(apath, 0o700) }, "正しくない"},
	} {
		restore()
		c.breakIt()
		l, err := config.LoadActive(etc)
		os.Rename(filepath.Join(etc, "m.keep"), filepath.Join(etc, config.MachineName))
		os.Rename(filepath.Join(etc, "k.keep"), filepath.Join(etc, config.PrivateKeyName))
		if st, serr := os.Lstat(apath); serr == nil && st.IsDir() {
			os.Remove(apath)
		}
		if c.word == "" {
			if err != nil || l.Profile != config.DefaultProfile {
				t.Errorf("%s: 通るはず: %v", what, err)
			}
			continue
		}
		if err == nil {
			t.Errorf("%s: 読み込みが通った (プロファイル %s)", what, l.Profile)
			continue
		}
		if !strings.Contains(err.Error(), c.word) {
			t.Errorf("%s: 理由に %q が無い: %v", what, c.word, err)
		}
		if strings.Contains(err.Error(), secret(t, filepath.Join(etc, config.PSKName))) {
			t.Errorf("%s: エラー文に事前共有鍵の値が現れた", what)
		}
	}
	restore()
	if l, err := config.LoadActive(etc); err != nil || l.Profile != config.DefaultProfile {
		t.Fatalf("元に戻したあとの読み込み: %v", err)
	}
}

func dropLine(raw []byte, key string) []byte { return replaceLine(raw, key, "") }

// replaceLine は、key を含む行を line に置き換える (line が空なら行ごと消す)。
func replaceLine(raw []byte, key, line string) []byte {
	var out []string
	for _, l := range strings.Split(string(raw), "\n") {
		if strings.Contains(l, key) {
			if line != "" {
				out = append(out, line)
			}
			continue
		}
		out = append(out, l)
	}
	return []byte(strings.Join(out, "\n"))
}

// 実物のバイナリ (仮想版 vserve) で: active の各異常で、理由を記録して終わる (トンネルを立ち上げない・公開用の状態ファイルを
// 書かない)。-check でも同じ理由が出る。有効なプロファイルの値と名前が、公開用の状態ファイルに出る。
func TestServeActiveErrors(t *testing.T) {
	etc, base := legacyFixture(t, config.RoleInitiator)
	varDir, pubDir := mkdir(t, filepath.Join(base, "var"), 0o700), mkdir(t, filepath.Join(base, "pub"), 0o755)
	args := []string{"vserve", "-etc", etc, "-var", varDir, "-pub", pubDir, "-status-interval", "100ms"}
	logPath := filepath.Join(varDir, serveLogName)
	// stopped は、理由つきで終わることを確かめる: 終了コード 2、記録に「始めない: 設定を読めない」と理由、状態 JSON と
	// 公開用の状態ファイルは書かない (トンネルを立ち上げていない)
	stopped := func(what, word string) {
		t.Helper()
		os.Remove(logPath)
		out, rc := run(t, args...)
		log := string(mustRead(t, logPath))
		if rc != 2 || !strings.Contains(log, "始めない: 設定を読めない") || !strings.Contains(log, word) || !strings.Contains(log, "vserve 開始") {
			t.Fatalf("%s: rc=%d\n%s\n記録:\n%s", what, rc, out, log)
		}
		if strings.Contains(log, "tunnel up") || strings.Contains(log, "プロファイル: ") {
			t.Fatalf("%s: 立ち上げようとした:\n%s", what, log)
		}
		for _, p := range []string{filepath.Join(varDir, statusName), filepath.Join(pubDir, pubStatusName)} {
			if _, err := os.Lstat(p); !os.IsNotExist(err) {
				t.Fatalf("%s: %s を書いた", what, p)
			}
		}
		if out, rc := run(t, append(args, "-check")...); rc != 2 || !strings.Contains(out, "check=ng") || !strings.Contains(out, word) {
			t.Fatalf("%s: -check: rc=%d\n%s", what, rc, out)
		}
	}
	stopped("移行前の形 (config.json だけ)", "移行前の形")
	if out, rc := run(t, "migrate-profiles", "-etc", etc); rc != 0 {
		t.Fatalf("移行: rc=%d\n%s", rc, out)
	}
	apath, ppath := filepath.Join(etc, config.ActiveName), config.ProfilePath(etc, config.DefaultProfile)
	rawP := mustRead(t, ppath)
	// 使えるプロファイルをもう 1 つ足しておく (active が壊れていても、そちらへ倒れないこと)
	port := freeUDPPort(t)
	two := profileJSON(t, config.RoleInitiator, func(m map[string]any) { m["endpoints"] = []string{fmt.Sprintf("127.0.0.1:%d", port)} })
	if err := addProfile(etc, uint32(os.Geteuid()), "two", two); err != nil {
		t.Fatal(err)
	}
	os.Remove(apath)
	stopped("active が無い", "active が無い")
	os.WriteFile(apath, []byte("gone\n"), 0o600)
	stopped("active の指す先が無い", "プロファイル gone が無い")
	os.WriteFile(apath, []byte("../two\n"), 0o600)
	stopped("active の中身が名前の規則に合わない", "規則に合わない")
	os.WriteFile(apath, []byte("default\n"), 0o600)
	os.WriteFile(ppath, []byte("{broken"), 0o600)
	stopped("有効なプロファイルが壊れている", "形式が正しくない")
	os.WriteFile(ppath, bytes.Replace(rawP, []byte(`"mtu": 1400`), []byte(`"mtu": 9000`), 1), 0o600)
	stopped("有効なプロファイルの値が検査を通らない", "mtu")
	os.WriteFile(ppath, rawP, 0o600)
	os.Chmod(ppath, 0o640)
	out, rc := run(t, args...) // 権限は、場所の検査 (記録のファイルを開く前) で止まる
	os.Chmod(ppath, 0o600)
	if rc != 2 || !strings.Contains(out, "始めない") || !strings.Contains(out, "広すぎる") {
		t.Fatalf("640 のプロファイル: rc=%d\n%s", rc, out)
	}

	// --- 有効なプロファイル (two) で動かす: 公開用の状態ファイルに、そのプロファイルの名前と値が出る
	if out, rc := run(t, "switch", "-etc", etc, "two"); rc != 0 {
		t.Fatalf("switch: rc=%d\n%s", rc, out)
	}
	if out, rc := run(t, append(args, "-check")...); rc != 0 || !strings.Contains(out, "check=ok role=initiator profile=two") {
		t.Fatalf("-check: rc=%d\n%s", rc, out)
	}
	os.Remove(logPath)
	s := start(t, args...)
	pubPath := filepath.Join(pubDir, pubStatusName)
	pub := func() (d publicStatusDoc) {
		b, err := os.ReadFile(pubPath)
		if err == nil {
			json.Unmarshal(b, &d)
		}
		return d
	}
	waitUntil(t, "公開用の状態ファイル", 10*time.Second, func() bool { return pub().State == stateRunning }, s)
	d := pub()
	if d.Profile != "two" || !reflect.DeepEqual(d.Profiles, []string{"default", "two"}) || d.Listen != "" || !reflect.DeepEqual(d.Endpoints, []string{fmt.Sprintf("127.0.0.1:%d", port)}) || d.Role != config.RoleInitiator {
		t.Fatalf("公開用の状態ファイルの、プロファイルの項目: %+v", d)
	}
	raw := mustRead(t, pubPath)
	for _, word := range []string{"psk", "peer_public_key", "host_cidr", "10.99.", "feth", config.EncodeKey(bytes.Repeat([]byte{0x42}, 32)), config.EncodeKey(bytes.Repeat([]byte{0x41}, 32)),
		secret(t, filepath.Join(etc, config.PSKName)), secret(t, filepath.Join(etc, config.PrivateKeyName))} {
		if bytes.Contains(raw, []byte(word)) {
			t.Fatalf("公開用の状態ファイルに %q が現れた:\n%s", word, raw)
		}
	}
	var main statusDoc
	if err := json.Unmarshal(mustRead(t, filepath.Join(varDir, statusName)), &main); err != nil || main.Profile != "two" || main.Overlay != "10.99.2.2/24" {
		t.Fatalf("主の状態 JSON: %v %+v", err, main)
	}
	if log := string(mustRead(t, logPath)); !strings.Contains(log, "プロファイル: two (role=initiator)") {
		t.Fatalf("記録に、使うプロファイルが無い:\n%s", log)
	}
	// 動いている間の追加・名前の変更・切り替え: profiles (在るものの一覧) は次の書き込みで変わる。profile と listen は、
	// 起動時に読んだもののまま (起動し直すまで変わらない)
	if out, rc := run(t, "rename-profile", "-etc", etc, "default", "home"); rc != 0 {
		t.Fatalf("rename-profile: rc=%d\n%s", rc, out)
	}
	if out, rc := run(t, "switch", "-etc", etc, "home"); rc != 0 {
		t.Fatalf("switch: rc=%d\n%s", rc, out)
	}
	waitUntil(t, "profiles の更新", 10*time.Second, func() bool { return reflect.DeepEqual(pub().Profiles, []string{"home", "two"}) }, s)
	if d := pub(); d.Profile != "two" || !reflect.DeepEqual(d.Endpoints, []string{fmt.Sprintf("127.0.0.1:%d", port)}) || d.State != stateRunning {
		t.Fatalf("動いている間に、使っているプロファイルの項目が変わった: %+v", d)
	}
	s.cmd.Process.Signal(syscall.SIGTERM)
	if err := s.cmd.Wait(); err != nil {
		t.Fatalf("停止: %v", err)
	}
	if d := pub(); d.State != stateStopped || d.Profile != "two" {
		t.Fatalf("停止後の公開用の状態ファイル: %+v", d)
	}
	// 起動し直すと、切り替えたプロファイル (home = もとの default) で動く
	s2 := start(t, args...)
	waitUntil(t, "起動し直し", 10*time.Second, func() bool { d := pub(); return d.State == stateRunning && d.Profile == "home" }, s2)
	if d := pub(); !reflect.DeepEqual(d.Endpoints, []string{"192.0.2.7:47800", "old.example:47800"}) || !reflect.DeepEqual(d.Profiles, []string{"home", "two"}) {
		t.Fatalf("起動し直したあとの公開用の状態ファイル: %+v", d)
	}
	s2.cmd.Process.Signal(syscall.SIGTERM)
	s2.cmd.Wait()
}

// switch の原子性: 無い・検査を通らないプロファイルへは切り替わらない (何も変えない)。書いたあとの検査に通らなければ戻す。
func TestSwitchProfile(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	defer func() { profileAfterWrite = nil }()
	if err := addProfile(etc, me, "office", profileJSON(t, config.RoleInitiator, nil)); err != nil {
		t.Fatal(err)
	}
	// 検査を通らないプロファイル (手で置いたもの)
	for name, body := range map[string]string{
		"broken": "{broken", "nopsk": `{"role":"initiator","peer_public_key":"x","host_cidr":"10.0.0.1/24"}`,
		"badmtu": strings.Replace(string(profileJSON(t, config.RoleResponder, nil)), `"role"`, `"mtu":9000,"role"`, 1),
		"noeps":  string(profileJSON(t, config.RoleInitiator, func(m map[string]any) { delete(m, "endpoints") })),
	} {
		if err := os.WriteFile(config.ProfilePath(etc, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(config.ProfilePath(etc, "wide"), profileJSON(t, config.RoleResponder, nil), 0o600)
	snap := dirSnap(t, etc)
	refuse := func(what, name, word string, usage bool) {
		t.Helper()
		same, err := switchProfile(etc, me, name)
		if err == nil || same || !strings.Contains(err.Error(), word) || !strings.Contains(err.Error(), "何も変えていない") || errors.Is(err, errUsage) != usage {
			t.Fatalf("%s: same=%v err=%v", what, same, err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 何か変えた:\n前\n%s\n後\n%s", what, snap, got)
		}
	}
	refuse("無い名前", "nope", "プロファイル nope が無い", false)
	refuse("壊れた JSON", "broken", "形式が正しくない", false)
	refuse("事前共有鍵が無い", "nopsk", "psk", false)
	refuse("値が検査を通らない", "badmtu", "mtu", false)
	refuse("接続先が無い initiator", "noeps", "endpoints", false)
	for _, n := range []string{"", "Office", "../office", "office.json", "a/b", strings.Repeat("a", 33)} {
		refuse("名前の形 "+n, n, "規則に合わない", true)
	}
	lock, _ := lockConfDir(etc)
	refuse("別の書き換えが動いている", "office", "既に動いている", false)
	lock.Close()
	os.Chmod(etc, 0o750)
	_, err := switchProfile(etc, me, "office")
	os.Chmod(etc, 0o700)
	if err == nil || !strings.Contains(err.Error(), "何も変えていない") || dirSnap(t, etc) != snap {
		t.Fatalf("750 の設定ディレクトリ: %v", err)
	}
	// 既に有効: 何も書かない
	if same, err := switchProfile(etc, me, "default"); err != nil || !same || dirSnap(t, etc) != snap {
		t.Fatalf("既に有効: same=%v err=%v", same, err)
	}
	// 書いたあとの検査に通らない → active を元に戻す
	for what, breakIt := range map[string]func(p string){
		"active が別の名前になった": func(p string) { os.WriteFile(p, []byte("default\n"), 0o600) },
		"active が壊れた":      func(p string) { os.WriteFile(p, []byte("???\n"), 0o600) },
		"active の権限が広い":    func(p string) { os.Chmod(p, 0o644) },
		"切り替え先が壊れた":        func(p string) { os.WriteFile(config.ProfilePath(etc, "office"), []byte("{"), 0o600) },
	} {
		officeRaw := mustRead(t, config.ProfilePath(etc, "office"))
		called := 0
		profileAfterWrite = func(p string) {
			called++
			if readActive(t, etc) != "office\n" {
				t.Errorf("%s: 検査の時点で active が office でない", what)
			}
			breakIt(p)
		}
		_, err := switchProfile(etc, me, "office")
		profileAfterWrite = nil
		os.WriteFile(config.ProfilePath(etc, "office"), officeRaw, 0o600)
		if called != 1 || err == nil || !strings.Contains(err.Error(), "元に戻した") {
			t.Fatalf("%s: called=%d err=%v", what, called, err)
		}
		if st, _ := os.Lstat(filepath.Join(etc, config.ActiveName)); readActive(t, etc) != "default\n" || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s: active が元に戻っていない: %q %v", what, readActive(t, etc), st.Mode())
		}
		if l, err := config.LoadActive(etc); err != nil || l.Profile != "default" {
			t.Fatalf("%s: 戻したあとの読み込み: %v", what, err)
		}
		if got := names(t, etc); got != etcNames {
			t.Fatalf("%s: 一時ファイルが残った: %s", what, got)
		}
	}
	// 切り替え: active だけが変わる (プロファイルと鍵には触れない)
	profSnap := dirSnap(t, filepath.Join(etc, config.ProfilesDir))
	if same, err := switchProfile(etc, me, "office"); err != nil || same {
		t.Fatalf("切り替え: same=%v err=%v", same, err)
	}
	if st, _ := os.Lstat(filepath.Join(etc, config.ActiveName)); readActive(t, etc) != "office\n" || st.Mode().Perm() != 0o600 || !st.Mode().IsRegular() {
		t.Fatalf("active: %q %v", readActive(t, etc), st.Mode())
	}
	if got := dirSnap(t, filepath.Join(etc, config.ProfilesDir)); got != profSnap || names(t, etc) != etcNames {
		t.Fatal("切り替えが、プロファイルに触れた・一時ファイルを残した")
	}
	if l, err := config.LoadActive(etc); err != nil || l.Profile != "office" || l.Role != config.RoleInitiator || !reflect.DeepEqual(l.Endpoints, []string{"192.0.2.9:47800", "peer.example:47800"}) {
		t.Fatalf("切り替えたあとの読み込み: %v", err)
	}
	// active が壊れている・無い状態からも、検査を通るプロファイルへは切り替えられる (復旧の手段)
	for _, body := range []string{"???\n", ""} {
		if body == "" {
			os.Remove(filepath.Join(etc, config.ActiveName))
		} else {
			os.WriteFile(filepath.Join(etc, config.ActiveName), []byte(body), 0o600)
		}
		if same, err := switchProfile(etc, me, "default"); err != nil || same || readActive(t, etc) != "default\n" {
			t.Fatalf("壊れた active (%q) からの切り替え: same=%v err=%v", body, same, err)
		}
	}
	// 実物のバイナリ: 終了コード 0 = 切り替えた / 3 = 既に有効 / 2 = 名前の形 / 1 = それ以外
	for _, c := range []struct {
		name string
		rc   int
		word string
	}{{"office", 0, "切り替えた"}, {"office", rcSwitchSame, "既に有効"}, {"nope", 1, "何も変えていない"}, {"broken", 1, "検査を通らない"}, {"../x", 2, "規則に合わない"}} {
		if out, rc := run(t, "switch", "-etc", etc, "--", c.name); rc != c.rc || !strings.Contains(out, c.word) {
			t.Fatalf("switch %s: rc=%d (期待 %d)\n%s", c.name, rc, c.rc, out)
		}
	}
	if readActive(t, etc) != "office\n" {
		t.Fatalf("断った切り替えが active を変えた: %q", readActive(t, etc))
	}
	for _, args := range [][]string{{"switch", "-etc", etc}, {"switch", "-etc", etc, "a", "b"}, {"switch", "office"}} {
		if out, rc := run(t, args...); rc != 2 {
			t.Fatalf("%v: rc=%d\n%s", args, rc, out)
		}
	}
}

// add-profile: 厳密に検査し、失敗したら何も書かない。同じ名前が在れば失敗する。
func TestAddProfile(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	defer func() { profileAfterWrite = nil }()
	old := syscall.Umask(0)
	defer syscall.Umask(old)
	ownPub := strings.TrimSpace(string(mustRead(t, filepath.Join(etc, config.PublicKeyName))))
	key := config.EncodeKey(bytes.Repeat([]byte{0x41}, 32))
	var eps17 []string
	for i := 0; i < maxEndpoints+1; i++ {
		eps17 = append(eps17, fmt.Sprintf("h%d.example:1", i))
	}
	snap := dirSnap(t, etc)
	set := func(k string, v any) func(m map[string]any) { return func(m map[string]any) { m[k] = v } }
	del := func(k string) func(m map[string]any) { return func(m map[string]any) { delete(m, k) } }
	ini, res := config.RoleInitiator, config.RoleResponder
	for what, c := range map[string]struct {
		raw   []byte
		word  string
		usage bool // 入力の形の誤り (終了コード 2)
	}{
		"空の入力":               {nil, "形式が正しくない", true},
		"JSON でない":           {[]byte("{broken"), "形式が正しくない", true},
		"配列":                 {[]byte("[]"), "形式が正しくない", true},
		"知らない項目":             {profileJSON(t, ini, set("name", "x")), "形式が正しくない", true},
		"鍵のファイル名の項目":         {profileJSON(t, ini, set("psk_file", "/etc/passwd")), "形式が正しくない", true},
		"インターフェースの項目":        {profileJSON(t, ini, set("host_if", "en0")), "形式が正しくない", true},
		"うしろに余分な内容":          {append(profileJSON(t, ini, nil), []byte(" {}")...), "余分な内容", true},
		"大きすぎる":              {append(profileJSON(t, ini, nil), bytes.Repeat([]byte(" "), addProfileMaxInput)...), "大きすぎる", true},
		"型が違う":               {profileJSON(t, ini, set("endpoints", "a.example:1")), "形式が正しくない", true},
		"役割が無い":              {profileJSON(t, ini, del("role")), "role は", true},
		"役割が正しくない":           {profileJSON(t, ini, set("role", "hub")), "role は", true},
		"initiator に待ち受け":    {profileJSON(t, ini, set("listen", ":47800")), "待ち受け (listen) を持たない", true},
		"initiator に接続先なし":   {profileJSON(t, ini, del("endpoints")), "接続先 (endpoints) が 1 つ以上要る", true},
		"initiator の接続先が空":   {profileJSON(t, ini, set("endpoints", []string{})), "接続先 (endpoints) が 1 つ以上要る", true},
		"responder に待ち受けなし":  {profileJSON(t, res, del("listen")), "待ち受け (listen) が要る", true},
		"responder に接続先":     {profileJSON(t, res, set("endpoints", []string{"a.example:1"})), "接続先 (endpoints) を持たない", true},
		"待ち受けにポートだけ":         {profileJSON(t, res, set("listen", "47801")), "listen", true},
		"待ち受けのポートが 0":        {profileJSON(t, res, set("listen", ":0")), "listen", true},
		"待ち受けに名前":            {profileJSON(t, res, set("listen", "localhost:47801")), "listen", true},
		"待ち受けに IPv6":         {profileJSON(t, res, set("listen", "[::]:47801")), "listen", true},
		"待ち受けに空白":            {profileJSON(t, res, set("listen", ":47801 ")), "listen", true},
		"相手の公開鍵が無い":          {profileJSON(t, ini, del("peer_public_key")), "peer_public_key が無い", true},
		"相手の公開鍵が base64 でない": {profileJSON(t, ini, set("peer_public_key", "!!!")), "peer_public_key", true},
		"相手の公開鍵が短い":          {profileJSON(t, ini, set("peer_public_key", "AAAA")), "peer_public_key", true},
		"相手の公開鍵に改行":          {profileJSON(t, ini, set("peer_public_key", key+"\n")), "peer_public_key", true},
		"相手の公開鍵が自機のもの":       {profileJSON(t, ini, set("peer_public_key", ownPub)), "自機の公開鍵と同じ", false},
		"事前共有鍵が無い":           {profileJSON(t, ini, del("psk")), "psk が無い", true},
		"事前共有鍵が空":            {profileJSON(t, ini, set("psk", "")), "psk が無い", true},
		"事前共有鍵が短い":           {profileJSON(t, ini, set("psk", "AAAA")), "psk", true},
		"事前共有鍵が長い":           {profileJSON(t, ini, set("psk", config.EncodeKey(bytes.Repeat([]byte{1}, 33)))), "psk", true},
		"事前共有鍵に空白":           {profileJSON(t, ini, set("psk", " "+key)), "psk", true},
		"接続先の形":              {profileJSON(t, ini, set("endpoints", []string{"a_b.example:1"})), "接続先", true},
		"接続先にポートなし":          {profileJSON(t, ini, set("endpoints", []string{"a.example"})), "接続先", true},
		"接続先が IPv6":          {profileJSON(t, ini, set("endpoints", []string{"[::1]:1"})), "IPv6", true},
		"接続先の重複":             {profileJSON(t, ini, set("endpoints", []string{"a.example:1", "A.EXAMPLE:1"})), "重複", true},
		"接続先が上限超え":           {profileJSON(t, ini, set("endpoints", eps17)), "多すぎる", true},
		"接続先が長すぎる":           {profileJSON(t, ini, set("endpoints", []string{strings.Repeat("a", 300) + ":1"})), "長すぎる", true},
		"アドレスが無い":            {profileJSON(t, ini, del("host_cidr")), "host_cidr", true},
		"アドレスに長さなし":          {profileJSON(t, ini, set("host_cidr", "10.99.2.2")), "host_cidr", true},
		"アドレスが IPv6":         {profileJSON(t, ini, set("host_cidr", "fd00::1/64")), "host_cidr", true},
		"アドレスの長さが 32":        {profileJSON(t, ini, set("host_cidr", "10.99.2.2/32")), "host_cidr", true},
		"アドレスの長さが 0":         {profileJSON(t, ini, set("host_cidr", "10.99.2.2/0")), "host_cidr", true},
		"アドレスに先頭の 0":         {profileJSON(t, ini, set("host_cidr", "010.99.2.2/24")), "host_cidr", true},
		"アドレスに空白":            {profileJSON(t, ini, set("host_cidr", "10.99.2.2/24 ")), "host_cidr", true},
		"MTU が範囲外":           {profileJSON(t, ini, set("mtu", 9000)), "mtu", true},
		"MTU が負":             {profileJSON(t, ini, set("mtu", -1)), "mtu", true},
		"時間が範囲外":             {profileJSON(t, ini, set("rekey_sec", 5)), "rekey_sec", true},
		"時間が大きすぎる":           {profileJSON(t, ini, set("keepalive_sec", 100000)), "keepalive_sec", true},
	} {
		err := addProfile(etc, me, "office", c.raw)
		if err == nil || !strings.Contains(err.Error(), c.word) || !strings.Contains(err.Error(), "何も変えていない") {
			t.Errorf("%s: 受理した、またはエラーが違う: %v", what, err)
			os.Remove(config.ProfilePath(etc, "office"))
			continue
		}
		if errors.Is(err, errUsage) != c.usage {
			t.Errorf("%s: 終了コードの種類が違う (usage=%v): %v", what, errors.Is(err, errUsage), err)
		}
		if len(err.Error()) > 400 || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), config.EncodeKey(bytes.Repeat([]byte{0x42}, 32))) {
			t.Errorf("%s: エラー文が長い、または鍵の値を含む: %.200s", what, err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 何か変えた:\n前\n%s\n後\n%s", what, snap, got)
		}
	}
	good := profileJSON(t, ini, nil)
	for _, n := range []string{"", "Office", "-a", "a_b", "a.b", "../x", "a/b", "default.json", strings.Repeat("a", 33)} {
		if err := addProfile(etc, me, n, good); err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), "規則に合わない") || dirSnap(t, etc) != snap {
			t.Fatalf("名前 %q: %v", n, err)
		}
	}
	if err := addProfile(etc, me, "default", good); err == nil || !strings.Contains(err.Error(), "既にある") || errors.Is(err, errUsage) || dirSnap(t, etc) != snap {
		t.Fatalf("同じ名前: %v", err)
	}
	// 設定ディレクトリが検査を通らない・別の書き換えが動いている
	os.Chmod(etc, 0o750)
	err := addProfile(etc, me, "office", good)
	os.Chmod(etc, 0o700)
	if err == nil || !strings.Contains(err.Error(), "広すぎる") || dirSnap(t, etc) != snap {
		t.Fatalf("750 の設定ディレクトリ: %v", err)
	}
	lock, _ := lockConfDir(etc)
	if err := addProfile(etc, me, "office", good); !errors.Is(err, errSetConfBusy) || dirSnap(t, etc) != snap {
		t.Fatalf("別の書き換えが動いている: %v", err)
	}
	lock.Close()
	// 置いたあとの検査に通らない → 取り除く
	profileAfterWrite = func(p string) { os.Chmod(p, 0o644) }
	err = addProfile(etc, me, "office", good)
	profileAfterWrite = nil
	if err == nil || !strings.Contains(err.Error(), "取り除いた") || names(t, etc) != etcNames || profNames(t, etc) != profBase {
		t.Fatalf("置いたあとの検査: %v (%s)", err, profNames(t, etc))
	}

	// --- 正常系: 別のプロファイルを足せる。有効なプロファイルは変わらない
	if err := addProfile(etc, me, "office", good); err != nil {
		t.Fatalf("足せない: %v", err)
	}
	path := config.ProfilePath(etc, "office")
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatalf("足したプロファイルが、600 の通常ファイル (名前は 1 つ) でない: %v", err)
	}
	if readActive(t, etc) != "default\n" || names(t, etc) != etcNames || profNames(t, etc) != profBase+" office.json" {
		t.Fatalf("足したあとの中身: %s / %s", names(t, etc), profNames(t, etc))
	}
	l, err := config.LoadProfile(etc, "office")
	if err != nil || l.Role != ini || !reflect.DeepEqual(l.Endpoints, []string{"192.0.2.9:47800", "peer.example:47800"}) || l.HostCIDR != "10.99.2.2/24" ||
		l.MTU != 1400 || l.KeepaliveSec != 25 || l.RekeySec != 120 || l.DeadSec != 5 || // 省いた時間と MTU は既定値
		!bytes.Equal(l.PSK, bytes.Repeat([]byte{0x42}, 32)) || !bytes.Equal(l.PeerStatic, bytes.Repeat([]byte{0x41}, 32)) {
		t.Fatalf("足したプロファイルの読み込み: %v", err)
	}
	def, _ := config.LoadProfile(etc, "default")
	if l.HostIf != def.HostIf || l.CarrierIf != def.CarrierIf || !bytes.Equal(l.Static.Private, def.Static.Private) {
		t.Fatal("インターフェースと自機の鍵は、全プロファイルで共通のはず")
	}
	if err := checkConfDir(etc, me); err != nil {
		t.Fatalf("足したあとの設定ディレクトリが serve の検査を通らない: %v", err)
	}
	// 同じ名前でもう一度: 置き換えない
	psnap := dirSnapOne(t, path)
	if err := addProfile(etc, me, "office", profileJSON(t, res, nil)); err == nil || !strings.Contains(err.Error(), "既にある") || dirSnapOne(t, path) != psnap {
		t.Fatalf("同じ名前を置き換えた: %v", err)
	}
	// 時間と MTU を書いたもの・待ち受けにアドレスを書いたもの
	tuned := profileJSON(t, res, func(m map[string]any) {
		m["listen"], m["mtu"], m["keepalive_sec"], m["rekey_sec"], m["dead_sec"] = "127.0.0.1:47802", 1280, 10, 60, 7
	})
	if err := addProfile(etc, me, "lab-2", tuned); err != nil {
		t.Fatal(err)
	}
	if l, err := config.LoadProfile(etc, "lab-2"); err != nil || l.Listen != "127.0.0.1:47802" || l.MTU != 1280 || l.KeepaliveSec != 10 || l.RekeySec != 60 || l.DeadSec != 7 {
		t.Fatalf("時間と MTU: %v", err)
	}
	// 件数の上限
	for i := 0; ; i++ {
		ns, _ := config.ProfileNames(etc)
		if len(ns) >= config.MaxProfiles {
			break
		}
		if err := addProfile(etc, me, fmt.Sprintf("n%d", i), good); err != nil {
			t.Fatal(err)
		}
	}
	snap = dirSnap(t, etc)
	if err := addProfile(etc, me, "onemore", good); err == nil || !strings.Contains(err.Error(), "多すぎる") || dirSnap(t, etc) != snap {
		t.Fatalf("上限を超えて足した: %v", err)
	}
	// 上限いっぱいの名前の一覧 (最も長い名前) でも、公開用の状態ファイルは書き手の上限に遠く及ばない
	var longNames []string
	for i := 0; i < config.MaxProfiles; i++ {
		longNames = append(longNames, strings.Repeat(string(rune('a'+i%26)), 32))
	}
	b, _ := json.MarshalIndent(publicStatusDoc{Profile: longNames[0], Profiles: longNames}, "", "  ")
	if len(b) > 2<<10 {
		t.Fatalf("名前の一覧の大きさの見積もりが崩れた: %d バイト", len(b))
	}

	// --- 実物のバイナリ: 内容は標準入力から。終了コード 0 / 2 (形の誤り) / 1 (それ以外)
	etc2, _ := confFixture(t, config.RoleInitiator)
	add := func(name string, in []byte) (string, int) {
		cmd := exec.Command(toolBin(t), "add-profile", "-etc", etc2, "--", name)
		cmd.Stdin = bytes.NewReader(in)
		out, err := cmd.CombinedOutput()
		rc := 0
		if ee, ok := err.(*exec.ExitError); ok {
			rc = ee.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), rc
	}
	snap = dirSnap(t, etc2)
	for _, c := range []struct {
		name string
		in   []byte
		rc   int
		word string
	}{
		{"Bad", good, 2, "規則に合わない"}, {"office", []byte("{"), 2, "形式が正しくない"},
		{"office", profileJSON(t, ini, set("listen", ":1")), 2, "listen"}, {"default", good, 1, "既にある"},
	} {
		if out, rc := add(c.name, c.in); rc != c.rc || !strings.Contains(out, c.word) || !strings.Contains(out, "何も変えていない") || dirSnap(t, etc2) != snap {
			t.Fatalf("add-profile %s: rc=%d (期待 %d)\n%s", c.name, rc, c.rc, out)
		}
	}
	out, rc := add("office", good)
	if rc != 0 || !strings.Contains(out, "プロファイルを足した: office") || strings.Contains(out, key) || strings.Contains(out, config.EncodeKey(bytes.Repeat([]byte{0x42}, 32))) {
		t.Fatalf("add-profile: rc=%d\n%s", rc, out)
	}
	if out, rc := run(t, "profiles", "-etc", etc2); rc != 0 || !strings.Contains(out, "有効: default") || !strings.Contains(out, "* default") || !strings.Contains(out, "  office") ||
		strings.Contains(out, key) || strings.Contains(out, secret(t, filepath.Join(etc2, config.PSKName))) {
		t.Fatalf("profiles: rc=%d\n%s", rc, out)
	}
	for _, args := range [][]string{{"add-profile", "-etc", etc2}, {"add-profile", "-etc", etc2, "a", "b"}, {"profiles", "-etc", etc2, "x"}, {"profiles"}} {
		if out, rc := run(t, args...); rc != 2 {
			t.Fatalf("%v: rc=%d\n%s", args, rc, out)
		}
	}
}

// remove-profile / rename-profile の規則と、有効なプロファイルへの set-* の追随。
func TestRemoveRenameProfile(t *testing.T) {
	etc, _ := confFixture(t, config.RoleInitiator)
	me := uint32(os.Geteuid())
	for _, n := range []string{"office", "lab"} {
		if err := addProfile(etc, me, n, profileJSON(t, config.RoleInitiator, nil)); err != nil {
			t.Fatal(err)
		}
	}
	snap := dirSnap(t, etc)
	same := func(what string, err error, word string, usage bool) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), word) || !strings.Contains(err.Error(), "何も変えていない") || errors.Is(err, errUsage) != usage {
			t.Fatalf("%s: %v", what, err)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 何か変えた:\n前\n%s\n後\n%s", what, snap, got)
		}
	}
	ren := func(a, b string) error { _, err := renameProfile(etc, me, a, b); return err }
	same("有効なものを消す", removeProfile(etc, me, "default"), "有効なので消せない", false)
	same("無いものを消す", removeProfile(etc, me, "nope"), "が無い", false)
	same("名前の形 (消す)", removeProfile(etc, me, "../default"), "規則に合わない", true)
	same("名前の形 (消す・空)", removeProfile(etc, me, ""), "規則に合わない", true)
	same("新しい名前が既にある", ren("office", "lab"), "既にある", false)
	same("新しい名前が有効なものと同じ", ren("office", "default"), "既にある", false)
	same("古い名前が無い", ren("nope", "x"), "が無い", false)
	same("同じ名前", ren("office", "office"), "同じ", true)
	for _, n := range []string{"", "Lab", "a b", "../x", "x.json", "x/y", strings.Repeat("a", 33)} {
		same("新しい名前の形 "+n, ren("office", n), "規則に合わない", true)
		same("古い名前の形 "+n, ren(n, "x"), "規則に合わない", true)
	}
	// active が在るのに読めない: どれが有効かが分からないので、消さない・名前を変えない
	os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("???\n"), 0o600)
	snap = dirSnap(t, etc)
	same("active が壊れている (消す)", removeProfile(etc, me, "office"), "確かめられない", false)
	same("active が壊れている (名前)", ren("office", "work"), "確かめられない", false)
	os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("default\n"), 0o600)
	snap = dirSnap(t, etc)
	lock, _ := lockConfDir(etc)
	same("別の書き換えが動いている (消す)", removeProfile(etc, me, "office"), "既に動いている", false)
	same("別の書き換えが動いている (名前)", ren("office", "work"), "既に動いている", false)
	lock.Close()

	// --- 有効なプロファイルへの set-* の追随: 書き換わるのは、有効なプロファイルとその bak だけ
	if _, err := switchProfile(etc, me, "office"); err != nil {
		t.Fatal(err)
	}
	others := dirSnapOne(t, config.ProfilePath(etc, "default")) + dirSnapOne(t, config.ProfilePath(etc, "lab"))
	ch, err := setConfig(etc, me, setEndpoints("new.example:47800"))
	if err != nil || !ch.changed || ch.name != "office" || ch.path != config.ProfilePath(etc, "office") {
		t.Fatalf("set-endpoints: %+v %v", ch, err)
	}
	if got := dirSnapOne(t, config.ProfilePath(etc, "default")) + dirSnapOne(t, config.ProfilePath(etc, "lab")); got != others {
		t.Fatal("有効でないプロファイルに触れた")
	}
	if l, err := config.LoadActive(etc); err != nil || l.Profile != "office" || !reflect.DeepEqual(l.Endpoints, []string{"new.example:47800"}) {
		t.Fatalf("書き換えたあとの読み込み: %v", err)
	}
	if got := profNames(t, etc); got != "default.json lab.json office.json office.json.bak" {
		t.Fatalf("bak の場所: %s", got)
	}
	if !bytes.Contains(mustRead(t, config.ProfilePath(etc, "office")+profileBakExt), []byte("peer.example:47800")) {
		t.Fatal("bak が書き換える前の内容でない")
	}
	if l, _ := config.LoadProfile(etc, "default"); !reflect.DeepEqual(l.Endpoints, []string{"192.0.2.7:47800", "old.example:47800"}) {
		t.Fatalf("default の接続先が変わった: %v", l.Endpoints)
	}
	// 有効なプロファイルが決まらなければ、set-* は何も変えない
	os.Remove(filepath.Join(etc, config.ActiveName))
	snap = dirSnap(t, etc)
	if _, err := setConfig(etc, me, setEndpoints("x.example:1")); err == nil || !strings.Contains(err.Error(), "active が無い") || !strings.Contains(err.Error(), "何も変えていない") || dirSnap(t, etc) != snap {
		t.Fatalf("active が無いのに書き換えた: %v", err)
	}
	os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("gone\n"), 0o600)
	snap = dirSnap(t, etc)
	if _, err := setConfig(etc, me, setEndpoints("x.example:1")); err == nil || !strings.Contains(err.Error(), "何も変えていない") || dirSnap(t, etc) != snap {
		t.Fatalf("active の指す先が無いのに書き換えた: %v", err)
	}
	os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("office\n"), 0o600)

	// --- 名前の変更: 有効なものなら active も追随し、bak も移る。中身は同じファイルのまま
	officeSnap := string(mustRead(t, config.ProfilePath(etc, "office")))
	wasActive, err := renameProfile(etc, me, "office", "work")
	if err != nil || !wasActive {
		t.Fatalf("名前の変更: active=%v err=%v", wasActive, err)
	}
	if readActive(t, etc) != "work\n" || profNames(t, etc) != "default.json lab.json work.json work.json.bak" || names(t, etc) != etcNames {
		t.Fatalf("名前を変えたあと: active=%q / %s", readActive(t, etc), profNames(t, etc))
	}
	if string(mustRead(t, config.ProfilePath(etc, "work"))) != officeSnap {
		t.Fatal("名前を変えたら中身が変わった")
	}
	if st, _ := os.Lstat(config.ProfilePath(etc, "work")); st.Mode().Perm() != 0o600 || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatalf("名前を変えたプロファイル: %v nlink=%d", st.Mode(), st.Sys().(*syscall.Stat_t).Nlink)
	}
	if l, err := config.LoadActive(etc); err != nil || l.Profile != "work" || !reflect.DeepEqual(l.Endpoints, []string{"new.example:47800"}) {
		t.Fatalf("名前を変えたあとの読み込み: %v", err)
	}
	if err := checkConfDir(etc, me); err != nil {
		t.Fatal(err)
	}
	// 有効でないものの名前の変更: active はそのまま
	asnap := dirSnapOne(t, filepath.Join(etc, config.ActiveName))
	if wasActive, err := renameProfile(etc, me, "lab", "lab2"); err != nil || wasActive || dirSnapOne(t, filepath.Join(etc, config.ActiveName)) != asnap {
		t.Fatalf("有効でないものの名前の変更: active=%v err=%v", wasActive, err)
	}
	// 新しい名前の bak だけが残っている場合も、重複として断る (別のプロファイルの bak を上書きしない)
	os.WriteFile(config.ProfilePath(etc, "ghost")+profileBakExt, []byte("{}"), 0o600)
	if err := ren("lab2", "ghost"); err == nil || !strings.Contains(err.Error(), "既にある") {
		t.Fatalf("bak だけが在る名前へ変えた: %v", err)
	}
	os.Remove(config.ProfilePath(etc, "ghost") + profileBakExt)
	// active を書けない (uchg) → 置いた新しい名前を取り消して、何も変えていない
	apath := filepath.Join(etc, config.ActiveName)
	lockFile(t, apath)
	snap = dirSnap(t, etc)
	_, err = renameProfile(etc, me, "work", "work2")
	unlockFile(t, apath)
	if err == nil || !strings.Contains(err.Error(), "何も変えていない") || dirSnap(t, etc) != snap {
		t.Fatalf("active を書けないときの名前の変更: %v", err)
	}

	// --- 消す: 有効でなくなれば消せる。bak も一緒に消える
	if err := removeProfile(etc, me, "work"); err == nil || !strings.Contains(err.Error(), "有効なので消せない") {
		t.Fatalf("有効なもの (名前を変えたあと) を消した: %v", err)
	}
	if _, err := switchProfile(etc, me, "default"); err != nil {
		t.Fatal(err)
	}
	if err := removeProfile(etc, me, "work"); err != nil {
		t.Fatalf("消せない: %v", err)
	}
	if got := profNames(t, etc); got != "default.json lab2.json" || readActive(t, etc) != "default\n" {
		t.Fatalf("消したあと: %s", got)
	}
	// 実物のバイナリ: 終了コード
	for _, c := range []struct {
		args []string
		rc   int
		word string
	}{
		{[]string{"remove-profile", "-etc", etc, "default"}, 1, "有効なので消せない"},
		{[]string{"remove-profile", "-etc", etc, "--", "../x"}, 2, "規則に合わない"},
		{[]string{"remove-profile", "-etc", etc}, 2, "usage"},
		{[]string{"rename-profile", "-etc", etc, "lab2"}, 2, "usage"},
		{[]string{"rename-profile", "-etc", etc, "lab2", "default"}, 1, "既にある"},
		{[]string{"rename-profile", "-etc", etc, "lab2", "Lab"}, 2, "規則に合わない"},
		{[]string{"rename-profile", "-etc", etc, "lab2", "lab"}, 0, "名前を変えた: lab2 → lab"},
		{[]string{"rename-profile", "-etc", etc, "default", "home"}, 0, "active も新しい名前にした"},
		{[]string{"remove-profile", "-etc", etc, "lab"}, 0, "プロファイルを消した: lab"},
	} {
		if out, rc := run(t, c.args...); rc != c.rc || !strings.Contains(out, c.word) {
			t.Fatalf("%v: rc=%d (期待 %d)\n%s", c.args, rc, c.rc, out)
		}
	}
	if readActive(t, etc) != "home\n" || profNames(t, etc) != "home.json" {
		t.Fatalf("最後の状態: active=%q / %s", readActive(t, etc), profNames(t, etc))
	}
	varDir := mkdir(t, filepath.Join(filepath.Dir(etc), "var"), 0o700)
	if out, rc := run(t, "vserve", "-etc", etc, "-var", varDir, "-check"); rc != 0 || !strings.Contains(out, "check=ok role=initiator profile=home") {
		t.Fatalf("vserve -check: rc=%d\n%s", rc, out)
	}
}
