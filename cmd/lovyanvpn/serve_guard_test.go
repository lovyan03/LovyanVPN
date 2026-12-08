package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// ACL の読み取り: 無い・取り上げるだけ (deny)・与える (allow)・継承、を区別する。読み取れない形は通さない。
func TestACLEntries(t *testing.T) {
	dir := t.TempDir()
	kinds := func(p string) []uint32 {
		t.Helper()
		k, err := aclEntries(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		return k
	}
	plain := mkdir(t, filepath.Join(dir, "plain"), 0o700)
	if k := kinds(plain); len(k) != 0 {
		t.Fatalf("ACL の無いディレクトリ: %v", k)
	}
	if err := checkACL(plain); err != nil {
		t.Fatal(err)
	}
	deny := mkdir(t, filepath.Join(dir, "deny"), 0o700)
	addACL(t, deny, "everyone deny delete")
	if k := kinds(deny); len(k) != 1 || k[0] != aceKindDeny {
		t.Fatalf("deny だけの ACL: %v", k)
	}
	if err := checkACL(deny); err != nil {
		t.Fatalf("権限を取り上げるだけの ACL を拒否した: %v", err)
	}
	// 与える項目が 1 つでも混ざれば通さない (順序によらない)
	addACL(t, deny, "everyone allow list")
	if k := kinds(deny); len(k) != 2 {
		t.Fatalf("deny + allow: %v", k)
	}
	if err := checkACL(deny); err == nil || !strings.Contains(err.Error(), "ACL") {
		t.Fatalf("deny と allow が混ざった ACL を通した: %v", err)
	}
	clearACL(t, deny)
	if err := checkACL(deny); err != nil {
		t.Fatalf("ACL を取り除いたあと: %v", err)
	}
	// symlink はたどらない: 先に ACL があっても、symlink 自体には無い
	target := filepath.Join(dir, "target")
	os.WriteFile(target, nil, 0o600)
	addACL(t, target, "everyone allow read")
	link := filepath.Join(dir, "link")
	os.Symlink(target, link)
	if k := kinds(link); len(k) != 0 {
		t.Fatalf("symlink の先の ACL を読んだ: %v", k)
	}
	if err := checkACL(filepath.Join(dir, "none")); err == nil {
		t.Fatal("無いパスを通した")
	}

	// 読み取り結果の形: 想定と違えば、ACL なしと読まずにエラーにする
	mk := func(count uint32, aces int, magic uint32) []byte {
		sec := make([]byte, filesecHeaderLen+aces*aceLen)
		binary.LittleEndian.PutUint32(sec, magic)
		binary.LittleEndian.PutUint32(sec[36:], count)
		for i := 0; i < aces; i++ {
			binary.LittleEndian.PutUint32(sec[filesecHeaderLen+i*aceLen+16:], 1)
		}
		b := make([]byte, 12, 12+len(sec))
		binary.LittleEndian.PutUint32(b, uint32(12+len(sec)))
		binary.LittleEndian.PutUint32(b[4:], 8)
		binary.LittleEndian.PutUint32(b[8:], uint32(len(sec)))
		return append(b, sec...)
	}
	if k, err := parseFilesec(mk(2, 2, filesecMagic)); err != nil || len(k) != 2 || k[0] != 1 {
		t.Fatalf("正しい形: %v %v", k, err)
	}
	if k, err := parseFilesec(mk(filesecNoACL, 0, filesecMagic)); err != nil || len(k) != 0 {
		t.Fatalf("項目の数が「ACL なし」の値: %v %v", k, err)
	}
	if k, err := parseFilesec([]byte{12, 0, 0, 0, 8, 0, 0, 0, 0, 0, 0, 0}); err != nil || len(k) != 0 {
		t.Fatalf("データの長さ 0 (ACL なし): %v %v", k, err)
	}
	trunc := mk(3, 3, filesecMagic)
	binary.LittleEndian.PutUint32(trunc, uint32(len(trunc)+100)) // 全体の長さが、渡した領域を超えている
	for name, b := range map[string][]byte{
		"短すぎる":         {1, 2, 3},
		"magic が違う":    mk(1, 1, 0xdeadbeef),
		"項目の数が多すぎる":    mk(aclMaxEntries+1, 1, filesecMagic),
		"項目の数がデータより多い": mk(3, 1, filesecMagic),
		"領域に収まっていない":   trunc,
	} {
		if k, err := parseFilesec(b); err == nil {
			t.Errorf("%s: 通した (%v)", name, k)
		}
	}
}

// 状態ディレクトリのロック: 同じディレクトリを 2 つ目は取れない。持ち主が閉じれば取れる。symlink は開かない。
func TestLockVar(t *testing.T) {
	dir := t.TempDir()
	a, err := lockVar(dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockVar(dir); !errors.Is(err, errVarBusy) {
		t.Fatalf("2 つ目が取れた、または理由が違う: %v", err)
	}
	if st, err := os.Lstat(filepath.Join(dir, lockName)); err != nil || st.Mode().Perm() != 0o600 || !st.Mode().IsRegular() {
		t.Fatalf("ロックのファイル: %v %v", st, err)
	}
	a.Close()
	b, err := lockVar(dir)
	if err != nil {
		t.Fatalf("閉じたあとに取れない: %v", err)
	}
	b.Close()
	other := t.TempDir()
	victim := filepath.Join(other, "victim")
	os.WriteFile(victim, []byte("keep\n"), 0o600)
	if err := os.Symlink(victim, filepath.Join(other, lockName)); err != nil {
		t.Fatal(err)
	}
	if _, err := lockVar(other); err == nil || errors.Is(err, errVarBusy) {
		t.Fatalf("symlink のロックのファイルを開いた: %v", err)
	}
}

type failWriter struct{ err error }

func (f failWriter) Write([]byte) (int, error) { return 0, f.err }

// 記録を書けなかった・切り替えられなかったことは、数えて状態 JSON に出す。切り替えに失敗しても記録は止めない。
func TestLogErrorsSurface(t *testing.T) {
	saveOut, saveStamp := logOut, logStamp
	defer func() {
		logMu.Lock()
		logOut, logStamp, logWriteErrs, logLastErr, logLastErrAt = saveOut, saveStamp, 0, "", time.Time{}
		logMu.Unlock()
	}()
	setOut := func(w io.Writer) {
		logMu.Lock()
		logOut, logWriteErrs, logLastErr, logLastErrAt = w, 0, "", time.Time{}
		logMu.Unlock()
	}

	// 切り替えの失敗: .1 の名前に空でないディレクトリがあると、名前を変えられない
	dir := t.TempDir()
	path := filepath.Join(dir, serveLogName)
	if err := os.MkdirAll(filepath.Join(path+".1", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	l, err := openServeLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	setOut(l)
	if d := currentLogDoc(); d.WriteErrorCount != 0 || d.RotateErrorCount != 0 || d.LastError != "" || d.LastErrorAt != "" {
		t.Fatalf("失敗の無い状態: %+v", d)
	}
	for i := 0; i < 6; i++ {
		logf("line-%d %s", i, strings.Repeat(".", 40))
	}
	d := currentLogDoc()
	if d.RotateErrorCount != 1 || d.WriteErrorCount != 0 || !strings.HasPrefix(d.LastError, "切り替え: ") || d.LastErrorAt == "" {
		t.Fatalf("切り替えに失敗したあと (やり直しは時間をおくので 1 回): %+v", d)
	}
	b, _ := os.ReadFile(path)
	for i := 0; i < 6; i++ {
		if !strings.Contains(string(b), fmt.Sprintf("line-%d ", i)) {
			t.Fatalf("切り替えに失敗したら行が抜けた (line-%d):\n%s", i, b)
		}
	}
	// 原因が無くなれば、やり直しの時刻のあとの書き込みで切り替わる
	os.RemoveAll(path + ".1")
	l.mu.Lock()
	l.retryAt = time.Time{}
	l.mu.Unlock()
	logf("after")
	if old, _ := os.ReadFile(path + ".1"); !strings.Contains(string(old), "line-5 ") {
		t.Fatalf("やり直しで切り替わっていない: %q", old)
	}
	if cur, _ := os.ReadFile(path); !strings.Contains(string(cur), "after") || strings.Contains(string(cur), "line-") {
		t.Fatalf("切り替えたあとの今のファイル: %q", cur)
	}
	text := formatStatus(&statusDoc{State: stateRunning, UpdatedAt: time.Now().Format(time.RFC3339Nano), IntervalSec: 5, Log: currentLogDoc()}, time.Now())
	if !strings.Contains(text, "切り替えの失敗 1 回") || !strings.Contains(text, "劣化") {
		t.Fatalf("表示に記録の失敗が出ない:\n%s", text)
	}

	// 書き込みの失敗
	setOut(failWriter{errors.New("no space left on device")})
	for i := 0; i < 5; i++ {
		logf("lost %d", i)
	}
	d = currentLogDoc()
	if d.WriteErrorCount != 5 || d.RotateErrorCount != 0 || !strings.Contains(d.LastError, "書き込み: ") || !strings.Contains(d.LastError, "no space left") {
		t.Fatalf("書き込みに失敗したあと: %+v", d)
	}
	setOut(io.Discard)
	if text := formatStatus(&statusDoc{State: stateRunning, UpdatedAt: time.Now().Format(time.RFC3339Nano), IntervalSec: 5}, time.Now()); !strings.Contains(text, "書き込みの失敗なし") {
		t.Fatalf("失敗の無いときの表示:\n%s", text)
	}
}

// pathcheck (導入の前の検査): 在るものが条件を満たすか。まだ無いものは通す。何も作らない。
func TestPathCheck(t *testing.T) {
	me := fmt.Sprint(os.Geteuid())
	base := realTemp(t)
	prefix := filepath.Join(base, "usr", "local", "lovyanvpn")
	check := func(wantRC int, want string, specs ...string) {
		t.Helper()
		out, rc := run(t, append([]string{"pathcheck", "-owner", me}, specs...)...)
		if rc != wantRC || !strings.Contains(out, want) {
			t.Fatalf("pathcheck %v: rc=%d (期待 %d、出力に %q)\n%s", specs, rc, wantRC, want, out)
		}
	}
	all := func(p string) []string {
		return []string{"chain=" + p, "dir=" + p, "dir=" + p + "/bin", "private=" + p + "/etc", "private=" + p + "/var",
			"files=" + p + "/etc", "entries=" + p + "/var", "file=" + p + "/bin/lovyanvpn"}
	}
	// まだ何も無い
	check(0, "", all(prefix)...)
	if ents, _ := os.ReadDir(base); len(ents) != 0 {
		t.Fatalf("pathcheck が何か作った: %v", ents)
	}
	// 正しく在る
	os.MkdirAll(prefix, 0o755)
	for _, d := range []string{filepath.Join(base, "usr"), filepath.Join(base, "usr", "local"), prefix} {
		os.Chmod(d, 0o755)
	}
	bin, etc, varDir := mkdir(t, prefix+"/bin", 0o755), mkdir(t, prefix+"/etc", 0o700), mkdir(t, prefix+"/var", 0o700)
	tool := filepath.Join(bin, "lovyanvpn")
	os.WriteFile(tool, []byte("x"), 0o755)
	os.Chmod(tool, 0o755)
	key := filepath.Join(etc, "private.key")
	os.WriteFile(key, []byte("x"), 0o600)
	launchdLog := filepath.Join(varDir, "launchd.log")
	os.WriteFile(launchdLog, []byte("x"), 0o644)
	os.Chmod(launchdLog, 0o644) // launchd が作る記録は 644 (700 のディレクトリの中)
	check(0, "", all(prefix)...)

	// 在るものが条件を満たさない (1 つずつ崩して、戻す)
	os.Chmod(key, 0o640)
	check(1, "広すぎる", all(prefix)...)
	os.Chmod(key, 0o600)
	addACL(t, key, "everyone allow read")
	check(1, "ACL", all(prefix)...)
	clearACL(t, key)
	addACL(t, tool, "everyone allow write")
	check(1, "ACL", all(prefix)...)
	clearACL(t, tool)
	os.Chmod(tool, 0o775)
	check(1, "書ける", all(prefix)...)
	os.Chmod(tool, 0o755)
	os.Chmod(varDir, 0o750)
	check(1, "広すぎる", all(prefix)...)
	os.Chmod(varDir, 0o700)
	os.Symlink(key, filepath.Join(varDir, "status.json"))
	check(1, "symlink", all(prefix)...)
	os.Remove(filepath.Join(varDir, "status.json"))
	addACL(t, filepath.Join(base, "usr", "local"), "everyone allow add_subdirectory,delete_child")
	check(1, "ACL", all(prefix)...)
	clearACL(t, filepath.Join(base, "usr", "local"))
	check(0, "", all(prefix)...)

	// 導入先の一部が symlink (先は、条件を満たす別のディレクトリ)
	outside := mkdir(t, filepath.Join(base, "outside"), 0o700)
	for _, name := range []string{"etc", "var"} {
		p := filepath.Join(prefix, name)
		moved := p + ".moved"
		os.Rename(p, moved)
		os.Symlink(outside, p)
		check(1, "実物のディレクトリでない", all(prefix)...)
		os.Remove(p)
		os.Rename(moved, p)
	}
	moved := prefix + ".moved"
	os.Rename(prefix, moved)
	os.Symlink(moved, prefix)
	check(1, "symlink", all(prefix)...)
	os.Remove(prefix)
	os.Rename(moved, prefix)
	check(0, "", all(prefix)...)
	// 所有者が管理者でない (この利用者の持ち物を、別の uid を管理者として調べる)
	if os.Geteuid() != 0 {
		if out, rc := run(t, "pathcheck", "-owner", fmt.Sprint(os.Geteuid()+1), "private="+etc); rc != 1 || !strings.Contains(out, "管理者") {
			t.Fatalf("所有者の違うディレクトリ: rc=%d\n%s", rc, out)
		}
	}
	// 使い方の誤り
	for _, a := range [][]string{{"pathcheck"}, {"pathcheck", "-owner", me}, {"pathcheck", "-owner", me, "nokind"}, {"pathcheck", "-owner", me, "what=" + prefix}, {"pathcheck", "dir=" + prefix}} {
		if out, rc := run(t, a...); rc != 2 {
			t.Fatalf("%v: rc=%d\n%s", a, rc, out)
		}
	}
	check(1, "絶対パス", "dir=relative/path")
	check(1, "絶対パス", "chain="+prefix+"/../x")
}
