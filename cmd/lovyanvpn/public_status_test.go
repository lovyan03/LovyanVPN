package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"lovyanvpn/internal/config"
)

// 公開用の状態ファイルの項目 (許可リスト)。項目を足す・減らすときは、ここと README の表を一緒に直す。
// pubKeys は役割によらない項目。役割ごとに、設定からの 1 項目が加わる (pubKeysFor)。
var (
	pubKeys   = []string{"dataplane", "effective_mtu", "established", "handshakes_ok", "interval_sec", "mtu", "peer", "pid", "profile", "profiles", "role", "schema", "session_age_sec", "src", "state", "updated_at", "version", "wake_count"}
	pubDPKeys = []string{"read_error_count", "reattach_count", "reattach_fail_count", "state", "write_error_count", "write_state"}
)

// pubKeysFor は、その役割の公開用の状態ファイルに出る項目: initiator は endpoints、responder は listen が加わる。
func pubKeysFor(role string) []string {
	ks := append([]string{}, pubKeys...)
	switch role {
	case config.RoleInitiator:
		ks = append(ks, "endpoints")
	case config.RoleResponder:
		ks = append(ks, "listen")
	}
	sort.Strings(ks)
	return ks
}

func sortedKeys(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// fillMarks は、v の中の全ての文字列の項目に「MARK<項目の経路>」を、数値に 0 でない値を、真偽値に true を入れる
// (ポインタは実体を作る)。主の状態にあとから足した項目も、ここで印が付く。
func fillMarks(v reflect.Value, path string) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillMarks(v.Elem(), path)
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			fillMarks(v.Field(i), path+"."+v.Type().Field(i).Name)
		}
	case reflect.String:
		v.SetString("MARK" + path)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(7)
	case reflect.Uint64:
		v.SetUint(7)
	case reflect.Float64:
		v.SetFloat(7)
	case reflect.Slice: // 文字列の一覧 (設定の endpoints)
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		for i := 0; i < 2; i++ {
			fillMarks(v.Index(i), fmt.Sprintf("%s[%d]", path, i))
		}
	default:
		panic("fillMarks: 知らない型 " + v.Kind().String() + " (" + path + ")")
	}
}

