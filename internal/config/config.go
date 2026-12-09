// Package config は段階1 の設定ディレクトリ (鍵のファイルと設定ファイル) を扱う。
//
// 設定ディレクトリ (既定 ~/.lovyanvpn/、権限 700) の中身:
//
//	private.key  自機の秘密鍵 (base64、権限 600)。keygen がこの端末の中で作る。外へ出さない
//	public.key   自機の公開鍵 (base64)。相手に渡してよい唯一の鍵
//	psk.key      事前共有鍵 (base64、権限 600)。片方の端末で作り、もう片方へ安全な経路で写す
//	config.json  設定 (権限 600)。鍵そのものは書かず、上の 2 ファイルを名前で指す
//	init-ts.state  responder だけ: 受理した開始メッセージの時刻の最大値 (権限 600、稼働中に自動で作る。internal/initts)。
//	               鍵ではない。消すと、次の起動は時刻の状態なしで始まる
//	               常駐用の実行 (serve) は、これを設定ディレクトリではなく状態ディレクトリに置く
//
// 秘密鍵と事前共有鍵を設定ファイルの本文に書かないのは、相手の公開鍵や宛先を書き足すときに
// 鍵の値がエディタや画面を通らないようにするため。このパッケージが返すエラー文にも鍵の値は入れない。
package config

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"time"

	"github.com/flynn/noise"

	"lovyanvpn/internal/feth"
	"lovyanvpn/internal/tunnel"
)

const (
	PrivateKeyName = "private.key"
	PublicKeyName  = "public.key"
	PSKName        = "psk.key"
	ConfigName     = "config.json"

	// DefaultPort は段階1 のトンネルの UDP ポート (段階0 の測定用 47990〜47993 とは別の値)。
	DefaultPort = 47800

	RoleInitiator = "initiator"
	RoleResponder = "responder"
)

// File は config.json の中身。
type File struct {
	Role           string   `json:"role"`             // "initiator" (接続を始める側) / "responder" (待ち受ける側)
	PrivateKeyFile string   `json:"private_key_file"` // 自機の秘密鍵のファイル名 (設定ディレクトリからの相対)
	PSKFile        string   `json:"psk_file"`         // 事前共有鍵のファイル名
	PeerPublicKey  string   `json:"peer_public_key"`  // 相手の公開鍵 (base64)
	Listen         string   `json:"listen"`           // UDP を束縛するアドレス。responder は ":47800"。initiator は空 (空きポート)
	Endpoints      []string `json:"endpoints"`        // initiator: 相手の宛先候補 "名前またはアドレス:ポート" (DDNS 名と LAN アドレス)
	KeepaliveSec   int      `json:"keepalive_sec"`    // initiator: 生存確認の間隔
	RekeySec       int      `json:"rekey_sec"`        // 鍵を更新する間隔
	DeadSec        int      `json:"dead_sec"`         // initiator: 応答が途絶えたと見なすまでの秒数
	HostIf         string   `json:"host_if"`          // IP を付ける側の feth
	CarrierIf      string   `json:"carrier_if"`       // BPF で読み書きする側の feth
	HostCIDR       string   `json:"host_cidr"`        // トンネル内の自機のアドレス
	MTU            int      `json:"mtu"`              // feth の MTU
}

// Loaded は読み込んで検証した設定と鍵。
type Loaded struct {
	File
	PeerIP     string // responder の常駐プロファイルの相手 IPv4 アドレス
	Dir        string
	Profile    string // 常駐用の設定 (LoadActive・LoadProfile) で読んだ場合の、プロファイルの名前。それ以外は空
	Static     noise.DHKey
	PeerStatic []byte
	PSK        []byte
}

// DefaultDir は設定ディレクトリの既定値。sudo 経由なら、sudo を呼んだ利用者のホームを使う。
func DefaultDir() string {
	home := ""
	if os.Geteuid() == 0 {
		if name := os.Getenv("SUDO_USER"); name != "" && name != "root" {
			if u, err := user.Lookup(name); err == nil {
				home = u.HomeDir
			}
		}
	}
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	return filepath.Join(home, ".lovyanvpn")
}

// DefaultMTU は既定のトンネル内側 MTU。
const DefaultMTU = 1400

func defaults(role string) File {
	f := File{
		Role: role, PrivateKeyFile: PrivateKeyName, PSKFile: PSKName,
		KeepaliveSec: 25, RekeySec: 120, DeadSec: 5,
		HostIf: "feth1100", CarrierIf: "feth1200", MTU: DefaultMTU,
		Endpoints: []string{},
	}
	if role == RoleResponder {
		f.Listen = fmt.Sprintf(":%d", DefaultPort)
		f.HostCIDR = "10.99.1.1/24"
	} else {
		f.HostCIDR = "10.99.1.2/24"
	}
	return f
}

