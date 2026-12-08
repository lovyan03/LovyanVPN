package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"lovyanvpn/internal/config"
)

// 設定ディレクトリの書き込みが、途中で止まっても (プロセスの終了・電源断)・失敗しても、読める形を保つことの試験。
//
// 書き込みの部品 (config.StageSync・SyncDir・Rename など) は、1 つの操作を行う直前に config.FaultHook を呼ぶ。
// ここでは、そのフックで「n 番目の操作の手前で止まる (panic)」「n 番目の操作が失敗する」を作り、全部の n について、
// 止まった・失敗した時点のファイルの状態と、そのあとの再実行を確かめる。操作の順序そのもの (参照される側をディスクへ
// 送ってから、参照する側を置く) は、記録した操作の並びを、期待する並びと比べて確かめる。

var errInjected = errors.New("試験: 注入した失敗")

// crashNow は、フックが「ここでプロセスが止まった」を表すために panic する値。
type crashNow struct{}

// faultRun は、1 回の実行での、書き込みの操作の記録と、注入する場所。
type faultRun struct {
	etc     string
	n       int
	ops     []string     // 行おうとした操作 (「操作 設定ディレクトリからの場所」)。失敗させたものには「!」を付ける
	failAt  map[int]bool // この番号の操作を失敗させる (1 から数える)
	crashAt int          // この番号の操作の手前で止める (0 = 止めない)
}

func (f *faultRun) hook(op, path string) error {
	f.n++
	rel, err := filepath.Rel(f.etc, path)
	if err != nil {
		rel = path
	}
	name := op + " " + rel
	if f.n == f.crashAt {
		panic(crashNow{})
	}
	if f.failAt[f.n] {
		f.ops = append(f.ops, name+" !")
		return fmt.Errorf("%w (%s)", errInjected, name)
	}
	f.ops = append(f.ops, name)
	return nil
}

// withFaults は、フックを付けて fn を実行する。crashed は、crashAt の操作の手前で止まったかどうか
// (止まった場合、fn の戻り値は無く、ファイルは止まった時点のまま。ロックは、プロセスの終了と同じく外れている)。
func withFaults(t *testing.T, etc string, crashAt int, failAt []int, fn func() error) (fr *faultRun, err error, crashed bool) {
	t.Helper()
	fr = &faultRun{etc: etc, crashAt: crashAt, failAt: map[int]bool{}}
	for _, n := range failAt {
		fr.failAt[n] = true
	}
	config.FaultHook = fr.hook
	defer func() {
		config.FaultHook = nil
		if r := recover(); r != nil {
			if _, ok := r.(crashNow); !ok {
				panic(r)
			}
			crashed = true
		}
	}()
	err = fn()
	return fr, err, false
}

// cloner は、設定ディレクトリの写しを、管理下の条件を満たす場所に作る (1 つの状態から、何通りもの続きを試すため)。
type cloner struct {
	base string
	n    int
}

func newCloner(t *testing.T) *cloner { return &cloner{base: realTemp(t)} }