// 公開用の内容は許可リスト: 主の状態の全ての項目に印を入れても、出てくるのは決めた項目と、決めた項目の値だけ。
func TestPublicStatusAllowlist(t *testing.T) {
	var d statusDoc
	fillMarks(reflect.ValueOf(&d).Elem(), "")
	d.Peers = nil // ピア項目は TestServeVirtualPublic で実際の responder を使って検査する
	// 設定の側も、全ての項目に印を入れて渡す。役割が initiator でも responder でもなければ、設定の項目は 1 つも出ない
	var cf config.File
	fillMarks(reflect.ValueOf(&cf).Elem(), ".Config")
	b, err := json.MarshalIndent(publicStatus(&d, &cf), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	if got := sortedKeys(m); !reflect.DeepEqual(got, pubKeys) {
		t.Fatalf("項目が許可リストと違う:\n got %v\nwant %v", got, pubKeys)
	}
	if got := sortedKeys(m["dataplane"].(map[string]any)); !reflect.DeepEqual(got, pubDPKeys) {
		t.Fatalf("dataplane の項目が許可リストと違う:\n got %v\nwant %v", got, pubDPKeys)
	}
	// 出てよい文字列の値は、これだけ (受理時刻・場所・インターフェース・失敗の理由・stats・起動時刻は出ない)。
	// プロファイルは名前だけ (使っているもの 1 つと、在るものの一覧)
	allowed := map[string]bool{
		"MARK.Version": true, "MARK.Src": true, "MARK.Role": true, "MARK.State": true, "MARK.UpdatedAt": true, "MARK.Peer": true,
		"MARK.DataPlane.State": true, "MARK.DataPlane.WriteState": true,
		"MARK.Profile": true, "MARK.Profiles[0]": true, "MARK.Profiles[1]": true,
	}
	seen := 0
	for _, f := range strings.FieldsFunc(string(b), func(r rune) bool { return r == '"' }) {
		if !strings.HasPrefix(f, "MARK") {
			continue
		}
		if !allowed[f] {
			t.Errorf("許可していない項目の値が出た: %s", f)
		}
		seen++
	}
	if seen != len(allowed) {
		t.Errorf("出るはずの値が %d 個 (期待 %d):\n%s", seen, len(allowed), b)
	}
	for _, word := range []string{"InitTS", "Log", "Stats", "CleanupError", "HostIf", "CarrierIf", "Overlay", "StartedAt", "LastError", "FailReason", "Device", "AttachedAt"} {
		if strings.Contains(string(b), "MARK."+word) || strings.Contains(string(b), "."+word+"\"") {
			t.Errorf("%s の値が出た:\n%s", word, b)
		}
	}
	if m["schema"].(float64) != publicStatusSchema || m["pid"].(float64) != 7 || m["session_age_sec"].(float64) != 7 {
		t.Fatalf("値: %v", m)
	}

	// 鍵世代もデータ面も無い内容: session_age_sec は null、dataplane は出ない (主と同じ表し方)。設定を渡さなければ、
	// 設定の項目も出ない
	b, _ = json.Marshal(publicStatus(&statusDoc{State: stateStopped}, nil))
	if s := string(b); !strings.Contains(s, `"session_age_sec":null`) || strings.Contains(s, "dataplane") || !strings.Contains(s, `"state":"stopped"`) ||
		strings.Contains(s, "endpoints") || strings.Contains(s, "listen") {
		t.Fatalf("空の内容: %s", s)
	}
}

// 設定からの項目は、役割に合う 1 つだけ: initiator は endpoints (設定の文字列のまま・順序も同じ)、responder は listen。
// 設定のほかの項目 (鍵のファイル名・相手の公開鍵・インターフェース・トンネル内のアドレス・時間) は、どちらの役割でも出ない。
func TestPublicStatusConfigItems(t *testing.T) {
	for _, role := range []string{config.RoleInitiator, config.RoleResponder} {
		var d statusDoc
		fillMarks(reflect.ValueOf(&d).Elem(), "")
		d.Peers = nil
		var cf config.File
		fillMarks(reflect.ValueOf(&cf).Elem(), ".Config")
		cf.Role = role
		b, err := json.MarshalIndent(publicStatus(&d, &cf), "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}
		if got := sortedKeys(m); !reflect.DeepEqual(got, pubKeysFor(role)) {
			t.Fatalf("%s: 項目が許可リストと違う:\n got %v\nwant %v", role, got, pubKeysFor(role))
		}
		want := map[string]bool{"MARK.Config.Listen": true}
		if role == config.RoleInitiator {
			want = map[string]bool{"MARK.Config.Endpoints[0]": true, "MARK.Config.Endpoints[1]": true}
			if got := m["endpoints"]; !reflect.DeepEqual(got, []any{"MARK.Config.Endpoints[0]", "MARK.Config.Endpoints[1]"}) {
				t.Fatalf("endpoints: %v", got)
			}
		} else if m["listen"] != "MARK.Config.Listen" {
			t.Fatalf("listen: %v", m["listen"])
		}
		seen := 0
		for _, f := range strings.FieldsFunc(string(b), func(r rune) bool { return r == '"' }) {
			if !strings.HasPrefix(f, "MARK.Config") {
				continue
			}
			if !want[f] {
				t.Errorf("%s: 許可していない設定の値が出た: %s", role, f)
			}
			seen++
		}
		if seen != len(want) {
			t.Errorf("%s: 出るはずの設定の値が %d 個 (期待 %d):\n%s", role, seen, len(want), b)
		}
		if m["schema"].(float64) != 1 {
			t.Fatalf("%s: 公開用の版は 1 のまま (項目を足しただけ): %v", role, m["schema"])
		}
	}
	// 公開した一覧は設定の写し: 書き換えても、設定の側は変わらない
	cf := config.File{Role: config.RoleInitiator, Endpoints: []string{"a.example:1", "b.example:2"}}
	p := publicStatus(&statusDoc{}, &cf)
	p.Endpoints[0] = "x"
	if cf.Endpoints[0] != "a.example:1" {
		t.Fatal("公開用の一覧が、設定の一覧と同じ配列を指している")
	}
	// 接続先が無い initiator (serve は始めないが、型としては) は、項目ごと出ない
	if b, _ := json.Marshal(publicStatus(&statusDoc{}, &config.File{Role: config.RoleInitiator})); strings.Contains(string(b), "endpoints") {
		t.Fatalf("空の一覧: %s", b)
	}
}

// 公開用の状態ファイルは 644 (umask によらない) で、置き換えで書く。一時ファイルを残さず、名前が symlink でも
// その先には書かない。
func TestWritePublicStatus(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pubStatusName)
	old := syscall.Umask(0o077)
	defer syscall.Umask(old)
	for i := 0; i < 3; i++ {
		if err := writePublicStatus(path, publicStatusDoc{Schema: publicStatusSchema, PID: i, State: stateRunning}); err != nil {
			t.Fatal(err)
		}
		st, err := os.Lstat(path)
		if err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != 0o644 {
			t.Fatalf("%d 回目: 通常ファイル・644 でない: %v %v", i, st.Mode(), err)
		}
	}
	b, _ := os.ReadFile(path)
	var d publicStatusDoc
	if err := json.Unmarshal(b, &d); err != nil || d.PID != 2 || !strings.HasSuffix(string(b), "}\n") {
		t.Fatalf("中身: %q (%v)", b, err)
	}
	// 名前が symlink になっていても、その先のファイルは書き換えない (名前ごと置き換える)
	target := filepath.Join(dir, "target")
	os.WriteFile(target, []byte("keep"), 0o600)
	os.Remove(path)
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if err := writePublicStatus(path, publicStatusDoc{PID: 9}); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(target); string(b) != "keep" {
		t.Fatalf("symlink の先を書き換えた: %q", b)
	}
	if st, _ := os.Lstat(path); !st.Mode().IsRegular() || st.Mode().Perm() != 0o644 {
		t.Fatalf("置き換えたあとが通常ファイル・644 でない: %v", st.Mode())
	}
	os.Remove(target)
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("一時ファイルが残った: %v", ents)
	}
	// 書けない場所: エラーを返し、何も残さない
	if err := writePublicStatus(filepath.Join(dir, "none", pubStatusName), publicStatusDoc{}); err == nil {
		t.Fatal("無いディレクトリへ書けた")
	}
	// 主の状態 JSON は 600 のまま (同じ置き換えの関数を通る)
	main := filepath.Join(dir, "main.json")
	syscall.Umask(0)
	if err := writeStatus(main, statusDoc{Schema: statusSchema}); err != nil {
		t.Fatal(err)
	}
	if st, _ := os.Lstat(main); st.Mode().Perm() != 0o600 {
		t.Fatalf("主の状態 JSON が 600 でない: %v", st.Mode())
	}
}