func encode(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

// EncodeKey は鍵を base64 にする (DecodeKey の逆。入力が余分な文字の無い書き方かどうかを確かめるのに使う)。
func EncodeKey(b []byte) string { return encode(b) }

// DecodeKey は base64 の 32 バイトの鍵を読む。エラー文に入力の値は入れない。
func DecodeKey(s string) ([]byte, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, errors.New("base64 として読めない")
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("長さが %d バイト (32 バイトであるべき)", len(b))
	}
	return b, nil
}

// readSecret は権限を確かめてから鍵のファイルを読む。
func readSecret(path string) ([]byte, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%s を読めない: %w", filepath.Base(path), err)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s の権限 %04o が広すぎる (chmod 600 にする)", filepath.Base(path), st.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s を読めない: %w", filepath.Base(path), err)
	}
	b, err := DecodeKey(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", filepath.Base(path), err)
	}
	return b, nil
}

func readFile(dir string) (*File, error) {
	raw, err := os.ReadFile(filepath.Join(dir, ConfigName))
	if err != nil {
		return nil, fmt.Errorf("%s を読めない (先に keygen を実行する): %w", ConfigName, err)
	}
	return Parse(raw)
}

// Parse は config.json の本文を読む (知らない項目があれば失敗する)。値の検査は Check。
func Parse(raw []byte) (*File, error) {
	var f File
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return nil, fmt.Errorf("%s の形式が正しくない: %v", ConfigName, err)
	}
	return &f, nil
}

// Encode は config.json に書く本文を作る (このパッケージが書くのと同じ形)。
func (f *File) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

func writeFile(dir string, f *File) error {
	b, err := f.Encode()
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(dir, ConfigName), b, 0o600)
}

func writeAtomic(path string, data []byte, mode os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, mode); err != nil {
		return err
	}
	if err := os.Chmod(tmp, mode); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, path)
}

// LoadOpt は Load の検査の範囲。
type LoadOpt struct {
	// AllowIncomplete は、相手の公開鍵・事前共有鍵・宛先がまだ無い状態を許す (keygen 直後の確認用)。
	AllowIncomplete bool
}

// Load は設定ディレクトリを読み、鍵と設定を検証する。
func Load(dir string, opt LoadOpt) (*Loaded, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	f, err := readFile(dir)
	if err != nil {
		return nil, err
	}
	return check(dir, f, opt, nil)
}

// Check は、f を dir の config.json として置いた場合に Load が行うのと同じ検証をする (dir の鍵のファイルは読む。
// config.json は読まない・書かない)。設定を書き換える前に、書き換えたあとの内容が通るかを確かめるために使う。
func Check(dir string, f *File, opt LoadOpt) (*Loaded, error) {
	if err := checkDir(dir); err != nil {
		return nil, err
	}
	return check(dir, f, opt, nil)
}

func checkDir(dir string) error {
	st, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("設定ディレクトリ %s が無い (先に keygen を実行する)", dir)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("設定ディレクトリ %s の権限 %04o が広すぎる (chmod 700 にする)", dir, st.Mode().Perm())
	}
	return nil
}

