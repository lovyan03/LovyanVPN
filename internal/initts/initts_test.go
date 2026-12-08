package initts

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestSaveLoad(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if _, err := Load(path); !os.IsNotExist(err) {
		t.Fatalf("無いファイルの読み込み: %v", err)
	}
	for _, v := range []uint64{1, 1763337600_000000000, ^uint64(0)} {
		if err := Save(path, v); err != nil {
			t.Fatal(err)
		}
		got, err := Load(path)
		if err != nil || got != v {
			t.Fatalf("got=%d err=%v want=%d", got, err, v)
		}
	}
	// 一時ファイルを残さない・権限は所有者だけ
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != FileName {
		t.Fatalf("余計なものが残っている: %v", ents)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("権限 %04o", st.Mode().Perm())
	}
}

func TestLoadCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	for _, body := range []string{
		"", "123\n", "ownvpn-init-ts v1 \n", "ownvpn-init-ts v1 12", "ownvpn-init-ts v1 -5\n",
		"ownvpn-init-ts v1 12x\n", "ownvpn-init-ts v2 12\n", "ownvpn-init-ts v1 99999999999999999999999\n", "ownvpn-init-ts v1 1\n2\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if v, err := Load(path); !errors.Is(err, ErrCorrupt) {
			t.Fatalf("%q を壊れていると判定しない: v=%d err=%v", body, v, err)
		}
	}
}

// 正しい形式より長いファイルは、先頭が正しい形式に見えても読み込まない (超えた分を切り捨てて読まない)。
func TestLoadRejectsOversized(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	zeros := strings.Repeat("0", 20)
	for _, body := range []string{
		magic + " " + zeros + "7\ntrailing garbage", // 先頭 0 で桁を増やし、上限の位置に改行を置いたもの + 後続のデータ
		magic + " " + zeros + "7\n",                 // 後続なしでも、上限より長ければ拒否
		magic + " 18446744073709551615\n" + "x",     // 最大値 (上限ちょうどの長さ) + 1 バイト
		magic + " 7\n" + strings.Repeat("x", 4096),
	} {
		if len(body) <= maxLen {
			t.Fatalf("試験の前提: %q は上限 %d 以下", body, maxLen)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if v, err := Load(path); !errors.Is(err, ErrCorrupt) || v != 0 {
			t.Fatalf("長すぎるファイル (%d バイト) を読み込んだ: v=%d err=%v", len(body), v, err)
		}
	}
	// 上限ちょうどの長さ (最大値) は読める
	if err := os.WriteFile(path, []byte(magic+" 18446744073709551615\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := Load(path); err != nil || v != ^uint64(0) {
		t.Fatalf("上限ちょうどの長さ: v=%d err=%v", v, err)
	}
}

// 置き換えに失敗したら、前の値が残る (書きかけにならない)。
func TestSaveFailureKeepsOldValue(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root はディレクトリの権限で止まらない")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := Save(path, 42); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o500); err != nil { // 一時ファイルを作れない状態
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	if err := Save(path, 43); err == nil {
		t.Fatal("失敗しない")
	}
	if v, err := Load(path); err != nil || v != 42 {
		t.Fatalf("前の値が残っていない: v=%d err=%v", v, err)
	}
}

// onlyState は、ディレクトリに残っているのが want の名前だけであることを確かめる (Save が一時ファイルを残していない)。
func onlyState(t *testing.T, dir string, want ...string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range ents {
		got = append(got, e.Name())
	}
	sort.Strings(got)
	sort.Strings(want)
	if !slices.Equal(got, want) {
		t.Fatalf("ディレクトリの中身 %v、期待 %v", got, want)
	}
}

// ① 以前の版が使っていた固定名の一時ファイル (path+".tmp") が symlink でも、その先を書き換えない。symlink 自体にも
// 触れない (使わない・たどらない・消さない)。
func TestSaveDoesNotFollowStaleTmpSymlink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	victim := filepath.Join(t.TempDir(), "unrelated.txt") // 管理ディレクトリの外にある、関係のないファイル
	if err := os.WriteFile(victim, []byte("unrelated\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, 123); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "unrelated\n" {
		t.Fatalf("symlink の先を書き換えた: %q", b)
	}
	if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("状態ファイルが通常ファイル・0600 でない: %+v err=%v", st, err)
	}
	if v, err := Load(path); err != nil || v != 123 {
		t.Fatalf("v=%d err=%v", v, err)
	}
	if dst, err := os.Readlink(path + ".tmp"); err != nil || dst != victim {
		t.Fatalf("残っていた symlink に触れた: %q err=%v", dst, err)
	}
	onlyState(t, dir, FileName, FileName+".tmp")
}

// ② 固定名の一時ファイルが 0644 の通常ファイルで残っていても、状態ファイルは 0600 になる (残っていたファイルを使わない)。
func TestSaveIgnoresStaleTmpFileMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path+".tmp", []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path+".tmp", 0o644); err != nil { // umask に左右されないように
		t.Fatal(err)
	}
	for _, v := range []uint64{7, 8} { // 新規の作成と、置き換えの両方
		if err := Save(path, v); err != nil {
			t.Fatal(err)
		}
		if st, err := os.Lstat(path); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
			t.Fatalf("状態ファイルが通常ファイル・0600 でない: %+v err=%v", st, err)
		}
	}
	if b, _ := os.ReadFile(path + ".tmp"); string(b) != "stale" {
		t.Fatalf("残っていた一時ファイルを書き換えた: %q", b)
	}
	onlyState(t, dir, FileName, FileName+".tmp")
}

