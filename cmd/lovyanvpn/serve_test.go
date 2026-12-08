package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/initts"
)

// realTemp は、checkManaged を通る場所 (途中に symlink も、グループ・他人が書けるディレクトリも無い) に一時ディレクトリを
// 作って返す。t.TempDir は使えない: macOS の一時ディレクトリは /var → /private/var の symlink を通る書き方で渡され、
// 環境によっては誰でも書ける /private/tmp の下になる (どちらも checkManaged が止める対象そのもの)。
// 利用者のキャッシュの場所 (~/Library/Caches) に作る。そこも条件を満たさない・書けない環境では、この試験を飛ばす。
func realTemp(t *testing.T) string {
	t.Helper()
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("管理下の場所の試験に使える一時ディレクトリが無い: %v", err)
	}
	if cache, err = filepath.EvalSymlinks(cache); err != nil {
		t.Skipf("管理下の場所の試験に使える一時ディレクトリが無い: %v", err)
	}
	d, err := os.MkdirTemp(cache, "lovyanvpn-test-")
	if err != nil {
		t.Skipf("管理下の場所の試験に使える一時ディレクトリを作れない: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	if err := checkManaged(d, uint32(os.Geteuid())); err != nil {
		t.Skipf("この環境の %s は管理下の場所の条件を満たさない: %v", d, err)
	}
	return d
}

func mkdir(t *testing.T, path string, mode os.FileMode) string {
	t.Helper()
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // umask に左右されないように
		t.Fatal(err)
	}
	return path
}

// 管理下の場所の検査: 途中の symlink・他人が書けるディレクトリ・広い権限・書き方の崩れたパスでは始めない。
func TestCheckManaged(t *testing.T) {
	me := uint32(os.Geteuid())
	base := realTemp(t)
	good := mkdir(t, filepath.Join(base, "good"), 0o700)
	if err := checkManaged(good, me); err != nil {
		t.Fatalf("正しい場所を拒否した: %v", err)
	}

	wide := mkdir(t, filepath.Join(base, "wide"), 0o750)
	link := filepath.Join(base, "link")
	if err := os.Symlink(good, link); err != nil {
		t.Fatal(err)
	}
	loose := mkdir(t, filepath.Join(base, "loose"), 0o770) // グループが書ける親
	under := mkdir(t, filepath.Join(loose, "etc"), 0o700)
	underTmp := mkdir(t, filepath.Join(mkdir(t, filepath.Join(base, "tmplike"), 0o777|os.ModeSticky), "etc"), 0o700)
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	viaLink := filepath.Join(link, "sub")
	mkdir(t, filepath.Join(good, "sub"), 0o700)
	for _, c := range []struct{ name, path, want string }{
		{"権限が 750", wide, "広すぎる"},
		{"最後の要素が symlink", link, "symlink"},
		{"途中の要素が symlink", viaLink, "symlink"},
		{"親をグループが書ける", under, "書ける"},
		{"親を誰でも書ける (sticky つき。/tmp と同じ)", underTmp, "書ける"},
		{"ディレクトリでない", file, "ディレクトリでない"},
		{"無い", filepath.Join(base, "none"), "調べられない"},
		{"相対パス", "etc", "絶対パス"},
		{".. を含む", good + "/../good", "絶対パス"},
		{"末尾の /", good + "/", "絶対パス"},
	} {
		if err := checkManaged(c.path, me); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s (%s) を通した、または理由が違う: %v", c.name, c.path, err)
		}
	}
	// 所有者が管理者でない: この利用者の持ち物を、別の uid を管理者として調べる (root の持ち物でもない)
	if me != 0 {
		if err := checkManaged(good, me+1); err == nil || !strings.Contains(err.Error(), "管理者でない") {
			t.Fatalf("所有者が管理者でない場所を通した: %v", err)
		}
	}
}