// check は Load と Check と CheckProfile の共通の検証 (設定の値と、設定が指す鍵のファイル)。
// psk が nil でなければ、事前共有鍵はその値を使い、f.PSKFile は見ない (プロファイルは事前共有鍵を本文に持つ)。
func check(dir string, f *File, opt LoadOpt, psk []byte) (*Loaded, error) {
	var err error
	l := &Loaded{File: *f, Dir: dir}
	if f.Role != RoleInitiator && f.Role != RoleResponder {
		return nil, fmt.Errorf("role は %s か %s", RoleInitiator, RoleResponder)
	}
	keyFiles := []string{f.PrivateKeyFile, f.PSKFile}
	if psk != nil {
		keyFiles = keyFiles[:1]
	}
	for _, name := range keyFiles {
		if name == "" || name != filepath.Base(name) {
			return nil, errors.New("鍵のファイル名は設定ディレクトリ直下の名前で書く")
		}
	}
	priv, err := readSecret(filepath.Join(dir, f.PrivateKeyFile))
	if err != nil {
		return nil, err
	}
	pub, err := tunnel.PublicFromPrivate(priv)
	if err != nil {
		return nil, err
	}
	l.Static = noise.DHKey{Private: priv, Public: pub}

	if f.PeerPublicKey == "" {
		if !opt.AllowIncomplete {
			return nil, errors.New("相手の公開鍵 (peer_public_key) が未設定 (setpeer を実行する)")
		}
	} else {
		if l.PeerStatic, err = DecodeKey(f.PeerPublicKey); err != nil {
			return nil, fmt.Errorf("peer_public_key: %v", err)
		}
		if bytes.Equal(l.PeerStatic, pub) {
			return nil, errors.New("peer_public_key が自機の公開鍵と同じ (相手の端末の公開鍵を入れる)")
		}
	}
	if psk != nil {
		l.PSK = psk
	} else if _, err := os.Stat(filepath.Join(dir, f.PSKFile)); err != nil {
		if !opt.AllowIncomplete {
			return nil, fmt.Errorf("事前共有鍵 %s が無い (片方の端末で keygen -psk で作り、もう片方へ写す)", f.PSKFile)
		}
	} else if l.PSK, err = readSecret(filepath.Join(dir, f.PSKFile)); err != nil {
		return nil, err
	}

	if f.MTU < 576 || f.MTU > 1500 {
		return nil, fmt.Errorf("mtu %d が範囲外 (576〜1500)", f.MTU)
	}
	if ip, _, err := net.ParseCIDR(f.HostCIDR); err != nil || ip.To4() == nil {
		return nil, fmt.Errorf("host_cidr %q が IPv4 の CIDR でない", f.HostCIDR)
	}
	if f.HostIf == "" || f.CarrierIf == "" || f.HostIf == f.CarrierIf {
		return nil, errors.New("host_if と carrier_if に別々の名前が要る")
	}
	if f.KeepaliveSec < 1 || f.RekeySec < 10 || f.DeadSec < 1 {
		return nil, errors.New("keepalive_sec・dead_sec は 1 以上、rekey_sec は 10 以上")
	}
	if f.Role == RoleResponder {
		if _, err := net.ResolveUDPAddr("udp4", f.Listen); err != nil || f.Listen == "" {
			return nil, fmt.Errorf("listen %q を UDP のアドレスとして読めない", f.Listen)
		}
	} else {
		if len(f.Endpoints) == 0 && !opt.AllowIncomplete {
			return nil, errors.New("相手の宛先候補 (endpoints) が未設定 (setpeer -endpoint を実行する)")
		}
		for _, e := range f.Endpoints {
			if _, _, err := net.SplitHostPort(e); err != nil {
				return nil, fmt.Errorf("endpoints の %q は「名前またはアドレス:ポート」の形でない", e)
			}
		}
	}
	return l, nil
}

// Tunnel は読み込んだ設定からトンネルの設定を作る (宛先候補と記録の出し先は呼び出し側が入れる)。
func (l *Loaded) Tunnel() tunnel.Config {
	host, _ := MACs(l.Static.Public)
	return tunnel.Config{
		Initiator:  l.Role == RoleInitiator,
		Static:     l.Static,
		PeerStatic: l.PeerStatic,
		PSK:        l.PSK,
		MaxFrame:   l.MTU + tunnel.EthHdrLen,
		HostMAC:    host,
		Keepalive:  time.Duration(l.KeepaliveSec) * time.Second,
		RekeyAfter: time.Duration(l.RekeySec) * time.Second,
		DeadAfter:  time.Duration(l.DeadSec) * time.Second,
	}
}

// PublicKey は自機の公開鍵 (base64)。
func (l *Loaded) PublicKey() string { return encode(l.Static.Public) }

// MACs は公開鍵から feth の MAC (ホスト側・搬送側) を決める。
// 起動のたびに変わると、相手の ARP 表に古い MAC が残って再起動後に届かなくなるので、鍵から決まる固定値にする。
// 先頭 3 バイトはこのツールの印 (feth.MACPrefix)。
func MACs(pub []byte) (host, carrier net.HardwareAddr) {
	h := sha256.Sum256(append([]byte("ownvpn feth mac v1:"), pub...))
	host = net.HardwareAddr{feth.MACPrefix[0], feth.MACPrefix[1], feth.MACPrefix[2], 0x01, h[0], h[1]}
	carrier = net.HardwareAddr{feth.MACPrefix[0], feth.MACPrefix[1], feth.MACPrefix[2], 0x02, h[0], h[1]}
	return
}