// ③ 同じプロセスの中で Save が重なっても、ファイルは壊れず、最大値が残る (あとから来た小さい値で戻らない)。
func TestConcurrentSaveKeepsMax(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	const workers, per = 8, 40
	const max = uint64(workers * per)
	stop := make(chan struct{})
	readerDone := make(chan error, 1)
	go func() { // 書いている間に読んでも、書きかけ・戻った値が見えない
		var last uint64
		for {
			select {
			case <-stop:
				readerDone <- nil
				return
			default:
			}
			v, err := Load(path)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil || v < last {
				readerDone <- fmt.Errorf("書いている間の読み込み: v=%d (前 %d) err=%v", v, last, err)
				return
			}
			last = v
		}
	}()
	var wg sync.WaitGroup
	errs := make(chan error, workers*per)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			// 各 worker は、全体で 1..max を 1 回ずつ。偶数番の worker は大きい方から書く (最大値のあとに小さい値が来る)
			for k := 0; k < per; k++ {
				v := uint64(k*workers + w + 1)
				if w%2 == 0 {
					v = uint64((per-1-k)*workers + w + 1)
				}
				if err := Save(path, v); err != nil {
					errs <- err
				}
			}
		}(w)
	}
	wg.Wait()
	close(stop)
	if err := <-readerDone; err != nil {
		t.Fatal(err)
	}
	close(errs)
	for err := range errs {
		t.Fatalf("Save: %v", err)
	}
	if v, err := Load(path); err != nil || v != max {
		t.Fatalf("最大値が残っていない: v=%d err=%v want=%d", v, err, max)
	}
	if st, _ := os.Lstat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("権限 %04o", st.Mode().Perm())
	}
	onlyState(t, dir, FileName)
	// 小さい値・同じ値を書いても戻らない。大きい値では進む
	for _, c := range []struct{ save, want uint64 }{{1, max}, {max, max}, {max + 1, max + 1}} {
		if err := Save(path, c.save); err != nil {
			t.Fatal(err)
		}
		if v, err := Load(path); err != nil || v != c.want {
			t.Fatalf("Save(%d) のあと v=%d err=%v want=%d", c.save, v, err, c.want)
		}
	}
}

// ④ 状態ファイルが symlink・通常ファイル以外なら読み込まない (壊れている扱い)。symlink の先が正しい形式でも読まない。
func TestLoadRejectsSymlinkAndNonRegular(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	real := filepath.Join(t.TempDir(), "elsewhere.state")
	if err := os.WriteFile(real, []byte(magic+" 999\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}
	if v, err := Load(path); !errors.Is(err, ErrCorrupt) || v != 0 {
		t.Fatalf("symlink を読み込んだ: v=%d err=%v", v, err)
	}
	os.Remove(path)
	if err := os.Symlink(filepath.Join(dir, "nowhere"), path); err != nil { // 先が無い symlink も「無い」ではなく壊れている扱い
		t.Fatal(err)
	}
	if v, err := Load(path); !errors.Is(err, ErrCorrupt) || os.IsNotExist(err) || v != 0 {
		t.Fatalf("先の無い symlink: v=%d err=%v", v, err)
	}
	os.Remove(path)
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if v, err := Load(path); !errors.Is(err, ErrCorrupt) || v != 0 {
		t.Fatalf("ディレクトリ: v=%d err=%v", v, err)
	}
	os.Remove(path)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, err := Load(path); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrCorrupt) {
			t.Fatalf("FIFO: err=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("FIFO を開いたまま戻らない")
	}
	// symlink だった状態ファイルは、次の Save で通常ファイルに置き換わる (先は書き換えない)
	os.Remove(path)
	if err := os.Symlink(real, path); err != nil {
		t.Fatal(err)
	}
	if err := Save(path, 5); err != nil {
		t.Fatal(err)
	}
	if v, err := Load(path); err != nil || v != 5 {
		t.Fatalf("symlink を置き換えたあと v=%d err=%v", v, err)
	}
	if b, _ := os.ReadFile(real); string(b) != magic+" 999\n" {
		t.Fatalf("symlink の先を書き換えた: %q", b)
	}
}