// 設定ディレクトリの中身の検査: symlink・ディレクトリ・広い権限のファイルが混ざっていたら始めない。
func TestCheckManagedFiles(t *testing.T) {
	me := uint32(os.Geteuid())
	dir := mkdir(t, filepath.Join(realTemp(t), "etc"), 0o700)
	write := func(name string, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	write("config.json", 0o600)
	write("private.key", 0o600)
	if err := checkManagedFiles(dir, me); err != nil {
		t.Fatalf("正しい中身を拒否した: %v", err)
	}
	pub := write("public.key", 0o644)
	if err := checkManagedFiles(dir, me); err == nil || !strings.Contains(err.Error(), "広すぎる") {
		t.Fatalf("権限 644 のファイルを通した: %v", err)
	}
	os.Remove(pub)
	// 600 と書いた保証に合わせる: 所有者だけの権限でも、実行できるファイル (700) は通さない
	exe := write("psk.key", 0o700)
	if err := checkManagedFiles(dir, me); err == nil || !strings.Contains(err.Error(), "広すぎる") {
		t.Fatalf("権限 700 のファイルを通した: %v", err)
	}
	os.Remove(exe)
	outside := filepath.Join(realTemp(t), "outside.key")
	if err := os.WriteFile(outside, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "psk.key")); err != nil {
		t.Fatal(err)
	}
	if err := checkManagedFiles(dir, me); err == nil || !strings.Contains(err.Error(), "通常ファイルでない") {
		t.Fatalf("symlink を通した: %v", err)
	}
	os.Remove(filepath.Join(dir, "psk.key"))
	mkdir(t, filepath.Join(dir, "sub"), 0o700)
	if err := checkManagedFiles(dir, me); err == nil || !strings.Contains(err.Error(), "通常ファイルでない") {
		t.Fatalf("ディレクトリを通した: %v", err)
	}
	os.Remove(filepath.Join(dir, "sub"))
	if me != 0 {
		if err := checkManagedFiles(dir, me+1); err == nil || !strings.Contains(err.Error(), "管理者") {
			t.Fatalf("所有者が管理者でないファイルを通した: %v", err)
		}
	}
}

// 記録のファイル: 上限を超えたら 1 世代だけ残して切り替える。symlink には書かない。権限は 600。
func TestServeLogRotates(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, serveLogName)
	l, err := openServeLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	line := func(tag string) []byte { return []byte(tag + strings.Repeat(".", 39) + "\n") } // 41 バイト
	for _, tag := range []string{"a", "b", "c", "d", "e"} {
		if _, err := l.Write(line(tag)); err != nil {
			t.Fatal(err)
		}
	}
	l.Close()
	cur, _ := os.ReadFile(path)
	old, _ := os.ReadFile(path + ".1")
	// 2 行 (82 バイト) で 1 ファイル: a b | c d | e。残るのは今のファイル (e) と 1 つ前 (c d)
	if !strings.HasPrefix(string(cur), "e") || strings.Count(string(cur), "\n") != 1 || !strings.HasPrefix(string(old), "c") || strings.Count(string(old), "\n") != 2 {
		t.Fatalf("切り替えの結果が違う: 今=%q 前=%q", cur, old)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 2 {
		t.Fatalf("残るのは 2 ファイルのはず: %v", ents)
	}
	if st, _ := os.Lstat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("権限 %04o", st.Mode().Perm())
	}
	// 開き直すと続きに書く (切り詰めない)
	l2, err := openServeLog(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	l2.Write([]byte("f\n"))
	l2.Close()
	if b, _ := os.ReadFile(path); !strings.HasPrefix(string(b), "e") || !strings.HasSuffix(string(b), "f\n") {
		t.Fatalf("開き直したら続きに書いていない: %q", b)
	}
	// symlink には書かない
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep\n"), 0o600)
	lp := filepath.Join(t.TempDir(), serveLogName)
	if err := os.Symlink(victim, lp); err != nil {
		t.Fatal(err)
	}
	if _, err := openServeLog(lp, 100); err == nil {
		t.Fatal("symlink を記録のファイルとして開いた")
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep\n" {
		t.Fatalf("symlink の先に書いた: %q", b)
	}
}