// statusWriter は、主の状態 JSON を書くたびに、同じ内容の抜粋を公開用にも書く。終了時の扱い (stopped / cleanup_failed)
// も同じ。片方が書けなくても、もう片方は書く。
func TestStatusWriterPublic(t *testing.T) {
	w, path := statusFixture(t)
	read := func(p string) (d publicStatusDoc) {
		t.Helper()
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(b, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	// pubPath が空: 公開用は書かない (従来と同じ)
	w.write(stateRunning, "")
	if ents, _ := os.ReadDir(filepath.Dir(path)); len(ents) == 0 {
		t.Fatal("主の状態 JSON を書いていない")
	}
	pubDir := t.TempDir()
	w.pubPath = filepath.Join(pubDir, pubStatusName)
	w.write(stateRunning, "")
	m, err := readStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	p := read(w.pubPath)
	if p.Schema != publicStatusSchema || p.State != stateRunning || p.PID != os.Getpid() || p.Version != version || p.Role != m.Role ||
		p.UpdatedAt != m.UpdatedAt || p.IntervalSec != m.IntervalSec || p.Established || p.SessionAgeSec != nil ||
		p.Listen != w.l.Listen || p.Listen == "" || p.Endpoints != nil {
		t.Fatalf("公開用: %+v\n主: %+v", p, m)
	}
	if _, err := time.Parse(time.RFC3339Nano, p.UpdatedAt); err != nil {
		t.Fatalf("更新時刻: %q", p.UpdatedAt)
	}
	// 片付けに失敗して終了: 状態は主と同じ cleanup_failed。理由の文は公開用に出さない
	w.finish(errors.New("SECRETREASON /some/path"))
	m, _ = readStatus(path)
	raw, _ := os.ReadFile(w.pubPath)
	if p := read(w.pubPath); p.State != stateCleanupFailed || m.State != stateCleanupFailed || p.UpdatedAt != m.UpdatedAt || strings.Contains(string(raw), "SECRETREASON") {
		t.Fatalf("片付けの失敗: %s", raw)
	}
	if !strings.Contains(m.CleanupError, "SECRETREASON") {
		t.Fatalf("主の側には理由が出るはず: %+v", m)
	}
	w.finish(nil)
	if p := read(w.pubPath); p.State != stateStopped || p.Established {
		t.Fatalf("停止: %+v", p)
	}
	// 主が書けなくても公開用は書く。公開用が書けなくても主は書く (どちらも止まらない)
	good := w.path
	w.path = filepath.Join(filepath.Dir(good), "none", statusName)
	w.write(stateRunning, "")
	if p := read(w.pubPath); p.State != stateRunning || w.errs != 1 || w.pubErrs != 0 {
		t.Fatalf("主が書けないとき: %+v errs=%d pubErrs=%d", p, w.errs, w.pubErrs)
	}
	w.path, w.pubPath = good, filepath.Join(pubDir, "none", pubStatusName)
	w.finish(nil)
	if m, _ := readStatus(path); m.State != stateStopped || w.pubErrs != 1 {
		t.Fatalf("公開用が書けないとき: %+v pubErrs=%d", m, w.pubErrs)
	}
}

// 公開ディレクトリの検査: 管理者だけが書ける実物のディレクトリ (755 でよい)。書ける利用者が居る場所・symlink は拒否する。
func TestCheckPublicDir(t *testing.T) {
	me := uint32(os.Geteuid())
	base := realTemp(t)
	pub := mkdir(t, filepath.Join(base, "pub"), 0o755)
	if err := checkPublicDir(pub, me); err != nil {
		t.Fatalf("755 の公開ディレクトリを拒否した: %v", err)
	}
	if err := checkManaged(pub, me); err == nil {
		t.Fatal("755 を、700 を求める検査が通した (公開ディレクトリは別の検査で扱う)")
	}
	for _, mode := range []os.FileMode{0o775, 0o757, 0o777} {
		os.Chmod(pub, mode)
		if err := checkPublicDir(pub, me); err == nil || !strings.Contains(err.Error(), "書ける") {
			t.Fatalf("権限 %04o を通した: %v", mode, err)
		}
	}
	os.Chmod(pub, 0o755)
	addACL(t, pub, "everyone allow add_file,delete_child")
	if err := checkPublicDir(pub, me); err == nil || !strings.Contains(err.Error(), "ACL") {
		t.Fatalf("書き込みを許す ACL を通した: %v", err)
	}
	clearACL(t, pub)
	link := filepath.Join(base, "pub-link")
	os.Symlink(pub, link)
	if err := checkPublicDir(link, me); err == nil {
		t.Fatal("symlink の公開ディレクトリを通した")
	}
	if err := checkPublicDir(filepath.Join(base, "none"), me); err == nil {
		t.Fatal("無い公開ディレクトリを通した")
	}
	if err := checkPublicDir("pub", me); err == nil {
		t.Fatal("相対パスを通した")
	}
	// 途中の要素を他人が書ける
	wide := mkdir(t, filepath.Join(base, "wide"), 0o777)
	inner := mkdir(t, filepath.Join(wide, "pub"), 0o755)
	if err := checkPublicDir(inner, me); err == nil {
		t.Fatal("誰でも書けるディレクトリの下を通した")
	}
	// 読み手に届くかどうかの注意: 途中に他人が通れない要素があれば、その要素を挙げる (base は 700)
	notes := strings.Join(publicReach(pub), "\n")
	if !strings.Contains(notes, base+" の権限 0700") || strings.Contains(notes, pub+" の権限") {
		t.Fatalf("注意: %q", notes)
	}
	os.Chmod(pub, 0o700)
	if notes := strings.Join(publicReach(pub), "\n"); !strings.Contains(notes, pub+" の権限 0700") {
		t.Fatalf("公開ディレクトリ自体が通れないときの注意: %q", notes)
	}
	if notes := publicReach("/"); len(notes) != 0 {
		t.Fatalf("/ の注意: %v", notes)
	}
}

// 実物のバイナリ (仮想版 vserve) で、公開用の状態ファイルを通す: -pub なしでは書かない → 場所の検査 → 起動 → 接続 →
// 停止 (stopped) → 強制終了 (古い running が残り、更新時刻で古さが分かる)。
func TestServeVirtualPublic(t *testing.T) {
	base := realTemp(t)
	etc, varDir, id := filepath.Join(base, "etc"), mkdir(t, filepath.Join(base, "var"), 0o700), filepath.Join(base, "i")
	pubDir := mkdir(t, filepath.Join(base, "pub"), 0o755)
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
	ep := fmt.Sprintf("127.0.0.1:%d", freeUDPPort(t))
	do(0, "setpeer", "-dir", etc, "-pub", strings.TrimSpace(do(0, "pubkey", "-dir", id)))
	do(0, "setpeer", "-dir", id, "-pub", strings.TrimSpace(do(0, "pubkey", "-dir", etc)), "-endpoint", ep)
	do(0, "tune", "-dir", etc, "-listen", ep)
	do(0, "tune", "-dir", id, "-keepalive", "1", "-dead", "1")
	os.Chmod(filepath.Join(etc, config.PublicKeyName), 0o600)
	do(0, "migrate-profiles", "-etc", etc)
	base0 := []string{"vserve", "-etc", etc, "-var", varDir, "-status-interval", "200ms", "-stats-interval", "500ms"}
	args := append(append([]string{}, base0...), "-pub", pubDir)
	pubPath, mainPath := filepath.Join(pubDir, pubStatusName), filepath.Join(varDir, statusName)
	pub := func() (d publicStatusDoc) {
		b, err := os.ReadFile(pubPath)
		if err == nil {
			json.Unmarshal(b, &d)
		}
		return d
	}
	empty := func(what string) {
		t.Helper()
		if ents, _ := os.ReadDir(pubDir); len(ents) != 0 {
			t.Fatalf("%s: 公開ディレクトリに何か書いた: %v", what, ents)
		}
	}

	// --- 始めない場合 (公開ディレクトリにも状態ディレクトリにも何も書かない)
	os.Chmod(pubDir, 0o775)
	if out := do(2, args...); !strings.Contains(out, "始めない") || !strings.Contains(out, "書ける") {
		t.Fatalf("グループが書ける公開ディレクトリ:\n%s", out)
	}
	os.Chmod(pubDir, 0o755)
	if out := do(2, append(append([]string{}, base0...), "-pub", varDir)...); !strings.Contains(out, "別にする") {
		t.Fatalf("公開ディレクトリが状態ディレクトリと同じ:\n%s", out)
	}
	if out := do(2, append(append([]string{}, base0...), "-pub", etc)...); !strings.Contains(out, "別にする") {
		t.Fatalf("公開ディレクトリが設定ディレクトリと同じ:\n%s", out)
	}
	if out := do(2, append(append([]string{}, base0...), "-pub", filepath.Join(base, "none"))...); !strings.Contains(out, "始めない") {
		t.Fatalf("無い公開ディレクトリ:\n%s", out)
	}
	link := filepath.Join(base, "pub-link")
	os.Symlink(pubDir, link)
	if out := do(2, append(append([]string{}, base0...), "-pub", link)...); !strings.Contains(out, "始めない") {
		t.Fatalf("symlink の公開ディレクトリ:\n%s", out)
	}
	// -check は、公開ディレクトリも検査して、何も書かない。途中に他人が通れない要素があることは注意として出す (始めはする)
	if out := do(0, append(append([]string{}, args...), "-check")...); !strings.Contains(out, "check=ok role=responder") || !strings.Contains(out, "pub="+pubDir) ||
		!strings.Contains(out, "注意: "+base+" の権限 0700") {
		t.Fatalf("-check:\n%s", out)
	}
	empty("-check")
	if ents, _ := os.ReadDir(varDir); len(ents) != 0 {
		t.Fatalf("始めなかったのに、状態ディレクトリに何か書いた: %v", ents)
	}

	// --- -pub なし: 公開用は書かない (従来の動作)
	s0 := start(t, base0...)
	waitUntil(t, "状態 JSON (-pub なし)", 5*time.Second, func() bool { d, err := readStatus(mainPath); return err == nil && d.State == "running" }, s0)
	s0.stop(t)
	empty("-pub なし")

	// --- 起動: 主と同じ間隔で書く。644 で、主の側は 600 のまま
	s := start(t, args...)
	waitUntil(t, "公開用の状態ファイル (未接続)", 5*time.Second, func() bool { return pub().State == "running" && pub().PID == s.cmd.Process.Pid }, s)
	if d := pub(); d.Schema != publicStatusSchema || d.Established || d.Peer != "" || d.SessionAgeSec != nil || d.Role != "responder" || d.Version != version ||
		d.IntervalSec != 0.2 || d.DataPlane == nil || d.DataPlane.State != dpOK || d.DataPlane.WriteState != dpOK || d.Listen != ep || d.Endpoints != nil {
		t.Fatalf("相手が来る前の公開用の状態: %+v", d)
	}
	for p, mode := range map[string]os.FileMode{pubPath: 0o644, mainPath: 0o600} {
		if st, err := os.Lstat(p); err != nil || !st.Mode().IsRegular() || st.Mode().Perm() != mode {
			t.Fatalf("%s が通常ファイル・%04o でない: %v", p, mode, err)
		}
	}
	i := start(t, "vpeer", "-dir", id)
	waitUntil(t, "接続", 8*time.Second, func() bool { return pub().Established }, s, i)
	d := pub()
	if !strings.HasPrefix(d.Peer, "127.0.0.1:") || d.SessionAgeSec == nil || d.HandshakesOK != 1 || d.WakeCount != 0 {
		t.Fatalf("接続後の公開用の状態: %+v", d)
	}
	// 更新時刻が進む
	waitUntil(t, "更新時刻が進む", 3*time.Second, func() bool { return pub().UpdatedAt != d.UpdatedAt }, s)
	// 項目は許可リストのとおり (実際に書かれたファイルで)
	raw, _ := os.ReadFile(pubPath)
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	want := append(pubKeysFor(config.RoleResponder), "peers")
	sort.Strings(want)
	if got := sortedKeys(m); !reflect.DeepEqual(got, want) {
		t.Fatalf("項目:\n got %v\nwant %v", got, want)
	}
	if len(d.Peers) != 1 || !d.Peers[0].Established || d.Peers[0].Endpoint != d.Peer {
		t.Fatal("旧単一ピアのトップレベルと peers が一致しない")
	}
	wantPeer := []string{"drop_overlay_source", "established", "handshakes_ok", "name", "peer", "session_age_sec", "wake_count"}
	if got := sortedKeys(m["peers"].([]any)[0].(map[string]any)); !reflect.DeepEqual(got, wantPeer) {
		t.Fatalf("peers の項目: got %v, want %v", got, wantPeer)
	}
	if bytes.Contains(raw, []byte(`"stats"`)) {
		t.Fatal("公開状態に stats がある")
	}
	if got := sortedKeys(m["dataplane"].(map[string]any)); !reflect.DeepEqual(got, pubDPKeys) {
		t.Fatalf("dataplane の項目:\n got %v\nwant %v", got, pubDPKeys)
	}
	// 主の状態 JSON にある、公開しない値 (受理時刻の floor・場所・トンネル内のアドレス) が現れない
	md, err := readStatus(mainPath)
	if err != nil || md.InitTS.FloorNS == "" || md.InitTS.FloorNS == "0" {
		t.Fatalf("主の状態 JSON: %+v (%v)", md, err)
	}
	if len(md.Peers) != 1 || !strings.Contains(md.Stats, "hs_ok=") || !strings.Contains(md.Peers[0].Stats, "hs_ok=") {
		t.Fatal("主の状態 JSON の stats が欠けている")
	}
	for _, v := range []string{md.InitTS.FloorNS, md.InitTS.Path, varDir, etc, "10.99.", md.HostIf, md.CarrierIf, "hs_ok=", "bpf_rx=", "udp_tx=", "roam=", "encrypt_ns=", "tx_thread_cpu_ns="} {
		if strings.Contains(string(raw), v) {
			t.Fatalf("公開用の状態ファイルに %q が現れた:\n%s", v, raw)
		}
	}
	// status は主の状態 JSON を読む (公開用のファイルの有無で変わらない)
	if out := do(0, "status", "-var", varDir); !strings.Contains(out, "接続中") {
		t.Fatalf("status:\n%s", out)
	}
	if out := do(4, "status", "-var", pubDir); !strings.Contains(out, "不明") {
		t.Fatalf("公開ディレクトリを status に渡した (版が違うので読めないはず):\n%s", out)
	}

	// --- 停止: 主と同じく stopped
	if rc := s.stop(t); rc != 0 {
		t.Fatalf("終了コード %d", rc)
	}
	md, _ = readStatus(mainPath)
	if d := pub(); d.State != "stopped" || d.Established || md.State != "stopped" || d.UpdatedAt != md.UpdatedAt {
		t.Fatalf("停止後: 公開用 %+v / 主 %+v", d, md)
	}
	if ents, _ := os.ReadDir(pubDir); len(ents) != 1 {
		t.Fatalf("公開ディレクトリに余計なものが残った: %v", ents)
	}

	// --- 強制終了: 最後に書いた running が残る。読み手は更新時刻の古さで判断する
	s2 := start(t, args...)
	waitUntil(t, "再起動後の公開用の状態", 15*time.Second, func() bool { return pub().PID == s2.cmd.Process.Pid && pub().State == "running" }, s2)
	s2.cmd.Process.Kill()
	s2.cmd.Wait()
	last := pub()
	time.Sleep(600 * time.Millisecond) // 間隔 (200ms) の 3 回分
	if d := pub(); d.State != "running" || d.UpdatedAt != last.UpdatedAt {
		t.Fatalf("強制終了のあと: %+v (直後 %+v)", d, last)
	}
	at, err := time.Parse(time.RFC3339Nano, last.UpdatedAt)
	if err != nil || time.Since(at) < 600*time.Millisecond {
		t.Fatalf("更新時刻から古さを読めない: %q (%v)", last.UpdatedAt, err)
	}
	i.stop(t)

	// 公開用の状態ファイルに秘密鍵・事前共有鍵の値が現れない
	raw2, _ := os.ReadFile(pubPath)
	for _, f := range []string{filepath.Join(etc, config.PrivateKeyName), filepath.Join(etc, config.PSKName), filepath.Join(id, config.PrivateKeyName)} {
		if sec := secret(t, f); strings.Contains(string(raw), sec) || strings.Contains(string(raw2), sec) {
			t.Fatalf("公開用の状態ファイルに %s の値が現れた", filepath.Base(f))
		}
	}
}

// 公開用の状態ファイルの書き手は、pubStatusMaxBytes を超える内容を書かない (SR-2 の歯止め)。前の内容がそのまま残り、
// 一時ファイルも残さない。上限ちょうどは書く。
func TestWritePublicStatusSizeGuard(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, pubStatusName)
	enc := func(d publicStatusDoc) int {
		b, err := json.MarshalIndent(d, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		return len(b) + 1
	}
	d := publicStatusDoc{Schema: publicStatusSchema, State: stateRunning}
	d.Peer = strings.Repeat("a", pubStatusMaxBytes-enc(d))
	if enc(d) != pubStatusMaxBytes {
		t.Fatalf("前提: 上限ちょうどの内容 (%d)", enc(d))
	}
	if err := writePublicStatus(path, d); err != nil {
		t.Fatalf("上限ちょうどを書けない: %v", err)
	}
	st0, err := os.Stat(path)
	if err != nil || st0.Size() != pubStatusMaxBytes {
		t.Fatalf("上限ちょうどの内容: %v", err)
	}
	before, _ := os.ReadFile(path)
	// 1 バイト超過と、レビューの再現 (接続先 7 万件 = 1 MiB 超)
	over := d
	over.Peer += "a"
	huge := publicStatusDoc{Schema: publicStatusSchema, State: stateRunning}
	for i := 0; i < 70000; i++ {
		huge.Endpoints = append(huge.Endpoints, fmt.Sprintf("h%05d:1", i))
	}
	if n := enc(huge); n <= 1<<20 {
		t.Fatalf("前提: 7 万件は 1 MiB を超える (%d)", n)
	}
	for what, x := range map[string]publicStatusDoc{"1 バイト超過": over, "接続先 7 万件": huge} {
		err := writePublicStatus(path, x)
		if err == nil || !strings.Contains(err.Error(), "大きすぎる") || len(err.Error()) > 300 {
			t.Fatalf("%s: 書いた、またはエラーが違う: %v", what, err)
		}
		st, _ := os.Stat(path)
		after, _ := os.ReadFile(path)
		if !os.SameFile(st0, st) || !bytes.Equal(before, after) {
			t.Fatalf("%s: 前の内容が残っていない", what)
		}
		if ents, _ := os.ReadDir(dir); len(ents) != 1 {
			t.Fatalf("%s: 一時ファイルが残った", what)
		}
	}
}