// KeygenResult は keygen が行ったこと。鍵の値は公開鍵だけを持つ。
type KeygenResult struct {
	PublicKey                             string
	NewKey, NewPSK, NewConfig, PSKPresent bool
}

// Keygen は設定ディレクトリを用意し、無ければ鍵ペアと設定のひな形を作る。
// 既にある秘密鍵・事前共有鍵・設定は上書きしない (作り直すなら手で消してから実行する)。
func Keygen(dir, role string, withPSK bool) (*KeygenResult, error) {
	if role != RoleInitiator && role != RoleResponder {
		return nil, fmt.Errorf("-role は %s か %s", RoleInitiator, RoleResponder)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return nil, err
	}
	res := &KeygenResult{}
	privPath := filepath.Join(dir, PrivateKeyName)
	var pub []byte
	if _, err := os.Stat(privPath); err == nil {
		priv, err := readSecret(privPath)
		if err != nil {
			return nil, err
		}
		if pub, err = tunnel.PublicFromPrivate(priv); err != nil {
			return nil, err
		}
	} else {
		k, err := tunnel.GenerateKeypair()
		if err != nil {
			return nil, err
		}
		if err := writeNew(privPath, []byte(encode(k.Private)+"\n")); err != nil {
			return nil, err
		}
		pub, res.NewKey = k.Public, true
	}
	res.PublicKey = encode(pub)
	if err := writeAtomic(filepath.Join(dir, PublicKeyName), []byte(res.PublicKey+"\n"), 0o644); err != nil {
		return nil, err
	}
	pskPath := filepath.Join(dir, PSKName)
	if _, err := os.Stat(pskPath); err == nil {
		res.PSKPresent = true
	} else if withPSK {
		psk := make([]byte, 32)
		if _, err := rand.Read(psk); err != nil {
			return nil, err
		}
		if err := writeNew(pskPath, []byte(encode(psk)+"\n")); err != nil {
			return nil, err
		}
		res.NewPSK, res.PSKPresent = true, true
	}
	if _, err := os.Stat(filepath.Join(dir, ConfigName)); err != nil {
		f := defaults(role)
		if err := writeFile(dir, &f); err != nil {
			return nil, err
		}
		res.NewConfig = true
	} else {
		f, err := readFile(dir)
		if err != nil {
			return nil, err
		}
		if f.Role != role {
			return nil, fmt.Errorf("既存の %s の role は %s (-role %s と食い違う)", ConfigName, f.Role, role)
		}
	}
	return res, nil
}

// writeNew は新しいファイルを権限 600 で作る。既にあれば失敗する (鍵を黙って上書きしない)。
func writeNew(path string, data []byte) error {
	fd, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	if _, err := fd.Write(data); err != nil {
		fd.Close()
		return err
	}
	return fd.Close()
}

// SetPeer は相手の公開鍵と (initiator なら) 宛先候補を設定に書く。空の引数は変更しない。
func SetPeer(dir, peerPub string, endpoints []string) error {
	f, err := readFile(dir)
	if err != nil {
		return err
	}
	if peerPub != "" {
		if _, err := DecodeKey(peerPub); err != nil {
			return fmt.Errorf("相手の公開鍵: %v", err)
		}
		own, err := os.ReadFile(filepath.Join(dir, PublicKeyName))
		if err == nil && strings.TrimSpace(string(own)) == strings.TrimSpace(peerPub) {
			return errors.New("それは自機の公開鍵 (相手の端末で表示された公開鍵を入れる)")
		}
		f.PeerPublicKey = strings.TrimSpace(peerPub)
	}
	if len(endpoints) > 0 {
		if f.Role != RoleInitiator {
			return errors.New("宛先候補 (-endpoint) を持つのは initiator だけ")
		}
		for _, e := range endpoints {
			if _, _, err := net.SplitHostPort(e); err != nil {
				return fmt.Errorf("%q は「名前またはアドレス:ポート」の形でない", e)
			}
		}
		f.Endpoints = endpoints
	}
	return writeFile(dir, f)
}

// Tune は設定の値を書き換える (fn の中で変えた File を保存する)。保存の前に、鍵が揃っていなくても通る範囲で検証する。
func Tune(dir string, fn func(*File)) error {
	f, err := readFile(dir)
	if err != nil {
		return err
	}
	old := *f
	fn(f)
	if err := writeFile(dir, f); err != nil {
		return err
	}
	if _, err := Load(dir, LoadOpt{AllowIncomplete: true}); err != nil {
		writeFile(dir, &old) // 検証に通らない値は残さない
		return err
	}
	return nil
}