// 受理時刻の保存の成否: 成功と失敗を数え、最後の結果・今の状態・floor を持つ。
func TestInitTSTracker(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root はディレクトリの権限で止まらない")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, initts.FileName)
	var none initTSTracker
	if d := none.doc(); d.Applicable {
		t.Fatalf("initiator (未設定) が対象になっている: %+v", d)
	}
	if b, _ := json.Marshal(none.doc()); strings.Contains(string(b), "state") || strings.Contains(string(b), "floor") {
		t.Fatalf("対象外なのに項目が出ている: %s", b)
	}

	os.WriteFile(path, []byte("garbage"), 0o600)
	floor, state, _ := loadInitTS(path, time.Now())
	tr := &initTSTracker{}
	tr.start(path, state, floor)
	if d := tr.doc(); !d.Applicable || d.State != initTSCorrupt || d.LoadState != initTSCorrupt || d.FloorNS != "0" || d.FloorTime != "" || d.LastSave != "none" {
		t.Fatalf("壊れたファイルで始めた直後: %+v", d)
	}
	// 保存できない間は、失敗を数え、状態は劣化のまま
	os.Chmod(dir, 0o500)
	for k := 0; k < 3; k++ {
		if err := tr.save(1000); err == nil {
			t.Fatal("書けないディレクトリで保存が成功した")
		}
	}
	os.Chmod(dir, 0o700)
	if d := tr.doc(); d.State != initTSCorrupt || d.LastSave != "error" || d.LastSaveError == "" || d.LastSaveAt == "" || d.SaveErrorCount != 3 || d.SaveOKCount != 0 || d.FloorNS != "0" {
		t.Fatalf("保存に失敗したあと: %+v", d)
	}
	// 保存できたら ok に戻り、floor が進む。起動時の状態は変わらない
	const ts = uint64(1_800_000_000_000_000_000)
	if err := tr.save(ts); err != nil {
		t.Fatal(err)
	}
	d := tr.doc()
	if d.State != initTSOK || d.LoadState != initTSCorrupt || d.LastSave != "ok" || d.LastSaveError != "" || d.SaveOKCount != 1 || d.SaveErrorCount != 3 ||
		d.FloorNS != fmt.Sprint(ts) || d.FloorTime != time.Unix(0, int64(ts)).Format(time.RFC3339) {
		t.Fatalf("保存に成功したあと: %+v", d)
	}
	// 小さい値の保存は成功として数えるが、floor は下がらない
	if err := tr.save(5); err != nil {
		t.Fatal(err)
	}
	if d := tr.doc(); d.FloorNS != fmt.Sprint(ts) || d.SaveOKCount != 2 {
		t.Fatalf("小さい値のあと: %+v", d)
	}
	// 読み込みの状態の分類
	for _, c := range []struct {
		prep func()
		want string
	}{
		{func() { os.Remove(path) }, initTSNone},
		{func() { initts.Save(path, 7) }, initTSOK},
		{func() { os.Remove(path); os.Symlink(filepath.Join(dir, "x"), path) }, initTSCorrupt},
		{func() { os.Remove(path); os.WriteFile(path, []byte("ownvpn-init-ts v1 7\n"), 0o000) }, initTSUnreadable},
	} {
		c.prep()
		if _, state, msg := loadInitTS(path, time.Now()); state != c.want {
			t.Fatalf("状態 %q (期待 %q): %s", state, c.want, msg)
		}
	}
}