func (c *cloner) clone(t *testing.T, src string) string {
	t.Helper()
	c.n++
	dst := filepath.Join(c.base, fmt.Sprintf("etc%d", c.n))
	err := filepath.Walk(src, func(p string, st os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		to := filepath.Join(dst, rel)
		if st.IsDir() {
			if err := os.Mkdir(to, 0o700); err != nil {
				return err
			}
			return os.Chmod(to, st.Mode().Perm())
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(to, b, 0o600); err != nil {
			return err
		}
		return os.Chmod(to, st.Mode().Perm())
	})
	if err != nil {
		t.Fatal(err)
	}
	return dst
}

// treeContent は、設定ディレクトリの中身の名前・種類と権限・中身を 1 つの文字列にする (inode と時刻は比べない:
// 写しどうし・置き直したものどうしを比べるため)。
func treeContent(t *testing.T, etc string) string {
	t.Helper()
	var lines []string
	err := filepath.Walk(etc, func(p string, st os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		b, _ := os.ReadFile(p)
		lines = append(lines, fmt.Sprintf("%s %v %x", strings.TrimPrefix(p, etc), st.Mode(), b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

// migrateOps は、移行前の形からの移行が行う書き込みの操作の並び (profiles/ が無い状態から)。
// 参照される側 (machine.json・profiles/default.json) の中身と名前をディスクへ送り終えてから、active を置く。
// config.json の名前の変更 (移行が済んだ記録) は、最後。
var migrateOps = []string{
	"mkdir profiles",
	"create machine.json", "write machine.json", "fsync machine.json", "rename machine.json",
	"create profiles/default.json", "write profiles/default.json", "fsync profiles/default.json", "rename profiles/default.json",
	"syncdir profiles", "syncdir .",
	"create active", "write active", "fsync active", "rename active", "syncdir .",
	"rename config.json.migrated", "syncdir .",
}

// migrateFinishOps は、名前の変更の手前で止まった移行の続きが行う操作の並び。
var migrateFinishOps = []string{
	"fsync machine.json", "fsync profiles/default.json", "fsync active", "syncdir profiles", "syncdir .",
	"rename config.json.migrated", "syncdir .",
}

func indexOf(ops []string, op string) int {
	for i, o := range ops {
		if o == op {
			return i
		}
	}
	return -1
}

// 移行は、どの操作の手前で止まっても・どの操作が失敗しても、読める形 (移行前の形か、そろったプロファイル
// 方式) を保ち、再実行で最後まで進む。
func TestMigrateInterrupted(t *testing.T) {
	me := uint32(os.Geteuid())
	master, _ := legacyFixture(t, config.RoleInitiator)
	l0, err := config.Load(master, config.LoadOpt{})
	if err != nil {
		t.Fatal(err)
	}
	rawConf := mustRead(t, filepath.Join(master, config.ConfigName))
	legacy := treeContent(t, master)
	cl := newCloner(t)
	migrate := func(etc string) func() error {
		return func() error { return migrateProfiles(etc, me, io.Discard) }
	}
	// readable: 止まった・失敗した時点の形。serve が読むなら移す前と同じ設定で、読まないなら移行前の形がそのまま読める
	readable := func(t *testing.T, what, etc string) {
		t.Helper()
		if l, err := config.LoadActive(etc); err == nil {
			if !config.Equivalent(l0, l) {
				t.Fatalf("%s: serve が、移す前と違う設定を読む", what)
			}
		} else if l, lerr := config.Load(etc, config.LoadOpt{}); lerr != nil || !config.Equivalent(l0, l) {
			t.Fatalf("%s: プロファイル方式としても (%v)、移行前の形としても (%v) 読めない: %s", what, err, lerr, names(t, etc))
		}
		if err := checkConfDir(etc, me); err != nil {
			t.Fatalf("%s: 設定ディレクトリが serve の検査を通らない: %v", what, err)
		}
	}
	// done: 移行が最後まで済んだ形 (残りものが無い)
	done := func(t *testing.T, what, etc string) {
		t.Helper()
		l, err := config.LoadActive(etc)
		if err != nil || !config.Equivalent(l0, l) || l.Profile != config.DefaultProfile {
			t.Fatalf("%s: 移したあとの読み込み: %v", what, err)
		}
		if got, pgot := names(t, etc), profNames(t, etc); got != etcNames || pgot != profBase {
			t.Fatalf("%s: 移したあとの中身: %s / %s", what, got, pgot)
		}
		if !bytes.Equal(mustRead(t, filepath.Join(etc, config.MigratedName)), rawConf) || readActive(t, etc) != "default\n" {
			t.Fatalf("%s: config.json.migrated か active の中身が違う", what)
		}
		if err := checkConfDir(etc, me); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	// retry: 何も注入しない再実行は、最後まで進む
	retry := func(t *testing.T, what, etc string) {
		t.Helper()
		if err := migrateProfiles(etc, me, io.Discard); err != nil {
			t.Fatalf("%s: 再実行が通らない: %v (%s / %s)", what, err, names(t, etc), profNames(t, etc))
		}
		done(t, what+" → 再実行", etc)
	}

	t.Run("操作の順序", func(t *testing.T) {
		etc := cl.clone(t, master)
		fr, err, _ := withFaults(t, etc, 0, nil, migrate(etc))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(fr.ops, migrateOps) {
			t.Fatalf("操作の並びが違う:\n得た   %q\n期待 %q", fr.ops, migrateOps)
		}
		done(t, "注入なし", etc)
	})

	t.Run("どの操作の手前で止まっても、再実行で済む", func(t *testing.T) {
		for n := 1; n <= len(migrateOps)+1; n++ {
			etc := cl.clone(t, master)
			_, _, crashed := withFaults(t, etc, n, nil, migrate(etc))
			if crashed != (n <= len(migrateOps)) {
				t.Fatalf("n=%d: 止まったかどうかが想定と違う (%v)", n, crashed)
			}
			what := fmt.Sprintf("%d 番目の操作の手前で止まる", n)
			if crashed {
				what += " (" + migrateOps[n-1] + ")"
			}
			readable(t, what, etc)
			// 再実行も、どの操作の手前で止まってもよい (止まった形からの続きを、もう一度止める)
			for m := 1; ; m++ {
				etc2 := cl.clone(t, etc)
				_, err, crashed2 := withFaults(t, etc2, m, nil, migrate(etc2))
				what2 := fmt.Sprintf("%s → 再実行が %d 番目の操作の手前で止まる", what, m)
				if !crashed2 {
					if err != nil {
						t.Fatalf("%s: 再実行が通らない: %v", what, err)
					}
					done(t, what+" → 再実行", etc2)
					break
				}
				readable(t, what2, etc2)
				retry(t, what2, etc2)
			}
		}
	})

	t.Run("どの操作が失敗しても、移行前の形に戻る", func(t *testing.T) {
		activeAt := indexOf(migrateOps, "rename active")
		for n := 1; n <= len(migrateOps); n++ {
			what := fmt.Sprintf("%d 番目の操作が失敗する (%s)", n, migrateOps[n-1])
			etc := cl.clone(t, master)
			fr, err, _ := withFaults(t, etc, 0, []int{n}, migrate(etc))
			if err == nil || !errors.Is(err, errInjected) {
				t.Fatalf("%s: 失敗を返さない: %v", what, err)
			}
			if !strings.Contains(err.Error(), "移行前の形に戻した") && !strings.Contains(err.Error(), "何も変えていない") {
				t.Fatalf("%s: エラー文が、戻したことを伝えない: %v", what, err)
			}
			if got := treeContent(t, etc); strings.ReplaceAll(got, etc, "") != strings.ReplaceAll(legacy, master, "") {
				t.Fatalf("%s: 移行前の形に戻っていない:\n%s", what, names(t, etc))
			}
			// 戻すときの順序: 参照する側 (active) を消して etc をディスクへ送ってから、参照される側を消す
			var wantUndo []string
			if n > 1 { // 1 番目 (profiles/ を作る) が失敗した場合は、何も作っていない
				wantUndo = []string{"remove active", "syncdir .", "remove profiles/default.json", "remove machine.json", "remove profiles"}
			}
			if n == len(migrateOps) { // config.json の名前を変えたあと: 名前を戻すのが最初
				wantUndo = append([]string{"rename config.json"}, wantUndo...)
			}
			if got := fr.ops[n:]; !reflect.DeepEqual(got, wantUndo) && len(got)+len(wantUndo) > 0 {
				t.Fatalf("%s: 戻す操作の並びが違う:\n得た   %q\n期待 %q", what, got, wantUndo)
			}
			// 参照される側をディスクへ送れなかったなら、active を置いていない
			if n-1 < activeAt && indexOf(fr.ops, "rename active") >= 0 {
				t.Fatalf("%s: 失敗したのに active を置いた: %q", what, fr.ops)
			}
			// config.json の名前を変えたのは、最後の 1 つ手前だけ
			if n-1 < indexOf(migrateOps, "rename config.json.migrated") && indexOf(fr.ops, "rename config.json.migrated") >= 0 {
				t.Fatalf("%s: 失敗したのに config.json の名前を変えた: %q", what, fr.ops)
			}
			readable(t, what, etc)
			retry(t, what, etc)

			// 失敗して戻す途中で止まる・戻すことにも失敗する
			for m := n + 1; ; m++ {
				etc2 := cl.clone(t, master)
				_, _, crashed := withFaults(t, etc2, m, []int{n}, migrate(etc2))
				if !crashed {
					break
				}
				what2 := fmt.Sprintf("%s → 戻す途中、%d 番目の操作の手前で止まる", what, m)
				readable(t, what2, etc2)
				retry(t, what2, etc2)

				etc3 := cl.clone(t, master)
				_, err, _ := withFaults(t, etc3, 0, []int{n, m}, migrate(etc3))
				what3 := fmt.Sprintf("%s → 戻す途中、%d 番目の操作も失敗する", what, m)
				if err == nil {
					t.Fatalf("%s: 失敗を返さない", what3)
				}
				readable(t, what3, etc3)
				retry(t, what3, etc3)
			}
		}
	})

	// 名前の変更の手前で止まった形 (active がそろっていて、config.json が元の名前のまま)
	half := cl.clone(t, master)
	if _, _, crashed := withFaults(t, half, indexOf(migrateOps, "rename config.json.migrated")+1, nil, migrate(half)); !crashed {
		t.Fatal("前提: 名前の変更の手前で止まるはず")
	}
	halfContent := strings.ReplaceAll(treeContent(t, half), half, "")

	t.Run("続きだけを行う場合も、止まっても失敗しても読める形を保つ", func(t *testing.T) {
		etc := cl.clone(t, half)
		var out bytes.Buffer
		fr, err, _ := withFaults(t, etc, 0, nil, func() error { return migrateProfiles(etc, me, &out) })
		if err != nil || !strings.Contains(out.String(), "続きを行った") {
			t.Fatalf("続き: %v\n%s", err, out.String())
		}
		if !reflect.DeepEqual(fr.ops, migrateFinishOps) {
			t.Fatalf("操作の並びが違う:\n得た   %q\n期待 %q", fr.ops, migrateFinishOps)
		}
		done(t, "続き", etc)
		for n := 1; n <= len(migrateFinishOps); n++ {
			what := fmt.Sprintf("続きの %d 番目の操作 (%s)", n, migrateFinishOps[n-1])
			etc := cl.clone(t, half)
			if _, _, crashed := withFaults(t, etc, n, nil, migrate(etc)); !crashed {
				t.Fatalf("%s: 止まらない", what)
			}
			if l, err := config.LoadActive(etc); err != nil || !config.Equivalent(l0, l) {
				t.Fatalf("%s の手前で止まる: serve が読めない: %v", what, err)
			}
			retry(t, what+" の手前で止まる", etc)

			etc = cl.clone(t, half)
			_, err, _ := withFaults(t, etc, 0, []int{n}, migrate(etc))
			if err == nil || !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "何も変えていない") {
				t.Fatalf("%s が失敗する: %v", what, err)
			}
			if got := strings.ReplaceAll(treeContent(t, etc), etc, ""); got != halfContent {
				t.Fatalf("%s が失敗する: 何か変えた (%s)", what, names(t, etc))
			}
			retry(t, what+" が失敗する", etc)
		}
	})

	t.Run("以前の版が active を書く途中で止まった残り → 作り直す", func(t *testing.T) {
		// 以前の版は、active を最後の名前で作ってから書いていた: 作った直後に止まると、空か、先頭の一部だけの active が残る。
		// このとき machine.json と profiles/default.json は在り、config.json は元の名前のまま
		for _, content := range []string{"", "d", "def", "defaul"} {
			etc := cl.clone(t, half)
			if err := os.WriteFile(filepath.Join(etc, config.ActiveName), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.LoadActive(etc); err == nil {
				t.Fatalf("前提: active が %q なら、読み込みは通らないはず", content)
			}
			var out bytes.Buffer
			if err := migrateProfiles(etc, me, &out); err != nil || !strings.Contains(out.String(), "プロファイル方式へ移した") {
				t.Fatalf("active が %q: 再実行が通らない: %v\n%s", content, err, out.String())
			}
			done(t, fmt.Sprintf("active が %q", content), etc)
		}
	})

	t.Run("止まった書き込みの一時ファイルが残っていても、作り直して消す", func(t *testing.T) {
		etc := cl.clone(t, master)
		pdir := mkdir(t, filepath.Join(etc, config.ProfilesDir), 0o700)
		for p, b := range map[string]string{
			filepath.Join(etc, "active.123.tmp"):         "defa",
			filepath.Join(etc, "machine.json.456.tmp"):   `{"host_if":`,
			filepath.Join(etc, config.MachineName):       `{"host_if":"x1","carrier_if":"x2"}`,
			filepath.Join(pdir, "default.json.789.tmp"):  `{"role"`,
			filepath.Join(pdir, "default.json.0001.tmp"): "",
			filepath.Join(pdir, "default.json"):          "{half",
		} {
			if err := os.WriteFile(p, []byte(b), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		readable(t, "残りがある形", etc)
		retry(t, "残りがある形", etc)
	})

	t.Run("この移行の残りでないもの → 何も変えない", func(t *testing.T) {
		for what, c := range map[string]struct {
			mk   func(etc string)
			word string
		}{
			"active は default だが、参照先が無い": {func(etc string) {
				os.Remove(config.ProfilePath(etc, config.DefaultProfile))
			}, "同じ設定でない"},
			"active は default だが、参照先が読めない": {func(etc string) {
				os.WriteFile(config.ProfilePath(etc, config.DefaultProfile), []byte("{half"), 0o600)
			}, "同じ設定でない"},
			"active が別の名前": {func(etc string) {
				os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("office\n"), 0o600)
			}, "同じ設定でない"},
			"active の中身が名前でない": {func(etc string) {
				os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("default\n\n"), 0o600)
			}, "同じ設定でない"},
			"active は書きかけだが、profiles に別のプロファイル": {func(etc string) {
				os.WriteFile(filepath.Join(etc, config.ActiveName), []byte("def"), 0o600)
				os.WriteFile(config.ProfilePath(etc, "office"), []byte("{}"), 0o600)
			}, "この移行が置いたものではない"},
			"active は無いが、profiles に別の名前の一時ファイル": {func(etc string) {
				os.Remove(filepath.Join(etc, config.ActiveName))
				os.WriteFile(config.ProfilePath(etc, "office")+".1.tmp", []byte("{}"), 0o600)
			}, "この移行が置いたものではない"},
		} {
			etc := cl.clone(t, half)
			c.mk(etc)
			snap := dirSnap(t, etc)
			fr, err, _ := withFaults(t, etc, 0, nil, migrate(etc))
			if err == nil || !strings.Contains(err.Error(), c.word) {
				t.Fatalf("%s: 移した、またはエラーが違う: %v", what, err)
			}
			if got := dirSnap(t, etc); got != snap || len(fr.ops) != 0 {
				t.Fatalf("%s: 何か変えた (%q)", what, fr.ops)
			}
		}
	})
}

// 移行を済ませてから config.json を元の名前に戻し、active を、作った直後 (空)・書く途中 (先頭の一部) の内容にする
// (active を最後の名前で直接作っていた版が、書く前・書く途中で止まった形)。再実行が通り、serve が始められること。
func TestMigrateRecoversTruncatedActive(t *testing.T) {
	for _, content := range []string{"", "def"} {
		t.Run("active-"+content, func(t *testing.T) {
			etc, _ := legacyFixture(t, config.RoleInitiator)
			owner := uint32(os.Geteuid())
			l0, err := config.Load(etc, config.LoadOpt{})
			if err != nil {
				t.Fatal(err)
			}
			if err := migrateProfiles(etc, owner, io.Discard); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(etc, config.MigratedName), filepath.Join(etc, config.ConfigName)); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(etc, config.ActiveName), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := config.LoadActive(etc); err == nil {
				t.Fatal("前提: 書きかけの active は読めないはず")
			}
			if err := migrateProfiles(etc, owner, io.Discard); err != nil {
				t.Fatalf("再実行が通らない: %v", err)
			}
			if l, err := config.LoadActive(etc); err != nil || !config.Equivalent(l0, l) || names(t, etc) != etcNames || readActive(t, etc) != "default\n" {
				t.Fatalf("再実行のあと: %v (%s)", err, names(t, etc))
			}
			// 実物のバイナリの serve も、この設定で始められる
			varDir := mkdir(t, filepath.Join(filepath.Dir(etc), "var"), 0o700)
			if out, rc := run(t, "vserve", "-etc", etc, "-var", varDir, "-check"); rc != 0 || !strings.Contains(out, "check=ok role=initiator profile=default") {
				t.Fatalf("vserve -check: rc=%d\n%s", rc, out)
			}
		})
	}
}

// 名前の変更は、新しい名前 (中身と profiles/ の中の名前) をディスクへ送ってから active を新しい名前にし、
// active を送ってから古い名前を消す。どの操作の手前で止まっても・どの操作が失敗しても、active は、在って読める
// プロファイルを指している。
func TestRenameProfileDurableOrder(t *testing.T) {
	me := uint32(os.Geteuid())
	master, _ := confFixture(t, config.RoleInitiator)
	if err := addProfile(master, me, "office", profileJSON(t, config.RoleInitiator, nil)); err != nil {
		t.Fatal(err)
	}
	l0, err := config.LoadActive(master)
	if err != nil {
		t.Fatal(err)
	}
	orig := strings.ReplaceAll(treeContent(t, master), master, "")
	cl := newCloner(t)
	want := []string{
		"link profiles/home.json", "fsync profiles/home.json", "syncdir profiles",
		"create active", "write active", "fsync active", "rename active", "syncdir .",
		"remove profiles/default.json", "syncdir profiles",
	}
	rename := func(etc string) func() error {
		return func() error { _, err := renameProfile(etc, me, "default", "home"); return err }
	}
	// loadable: active が指すものが在って読め、内容は名前を変える前と同じ
	loadable := func(t *testing.T, what, etc string) string {
		t.Helper()
		l, err := config.LoadActive(etc)
		if err != nil || !config.Equivalent(l0, l) {
			t.Fatalf("%s: active が指すプロファイルを読めない: %v (active=%q / %s)", what, err, readActive(t, etc), profNames(t, etc))
		}
		if err := checkConfDir(etc, me); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		return l.Profile
	}
	exists := func(etc, name string) bool {
		_, err := os.Lstat(config.ProfilePath(etc, name))
		return err == nil
	}

	etc := cl.clone(t, master)
	fr, err, _ := withFaults(t, etc, 0, nil, rename(etc))
	if err != nil || !reflect.DeepEqual(fr.ops, want) {
		t.Fatalf("操作の並びが違う (%v):\n得た   %q\n期待 %q", err, fr.ops, want)
	}
	if loadable(t, "注入なし", etc) != "home" || profNames(t, etc) != "home.json office.json" || names(t, etc) != etcNames {
		t.Fatalf("名前を変えたあと: %s / %s", names(t, etc), profNames(t, etc))
	}

	published := indexOf(want, "rename active") + 1 // この番号の操作が済むと、active は新しい名前
	for n := 1; n <= len(want); n++ {
		// --- 止まる
		what := fmt.Sprintf("%d 番目の操作 (%s) の手前で止まる", n, want[n-1])
		etc := cl.clone(t, master)
		if _, _, crashed := withFaults(t, etc, n, nil, rename(etc)); !crashed {
			t.Fatalf("%s: 止まらない", what)
		}
		got := loadable(t, what, etc)
		if wantName := map[bool]string{false: "default", true: "home"}[n > published]; got != wantName {
			t.Fatalf("%s: active=%s (期待 %s)", what, got, wantName)
		}
		// 古い名前を消すのは、active を新しい名前にして etc をディスクへ送ったあと
		if n <= indexOf(want, "remove profiles/default.json")+1 && !exists(etc, "default") {
			t.Fatalf("%s: 古い名前が、もう無い", what)
		}

		// --- 失敗する
		what = fmt.Sprintf("%d 番目の操作 (%s) が失敗する", n, want[n-1])
		etc = cl.clone(t, master)
		fr, err, _ := withFaults(t, etc, 0, []int{n}, rename(etc))
		if err == nil || !errors.Is(err, errInjected) {
			t.Fatalf("%s: 失敗を返さない: %v", what, err)
		}
		got = loadable(t, what, etc)
		switch {
		case n <= published: // 新しい名前を置けない・送れない・active を置けない → 何も変えていない
			if !strings.Contains(err.Error(), "何も変えていない") || got != "default" || exists(etc, "home") {
				t.Fatalf("%s: %v (active=%s / %s)", what, err, got, profNames(t, etc))
			}
			if c := strings.ReplaceAll(treeContent(t, etc), etc, ""); c != orig {
				t.Fatalf("%s: 何か変えた: %s / %s", what, names(t, etc), profNames(t, etc))
			}
			if n <= indexOf(want, "syncdir profiles")+1 && indexOf(fr.ops, "rename active") >= 0 {
				t.Fatalf("%s: 新しい名前をディスクへ送れていないのに、active を置いた: %q", what, fr.ops)
			}
		case n <= indexOf(want, "remove profiles/default.json")+1: // active は新しい名前。古い名前は消していない
			if strings.Contains(err.Error(), "何も変えていない") || got != "home" || !exists(etc, "default") || !exists(etc, "home") {
				t.Fatalf("%s: %v (active=%s / %s)", what, err, got, profNames(t, etc))
			}
			if indexOf(fr.ops, "remove profiles/default.json") >= 0 {
				t.Fatalf("%s: active をディスクへ送れていないのに、古い名前を消した: %q", what, fr.ops)
			}
		default: // 名前は変わった。最後の送りだけが失敗
			if strings.Contains(err.Error(), "何も変えていない") || got != "home" || exists(etc, "default") {
				t.Fatalf("%s: %v (active=%s / %s)", what, err, got, profNames(t, etc))
			}
		}
	}

	// 有効でないプロファイルの名前の変更: active には触れない。新しい名前を送ってから、古い名前を消す
	etc = cl.clone(t, master)
	fr, err, _ = withFaults(t, etc, 0, nil, func() error { _, err := renameProfile(etc, me, "office", "work"); return err })
	if want := []string{"link profiles/work.json", "fsync profiles/work.json", "syncdir profiles", "remove profiles/office.json", "syncdir profiles"}; err != nil || !reflect.DeepEqual(fr.ops, want) {
		t.Fatalf("有効でないものの名前の変更 (%v): %q", err, fr.ops)
	}
	for n := 2; n <= 3; n++ {
		etc = cl.clone(t, master)
		_, err, _ := withFaults(t, etc, 0, []int{n}, func() error { _, err := renameProfile(etc, me, "office", "work"); return err })
		if err == nil || !strings.Contains(err.Error(), "何も変えていない") || strings.ReplaceAll(treeContent(t, etc), etc, "") != orig {
			t.Fatalf("有効でないものの名前の変更、%d 番目が失敗: %v (%s)", n, err, profNames(t, etc))
		}
	}
}

// add-profile は、置いたプロファイルの名前を profiles/ ごとディスクへ送れなければ、取り除いて失敗する
// (足したプロファイルは、あとで switch が active の参照先にする)。
func TestAddProfileSyncFailure(t *testing.T) {
	me := uint32(os.Geteuid())
	etc, _ := confFixture(t, config.RoleInitiator)
	good := profileJSON(t, config.RoleResponder, nil)
	orig := treeContent(t, etc)
	for n, op := range []string{"link profiles/office.json", "syncdir profiles"} {
		fr, err, _ := withFaults(t, etc, 0, []int{n + 1}, func() error { return addProfile(etc, me, "office", good) })
		if err == nil || !errors.Is(err, errInjected) || !strings.Contains(err.Error(), "何も変えていない") || fr.ops[len(fr.ops)-1] != op+" !" {
			t.Fatalf("%s が失敗する: %v (%q)", op, err, fr.ops)
		}
		if got := treeContent(t, etc); got != orig {
			t.Fatalf("%s が失敗する: 何か変えた (%s)", op, profNames(t, etc))
		}
	}
	fr, err, _ := withFaults(t, etc, 0, nil, func() error { return addProfile(etc, me, "office", good) })
	if err != nil || !reflect.DeepEqual(fr.ops, []string{"link profiles/office.json", "syncdir profiles"}) {
		t.Fatalf("足せない、または操作の並びが違う: %v (%q)", err, fr.ops)
	}
	if _, err := config.LoadProfile(etc, "office"); err != nil {
		t.Fatal(err)
	}
}

// プロファイルの JSON は、項目の重複と、明示的な null を断る (add-profile の入口でも、置いてあるものの読み込みでも)。
func TestProfileStrictJSON(t *testing.T) {
	me := uint32(os.Geteuid())
	etc, _ := confFixture(t, config.RoleInitiator)
	valid := profileJSON(t, config.RoleInitiator, nil)
	key := config.EncodeKey(bytes.Repeat([]byte{0x42}, 32))
	withField := func(field string) []byte { return append([]byte("{"+field+","), valid[1:]...) }
	snap := dirSnap(t, etc)
	for what, c := range map[string]struct {
		raw  []byte
		word string
	}{
		"役割の重複 (先が responder、あとが initiator)": {withField(`"role":"responder"`), "重複"},
		"同じ値の重複":         {withField(`"role":"initiator"`), "重複"},
		"大文字と小文字だけが違う重複": {withField(`"ROLE":"initiator"`), "重複"},
		"事前共有鍵の重複":       {withField(`"psk":"` + key + `"`), "重複"},
		"省ける項目が null":    {withField(`"mtu":null`), "null"},
		"時間が null":       {withField(`"rekey_sec":null`), "null"},
		"待ち受けが null":     {withField(`"listen":null`), "null"},
		"接続先が null":      {bytes.Replace(valid, []byte(`["192.0.2.9:47800","peer.example:47800"]`), []byte(`null`), 1), "null"},
		"接続先の要素が null":   {bytes.Replace(valid, []byte(`"192.0.2.9:47800"`), []byte(`null`), 1), "null"},
		"全体が null":       {[]byte("null"), "null"},
	} {
		if bytes.Equal(c.raw, valid) {
			t.Fatalf("前提: %s の入力を作れていない", what)
		}
		err := addProfile(etc, me, "office", c.raw)
		if err == nil || !errors.Is(err, errUsage) || !strings.Contains(err.Error(), c.word) || !strings.Contains(err.Error(), "何も変えていない") {
			t.Errorf("%s: 受理した、またはエラーが違う: %v", what, err)
			os.Remove(config.ProfilePath(etc, "office"))
			continue
		}
		if strings.Contains(err.Error(), key) || len(err.Error()) > 400 {
			t.Errorf("%s: エラー文が長い、または鍵の値を含む", what)
		}
		if got := dirSnap(t, etc); got != snap {
			t.Fatalf("%s: 何か変えた", what)
		}
	}
	if err := addProfile(etc, me, "office", valid); err != nil {
		t.Fatalf("重複も null も無い内容を断った: %v", err)
	}
	// 置いてあるプロファイル・machine.json に重複や null があれば、serve の読み込みも断る (片方の値を黙って採らない)
	prof := config.ProfilePath(etc, config.DefaultProfile)
	raw := mustRead(t, prof)
	for what, b := range map[string][]byte{
		"重複":   append([]byte(`{"role":"responder",`), bytes.TrimLeft(raw, "{")...),
		"null": append([]byte(`{"mtu":null,`), bytes.TrimLeft(raw, "{")...),
	} {
		os.WriteFile(prof, b, 0o600)
		if _, err := config.LoadActive(etc); err == nil || !strings.Contains(err.Error(), what) {
			t.Fatalf("プロファイルに%s: 読み込みが通った、またはエラーが違う: %v", what, err)
		}
		if _, err := setConfig(etc, me, setEndpoints("x.example:1")); err == nil || !strings.Contains(err.Error(), "何も変えていない") {
			t.Fatalf("プロファイルに%s: set-endpoints が書き換えた: %v", what, err)
		}
	}
	os.WriteFile(prof, raw, 0o600)
	mpath := filepath.Join(etc, config.MachineName)
	mraw := mustRead(t, mpath)
	for what, b := range map[string][]byte{
		"重複":   append([]byte(`{"host_if":"feth1",`), bytes.TrimLeft(mraw, "{")...),
		"null": []byte(`{"host_if":null,"carrier_if":"feth1200"}`),
	} {
		os.WriteFile(mpath, b, 0o600)
		if _, err := config.LoadActive(etc); err == nil || !strings.Contains(err.Error(), what) {
			t.Fatalf("machine.json に%s: 読み込みが通った、またはエラーが違う: %v", what, err)
		}
	}
	os.WriteFile(mpath, mraw, 0o600)
	if _, err := config.LoadActive(etc); err != nil {
		t.Fatalf("元に戻したのに読めない: %v", err)
	}
}
