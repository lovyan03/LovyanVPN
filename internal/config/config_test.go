package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func perm(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func read(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestKeygenAndLoad(t *testing.T) {
	base := t.TempDir()
	rd, id := filepath.Join(base, "r"), filepath.Join(base, "i")
	r, err := Keygen(rd, RoleResponder, true)
	if err != nil {
		t.Fatal(err)
	}
	i, err := Keygen(id, RoleInitiator, false)
	if err != nil {
		t.Fatal(err)
	}
	if !r.NewKey || !r.NewPSK || !r.NewConfig || !i.NewKey || i.NewPSK || i.PSKPresent {
		t.Fatalf("r=%+v i=%+v", r, i)
	}
	if perm(t, rd) != 0o700 || perm(t, filepath.Join(rd, PrivateKeyName)) != 0o600 ||
		perm(t, filepath.Join(rd, PSKName)) != 0o600 || perm(t, filepath.Join(rd, ConfigName)) != 0o600 {
		t.Fatal("権限が 700/600 でない")
	}
	priv, psk := read(t, filepath.Join(rd, PrivateKeyName)), read(t, filepath.Join(rd, PSKName))
	if r.PublicKey == priv || r.PublicKey != read(t, filepath.Join(rd, PublicKeyName)) || r.PublicKey == i.PublicKey {
		t.Fatal("公開鍵の扱いが正しくない")
	}
	// 設定ファイルには秘密鍵・事前共有鍵の値が入っていない
	cfg := read(t, filepath.Join(rd, ConfigName))
	if strings.Contains(cfg, priv) || strings.Contains(cfg, psk) {
		t.Fatal("設定ファイルに鍵の値が入っている")
	}

	// 2 回目は鍵を作り直さない
	r2, err := Keygen(rd, RoleResponder, true)
	if err != nil || r2.NewKey || r2.NewPSK || r2.NewConfig || r2.PublicKey != r.PublicKey {
		t.Fatalf("2 回目で作り直した: %+v err=%v", r2, err)
	}
	if read(t, filepath.Join(rd, PrivateKeyName)) != priv || read(t, filepath.Join(rd, PSKName)) != psk {
		t.Fatal("鍵が変わった")
	}
	if _, err := Keygen(rd, RoleInitiator, false); err == nil {
		t.Fatal("role の食い違いを通した")
	}

	// 未完成の状態: 通常の読み込みは失敗し、確認用の読み込みは通る
	if _, err := Load(id, LoadOpt{}); err == nil {
		t.Fatal("相手の公開鍵なしを通した")
	}
	if _, err := Load(id, LoadOpt{AllowIncomplete: true}); err != nil {
		t.Fatal(err)
	}

	// 鍵を交換する (公開鍵だけ)。事前共有鍵は写す
	if err := SetPeer(rd, i.PublicKey, nil); err != nil {
		t.Fatal(err)
	}
	if err := SetPeer(id, r.PublicKey, []string{"example.invalid:47800", "192.0.2.17:47800"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(id, LoadOpt{}); err == nil || !strings.Contains(err.Error(), "事前共有鍵") {
		t.Fatalf("事前共有鍵なしを通した: %v", err)
	}
	if err := os.WriteFile(filepath.Join(id, PSKName), []byte(psk+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	lr, err := Load(rd, LoadOpt{})
	if err != nil {
		t.Fatal(err)
	}
	li, err := Load(id, LoadOpt{})
	if err != nil {
		t.Fatal(err)
	}
	if lr.PublicKey() != r.PublicKey || string(lr.PeerStatic) != string(li.Static.Public) || string(lr.PSK) != string(li.PSK) {
		t.Fatal("読み込んだ鍵が対応していない")
	}
	if lr.Listen != ":47800" || lr.HostCIDR != "10.99.1.1/24" || li.HostCIDR != "10.99.1.2/24" || len(li.Endpoints) != 2 {
		t.Fatalf("既定値: %+v / %+v", lr.File, li.File)
	}
	tc := li.Tunnel()
	if !tc.Initiator || tc.MaxFrame != 1414 || tc.Keepalive.Seconds() != 25 {
		t.Fatalf("tunnel config: %+v", tc.MaxFrame)
	}

	// MAC は鍵から決まり、起動のたびに変わらない。2 台で別の値になる
	h1, c1 := MACs(lr.Static.Public)
	h2, _ := MACs(lr.Static.Public)
	h3, _ := MACs(li.Static.Public)
	if h1.String() != h2.String() || h1.String() == h3.String() || h1.String() == c1.String() || !strings.HasPrefix(h1.String(), "02:6f:76:01:") || !strings.HasPrefix(c1.String(), "02:6f:76:02:") {
		t.Fatalf("MAC: %s %s %s %s", h1, h2, h3, c1)
	}
}

func TestRejectsBadInput(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "c")
	r, err := Keygen(dir, RoleResponder, true)
	if err != nil {
		t.Fatal(err)
	}
	priv := read(t, filepath.Join(dir, PrivateKeyName))
	psk := read(t, filepath.Join(dir, PSKName))
	secretFree := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("エラーにならない")
		}
		if strings.Contains(err.Error(), priv) || strings.Contains(err.Error(), psk) {
			t.Fatalf("エラー文に鍵の値が入っている: %v", err)
		}
	}
	// 自分の公開鍵を相手として入れる誤り
	secretFree(SetPeer(dir, r.PublicKey, nil))
	// 形式の誤り (秘密鍵を誤って貼った場合も含め、値をエラー文に出さない)
	secretFree(SetPeer(dir, "not-base64!!", nil))
	secretFree(SetPeer(dir, priv[:20], nil))
	// responder に宛先候補は付けない
	other, _ := Keygen(filepath.Join(t.TempDir(), "o"), RoleInitiator, false)
	secretFree(SetPeer(dir, other.PublicKey, []string{"192.168.1.1:47800"}))
	if err := SetPeer(dir, other.PublicKey, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, LoadOpt{}); err != nil {
		t.Fatal(err)
	}

	// 権限が広い鍵は読まない
	os.Chmod(filepath.Join(dir, PrivateKeyName), 0o644)
	_, err = Load(dir, LoadOpt{})
	secretFree(err)
	if !strings.Contains(err.Error(), "権限") {
		t.Fatalf("権限の指摘でない: %v", err)
	}
	os.Chmod(filepath.Join(dir, PrivateKeyName), 0o600)
	os.Chmod(dir, 0o755)
	if _, err = Load(dir, LoadOpt{}); err == nil || !strings.Contains(err.Error(), "権限") {
		t.Fatalf("ディレクトリの権限を見ていない: %v", err)
	}
	os.Chmod(dir, 0o700)

	// 壊れた鍵のファイル: 中身をエラー文に出さない
	os.WriteFile(filepath.Join(dir, PSKName), []byte(psk[:30]+"\n"), 0o600)
	_, err = Load(dir, LoadOpt{})
	secretFree(err)
	if strings.Contains(err.Error(), psk[:30]) {
		t.Fatalf("エラー文に鍵の断片が入っている: %v", err)
	}
	os.WriteFile(filepath.Join(dir, PSKName), []byte(psk+"\n"), 0o600)

	// 設定ファイルの知らない項目・ディレクトリの外を指す鍵の名前
	raw := read(t, filepath.Join(dir, ConfigName))
	os.WriteFile(filepath.Join(dir, ConfigName), []byte(strings.Replace(raw, `"mtu"`, `"mtuu"`, 1)), 0o600)
	if _, err = Load(dir, LoadOpt{}); err == nil {
		t.Fatal("知らない項目を通した")
	}
	os.WriteFile(filepath.Join(dir, ConfigName), []byte(strings.Replace(raw, `"private.key"`, `"../private.key"`, 1)), 0o600)
	if _, err = Load(dir, LoadOpt{}); err == nil {
		t.Fatal("ディレクトリの外を指す名前を通した")
	}
}