// 状態 JSON の読み書きと表示: 更新が止まっていれば「動いていない」と読む。symlink は読まない。
func TestStatusFileAndFormat(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, statusName)
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	age := int64(42)
	d := statusDoc{
		Schema: statusSchema, Version: "v", Src: "s", PID: 7, Role: "responder", State: "running",
		StartedAt: now.Add(-time.Hour).Format(time.RFC3339), UpdatedAt: now.Add(-2 * time.Second).Format(time.RFC3339Nano), IntervalSec: 5, UptimeSec: 3600,
		Established: true, Peer: "192.0.2.1:47800", SessionAgeSec: &age, HandshakesOK: 3, WakeCount: 2,
		HostIf: "feth1100", CarrierIf: "feth1200", Overlay: "10.99.1.1/24",
		InitTS: initTSDoc{Applicable: true, State: initTSOK, LoadState: initTSNone, FloorNS: "1800000000000000000", FloorTime: "2027-01-15T08:00:00Z", LastSave: "ok", LastSaveAt: "x", SaveOKCount: 4},
	}
	if err := writeStatus(path, d); err != nil {
		t.Fatal(err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("一時ファイルが残っている: %v", ents)
	}
	if st, _ := os.Lstat(path); st.Mode().Perm() != 0o600 {
		t.Fatalf("権限 %04o", st.Mode().Perm())
	}
	got, err := readStatus(path)
	if err != nil || got.Peer != d.Peer || *got.SessionAgeSec != 42 || got.InitTS.FloorNS != d.InitTS.FloorNS {
		t.Fatalf("読み戻し: %+v %v", got, err)
	}
	// floor は文字列で出す (数値だと 2^53 を超えて丸められる)
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), `"floor_ns": "1800000000000000000"`) || !strings.Contains(string(raw), `"session_age_sec": 42`) {
		t.Fatalf("JSON の形が違う:\n%s", raw)
	}
	text := formatStatus(got, now)
	for _, want := range []string{"接続中", "192.0.2.1:47800", "3 個目、できてから 42 秒", "2 回", "state=ok", "成功 4 / 失敗 0"} {
		if !strings.Contains(text, want) {
			t.Fatalf("表示に %q が無い:\n%s", want, text)
		}
	}
	if stale, _ := statusStale(got, now); stale {
		t.Fatal("2 秒前の更新を「止まっている」と読んだ")
	}
	// 間隔 5 秒 → 余裕は 20 秒。21 秒前は止まっている
	if stale, _ := statusStale(got, now.Add(19*time.Second)); !stale {
		t.Fatal("21 秒前の更新を「動いている」と読んだ")
	}
	if text := formatStatus(got, now.Add(time.Minute)); !strings.Contains(text, "更新が") || strings.Contains(text, "接続中") {
		t.Fatalf("更新が止まっているのに接続中と出した:\n%s", text)
	}
	// 劣化の表示
	got.InitTS.State, got.InitTS.LastSave, got.InitTS.LastSaveError, got.InitTS.SaveErrorCount = initTSCorrupt, "error", "permission denied", 9
	got.Established, got.SessionAgeSec, got.Peer = false, nil, ""
	text = formatStatus(got, now)
	for _, want := range []string{"未接続", "鍵世代", "なし", "state=corrupt", "劣化", "permission denied", "失敗 9"} {
		if !strings.Contains(text, want) {
			t.Fatalf("表示に %q が無い:\n%s", want, text)
		}
	}
	got.InitTS = initTSDoc{}
	if text := formatStatus(got, now); !strings.Contains(text, "対象外 (initiator)") {
		t.Fatalf("initiator の表示:\n%s", text)
	}
	// 鍵世代が無いときは null
	d.SessionAgeSec = nil
	writeStatus(path, d)
	if raw, _ := os.ReadFile(path); !strings.Contains(string(raw), `"session_age_sec": null`) {
		t.Fatalf("鍵世代なしが null になっていない:\n%s", raw)
	}
	// symlink・知らない版は読まない
	other := filepath.Join(t.TempDir(), "other.json")
	os.Rename(path, other)
	os.Symlink(other, path)
	if _, err := readStatus(path); err == nil {
		t.Fatal("symlink の状態 JSON を読んだ")
	}
	os.Remove(path)
	os.WriteFile(path, []byte(`{"schema": 99}`), 0o600)
	if _, err := readStatus(path); err == nil || !strings.Contains(err.Error(), "版") {
		t.Fatalf("知らない版を読んだ: %v", err)
	}
}

// 実物のバイナリで、常駐用の実行 (仮想版 vserve) を通す: 場所の検査 → 起動 → 状態 JSON → 停止 → 再起動 → 壊れた受理時刻。
// feth・BPF・root は使わない。serve との違いは「feth の代わりに仮想の相手」「回収をしない」「管理者 = 実行した利用者」だけ。
func TestServeVirtual(t *testing.T) {
	base := realTemp(t)
	etc, varDir, id := filepath.Join(base, "etc"), mkdir(t, filepath.Join(base, "var"), 0o700), filepath.Join(base, "i")
	do := func(wantRC int, args ...string) string {
		t.Helper()
		out, rc := run(t, args...)
		if rc != wantRC {
			t.Fatalf("%v: rc=%d want %d\n%s", args, rc, wantRC, out)
		}
		return out
	}
	do(0, "keygen", "-dir", etc, "-role", "responder", "-psk")
	do(0, "keygen", "-dir", id, "-role", "initiator")
	psk, err := os.ReadFile(filepath.Join(etc, config.PSKName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(id, config.PSKName), psk, 0o600); err != nil {
		t.Fatal(err)
	}
	port := freeUDPPort(t)
	ep := fmt.Sprintf("127.0.0.1:%d", port)
	do(0, "setpeer", "-dir", etc, "-pub", strings.TrimSpace(do(0, "pubkey", "-dir", id)))
	do(0, "setpeer", "-dir", id, "-pub", strings.TrimSpace(do(0, "pubkey", "-dir", etc)), "-endpoint", ep)
	do(0, "tune", "-dir", etc, "-listen", ep)
	do(0, "tune", "-dir", id, "-keepalive", "1", "-dead", "1")
	serveArgs := []string{"vserve", "-etc", etc, "-var", varDir, "-status-interval", "200ms", "-stats-interval", "500ms"}

	// --- 始めない場合 (どれも、状態ディレクトリに何も書かない)
	// keygen が作る public.key は 644。設定ディレクトリの中身は 600 にそろえる (install.sh がそうする)
	if out := do(2, serveArgs...); !strings.Contains(out, "始めない") || !strings.Contains(out, config.PublicKeyName) {
		t.Fatalf("権限 644 のファイルがある設定ディレクトリ:\n%s", out)
	}
	os.Chmod(filepath.Join(etc, config.PublicKeyName), 0o600)
	// 設定をプロファイル方式へ移す (install.sh がそうする。移行前の形で始めないことは TestServeActiveErrors)
	do(0, "migrate-profiles", "-etc", etc)
	os.Chmod(varDir, 0o750)
	if out := do(2, serveArgs...); !strings.Contains(out, "始めない") || !strings.Contains(out, "広すぎる") {
		t.Fatalf("権限 750 の状態ディレクトリ:\n%s", out)
	}
	os.Chmod(varDir, 0o700)
	if out := do(2, "vserve", "-etc", etc, "-var", etc); !strings.Contains(out, "別にする") {
		t.Fatalf("設定と状態が同じディレクトリ:\n%s", out)
	}
	linked := filepath.Join(base, "etc-link")
	os.Symlink(etc, linked)
	if out := do(2, "vserve", "-etc", linked, "-var", varDir); !strings.Contains(out, "symlink") {
		t.Fatalf("symlink の設定ディレクトリ:\n%s", out)
	}
	do(2, "vserve", "-etc", etc)
	if os.Geteuid() != 0 {
		if out := do(2, "serve", "-etc", etc, "-var", varDir); !strings.Contains(out, "root で実行する") {
			t.Fatalf("root でない serve:\n%s", out)
		}
	}
	// -check は検査と読み込みだけ (何も書かない)
	if out := do(0, append(serveArgs, "-check")...); !strings.Contains(out, "check=ok role=responder") {
		t.Fatalf("-check:\n%s", out)
	}
	if ents, _ := os.ReadDir(varDir); len(ents) != 0 {
		t.Fatalf("始めなかったのに、状態ディレクトリに何か書いた: %v", ents)
	}
	if out := do(4, "status", "-var", varDir); !strings.Contains(out, "不明") {
		t.Fatalf("状態 JSON が無いときの status:\n%s", out)
	}

	// --- 起動
	statusPath, logPath, statePath := filepath.Join(varDir, statusName), filepath.Join(varDir, serveLogName), filepath.Join(varDir, initts.FileName)
	status := func() *statusDoc {
		d, err := readStatus(statusPath)
		if err != nil {
			return &statusDoc{}
		}
		return d
	}
	logText := func() string { b, _ := os.ReadFile(logPath); return string(b) }
	s := start(t, serveArgs...)
	waitUntil(t, "状態 JSON (未接続)", 5*time.Second, func() bool { return status().State == "running" }, s)
	if d := status(); d.Established || d.Peer != "" || d.SessionAgeSec != nil || d.InitTS.State != initTSNone || d.InitTS.LastSave != "none" || d.Role != "responder" || d.Version != version {
		t.Fatalf("相手が来る前の状態: %+v", d)
	}
	if out := do(1, "status", "-var", varDir); !strings.Contains(out, "未接続") {
		t.Fatalf("未接続のときの status:\n%s", out)
	}
	i := start(t, "vpeer", "-dir", id)
	waitUntil(t, "接続と受理時刻の保存", 8*time.Second, func() bool {
		d := status()
		return d.Established && d.InitTS.LastSave == "ok"
	}, s, i)
	d := status()
	saved, err := initts.Load(statePath)
	if err != nil || saved == 0 || d.InitTS.FloorNS != fmt.Sprint(saved) || d.InitTS.State != initTSOK || d.InitTS.LoadState != initTSNone ||
		d.InitTS.SaveOKCount == 0 || d.InitTS.SaveErrorCount != 0 || d.InitTS.Path != statePath {
		t.Fatalf("受理時刻の状態: %+v (ファイル %d %v)", d.InitTS, saved, err)
	}
	if !strings.HasPrefix(d.Peer, "127.0.0.1:") || d.SessionAgeSec == nil || d.HandshakesOK != 1 || d.WakeCount != 0 || d.PID != s.cmd.Process.Pid || d.Overlay != "10.99.1.1/24" {
		t.Fatalf("接続後の状態: %+v", d)
	}
	if out := do(0, "status", "-var", varDir); !strings.Contains(out, "接続中") || !strings.Contains(out, "state=ok") {
		t.Fatalf("接続中の status:\n%s", out)
	}
	if out := do(0, "status", "-var", varDir, "-json"); !strings.Contains(out, `"established": true`) {
		t.Fatalf("status -json:\n%s", out)
	}
	// サービスの実際の状態との突き合わせ: 0 は、動いているプロセスが状態 JSON を書いた本人のときだけ
	do(0, "status", "-var", varDir, "-launchd", fmt.Sprintf("running:%d", s.cmd.Process.Pid))
	if out := do(3, "status", "-var", varDir, "-launchd", "notrunning"); !strings.Contains(out, "接続中") || !strings.Contains(out, "launchd の上ではサービスが動いていない") {
		t.Fatalf("launchd では動いていないときの status:\n%s", out)
	}
	if out := do(4, "status", "-var", varDir, "-launchd", fmt.Sprintf("running:%d", s.cmd.Process.Pid+1)); !strings.Contains(out, "状態 JSON を書いたのは") {
		t.Fatalf("別の pid が動いているときの status:\n%s", out)
	}
	do(2, "status", "-var", varDir, "-launchd", "bogus")

	// 同じ状態ディレクトリを使う 2 つ目は、記録にも状態にも触れずに終わる (feth の名前によらない。vserve も同じ)
	logBefore, statusBefore := logText(), status()
	if out := do(1, serveArgs...); !strings.Contains(out, "同じ状態ディレクトリを使う実行が既に動いている") {
		t.Fatalf("2 つ目の vserve:\n%s", out)
	}
	if n := strings.Count(logText(), "vserve 開始"); n != 1 || !strings.HasPrefix(logText(), logBefore) {
		t.Fatalf("2 つ目が記録に書いた (開始の行 %d 個):\n%s", n, logText())
	}
	if d := status(); d.PID != statusBefore.PID || d.StartedAt != statusBefore.StartedAt {
		t.Fatalf("2 つ目が状態 JSON を書いた: %+v", d)
	}
	// 受理時刻は状態ディレクトリに置く。設定ディレクトリには何も足さない
	if _, err := os.Stat(filepath.Join(etc, initts.FileName)); !os.IsNotExist(err) {
		t.Fatal("設定ディレクトリに受理時刻のファイルを書いた")
	}
	// 記録はファイルへ (日付つき)。標準出力には出さない。状態ディレクトリのファイルは 600
	waitUntil(t, "記録の stats 行", 3*time.Second, func() bool { return strings.Contains(logText(), " stats ") }, s)
	first := strings.SplitN(logText(), "\n", 2)[0]
	if _, err := time.Parse("2006-01-02 15:04:05.000", first[:min(23, len(first))]); err != nil || !strings.Contains(first, "vserve 開始 version="+version) {
		t.Fatalf("記録の最初の行: %q (%v)", first, err)
	}
	if out := s.out.String(); out != "" {
		t.Fatalf("標準出力に出した:\n%s", out)
	}
	for _, p := range []string{statusPath, logPath, statePath, filepath.Join(varDir, lockName)} {
		if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
			t.Fatalf("%s が通常ファイル・600 でない: %v", p, err)
		}
	}

	// --- 停止 (SIGTERM): 片付けて 0 で終わり、状態 JSON は stopped
	if rc := s.stop(t); rc != 0 {
		t.Fatalf("終了コード %d\n%s", rc, logText())
	}
	if d := status(); d.State != "stopped" || d.Established {
		t.Fatalf("停止後の状態: %+v", d)
	}
	if out := do(3, "status", "-var", varDir); !strings.Contains(out, "停止") {
		t.Fatalf("停止後の status:\n%s", out)
	}
	if !strings.Contains(logText(), "vserve 終了 rc=0") {
		t.Fatalf("記録に終了が出ていない:\n%s", logText())
	}

	// --- 再起動: 受理時刻を読み込み、相手 (動かしたまま) が繋ぎ直す
	s2 := start(t, serveArgs...)
	waitUntil(t, "再起動後の接続", 15*time.Second, func() bool {
		d := status()
		return d.PID == s2.cmd.Process.Pid && d.Established && d.InitTS.LastSave == "ok"
	}, s2, i)
	if d := status(); d.InitTS.LoadState != initTSOK || d.InitTS.State != initTSOK || d.InitTS.FloorNS == fmt.Sprint(saved) {
		t.Fatalf("再起動後の受理時刻 (読み込めて、値が進んでいるはず): %+v", d.InitTS)
	}
	if !strings.Contains(logText(), "init_ts state=loaded") {
		t.Fatalf("再起動の記録に読み込みが出ていない:\n%s", logText())
	}
	s2.stop(t)

	// --- 受理時刻のファイルが壊れている: 始めるが、状態に劣化として出す。次に受理したら ok に戻る
	if err := os.WriteFile(statePath, []byte("garbage"), 0o600); err != nil {
		t.Fatal(err)
	}
	s3 := start(t, serveArgs...)
	waitUntil(t, "壊れた受理時刻での起動", 5*time.Second, func() bool {
		d := status()
		return d.PID == s3.cmd.Process.Pid && d.State == "running" && d.InitTS.LoadState == initTSCorrupt
	}, s3)
	waitUntil(t, "受理して ok に戻る", 15*time.Second, func() bool {
		d := status()
		return d.Established && d.InitTS.State == initTSOK && d.InitTS.LoadState == initTSCorrupt
	}, s3, i)
	// 更新が止まった状態 JSON (片付けなしで終わった場合) は「動いていない」と読む
	s3.cmd.Process.Kill()
	s3.cmd.Wait()
	if d := status(); d.State != "running" {
		t.Fatalf("強制終了のあとは、最後に書いた running のままのはず: %+v", d)
	}
	waitUntil(t, "更新が止まったことの検出", 10*time.Second, func() bool { _, rc := run(t, "status", "-var", varDir); return rc == 3 })
	i.stop(t)

	// どの出力・ファイルにも秘密鍵・事前共有鍵の値が現れない
	raw, _ := os.ReadFile(statusPath)
	text := logText() + string(raw) + s.out.String() + s2.out.String() + s3.out.String()
	for _, f := range []string{filepath.Join(etc, config.PrivateKeyName), filepath.Join(etc, config.PSKName), filepath.Join(id, config.PrivateKeyName)} {
		if strings.Contains(text, secret(t, f)) {
			t.Fatalf("記録か状態 JSON に %s の値が現れた", filepath.Base(f))
		}
	}
}
