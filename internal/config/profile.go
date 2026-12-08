package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"unicode"
)

// 常駐用の設定ディレクトリ (serve の -etc) は、プロファイル方式で持つ。
//
//	private.key / public.key   自機の鍵ペア (マシンごとに 1 つ。全プロファイル共通)
//	machine.json               マシン全体で共通の値 (feth の名前)。有効なプロファイルは常に 1 つなので、名前は競合しない
//	profiles/<名前>.json       接続先ごとの組 (Profile)。相手の公開鍵と事前共有鍵の値を含むので 600
//	active                     有効なプロファイルの名前だけを書いたファイル (名前 + 改行)
//	config.json.migrated       移行前の config.json (読まない。移行の記録として残す)
//
// initiator は active の 1 件を使い、responder は全ピアを起動時に読み込む。
//
// run / vpeer などの開発用のコマンドが使う設定ディレクトリ (-dir。config.json と鍵のファイル) は、従来の形のまま。
const (
	ProfilesDir    = "profiles"
	ActiveName     = "active"
	MachineName    = "machine.json"
	MigratedName   = ConfigName + ".migrated"
	ProfileExt     = ".json"
	DefaultProfile = "default" // 移行と新規導入が作るプロファイルの名前

	// MaxProfiles は add-profile が受ける件数の上限。名前の一覧は公開用の状態ファイルに出るので、際限なく増やさない
	// (32 件 × 32 文字でも 1.5 KiB に届かない)。
	MaxProfiles = 32
	// maxProfileBytes は、プロファイルのファイルと、add-profile が受ける入力の大きさの上限。
	// 最大の内容 (接続先 16 件 × 259 文字) でも 5 KiB に届かない。
	maxProfileBytes = 64 << 10
)

var (
	// ErrNoActive は、active が無いことを表す。
	ErrNoActive = errors.New("有効なプロファイルが決まっていない (" + ActiveName + " が無い)")
	// ErrLegacy は、設定ディレクトリが移行前の形 (config.json だけがある) であることを表す。
	ErrLegacy = errors.New("設定が移行前の形 (" + ConfigName + " だけがあり、" + ActiveName + " が無い)。プロファイル方式への移行が要る (packaging/install.sh が行う)")
)

// Profile は profiles/<名前>.json の中身。名前はファイル名が持つ (本文には書かない)。
// 時間と MTU は省ける (0 = 既定値)。
type Profile struct {
	PeerIP        string   `json:"peer_ip,omitempty"`       // responder: 相手の IPv4 ホストアドレス
	Role          string   `json:"role"`                    // "initiator" / "responder"
	PeerPublicKey string   `json:"peer_public_key"`         // 相手の公開鍵 (base64)
	PSK           string   `json:"psk"`                     // 事前共有鍵 (base64)。秘密。画面にも記録にも出さない
	Listen        string   `json:"listen,omitempty"`        // responder: UDP を束縛するアドレス (":47800")
	Endpoints     []string `json:"endpoints,omitempty"`     // initiator: 相手の宛先候補
	HostCIDR      string   `json:"host_cidr"`               // トンネル内の自機のアドレス
	KeepaliveSec  int      `json:"keepalive_sec,omitempty"` // 0 = 既定値 (以下同じ)
	RekeySec      int      `json:"rekey_sec,omitempty"`
	DeadSec       int      `json:"dead_sec,omitempty"`
	MTU           int      `json:"mtu,omitempty"`
}

// Machine は machine.json の中身 (マシン全体で共通の値)。
type Machine struct {
	Listen    string `json:"listen,omitempty"` // responder 全体の待ち受け上書き
	HostIf    string `json:"host_if"`
	CarrierIf string `json:"carrier_if"`
}

// CheckProfileName は、プロファイルの名前の規則を確かめる: 英小文字・数字・ハイフンで 1〜32 文字、先頭は英小文字か数字。
// 名前はそのままファイル名になるので、/ や . を含むもの (別の場所を指せるもの) は、この規則で入らない。
func CheckProfileName(name string) error {
	bad := func() error {
		shown := name
		if len(shown) > 40 { // 長い入力をそのまま出さない
			shown = shown[:40] + "…"
		}
		return fmt.Errorf("プロファイルの名前 %q が規則に合わない (英小文字・数字・ハイフンで 1〜32 文字、先頭は英小文字か数字)", shown)
	}
	if len(name) < 1 || len(name) > 32 {
		return bad()
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' && i > 0) {
			return bad()
		}
	}
	return nil
}

// ProfilePath は、名前のプロファイルのファイルの場所を返す (名前は CheckProfileName を通したものを渡す)。
func ProfilePath(etc, name string) string {
	return filepath.Join(etc, ProfilesDir, name+ProfileExt)
}

// strictDecode は、JSON の本文を 1 つだけ読む。次のものがあれば失敗する:
//   - 知らない項目・うしろに続く余分な内容
//   - 同じ項目の重複 (encoding/json は、あとに書いた値を黙って採る。項目の名前は大文字と小文字を区別せずに照合されるので、
//     重複もその照合と同じ基準で見る)
//   - 明示的な null (encoding/json は、null を「書いていない」と同じに扱い、既定値として通す)
//
// どちらを意図したのか分からない入力を、片方に決めて採用しないため。プロファイルと machine.json の読み込み・add-profile の
// 入口は、すべてここを通る。このコードが書くファイル (Encode) は、重複も null も含まない。
func strictDecode(raw []byte, v any) error {
	if err := checkStrictJSON(raw); err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errors.New("JSON のうしろに余分な内容がある")
	}
	return nil
}

// strictJSONMaxDepth は、checkStrictJSON が受ける入れ子の深さの上限 (設定の JSON は、項目の中に配列が 1 段あるだけ)。
const strictJSONMaxDepth = 8

// checkStrictJSON は、raw の先頭の JSON の値を走査して、項目の重複と null を断る (構文の誤りは、ここか、あとの Decode が断る)。
// エラー文に出すのは項目の名前だけで、値は出さない。
func checkStrictJSON(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return walkStrictJSON(dec, 0)
}

func walkStrictJSON(dec *json.Decoder, depth int) error {
	if depth > strictJSONMaxDepth {
		return errors.New("JSON の入れ子が深すぎる")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok == nil {
		return errors.New("null は書けない (値を書くか、項目ごと省く)")
	}
	d, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	seen := map[string]bool{}
	for dec.More() {
		if d == '{' {
			kt, err := dec.Token()
			if err != nil {
				return err
			}
			key, _ := kt.(string)
			if f := foldJSONKey(key); seen[f] {
				if len(key) > 40 { // 長い入力をそのまま出さない
					key = key[:40] + "…"
				}
				return fmt.Errorf("項目 %q が重複している", key)
			} else {
				seen[f] = true
			}
		}
		if err := walkStrictJSON(dec, depth+1); err != nil {
			return err
		}
	}
	_, err = dec.Token() // 閉じる } か ]
	return err
}

// foldJSONKey は、encoding/json が項目の名前を照合するときと同じ畳み込み (大文字と小文字などの区別をなくした形) を返す:
// 各文字を、同じ文字とみなされる集まりの中で最も小さいものに置き換える。
func foldJSONKey(s string) string {
	return strings.Map(func(r rune) rune {
		min := r
		for c := unicode.SimpleFold(r); c != r; c = unicode.SimpleFold(c) {
			if c < min {
				min = c
			}
		}
		return min
	}, s)
}

// ParseProfile はプロファイルの本文を読む (知らない項目があれば失敗する)。値の検査は CheckProfile。
func ParseProfile(raw []byte) (*Profile, error) {
	if len(raw) > maxProfileBytes {
		return nil, fmt.Errorf("プロファイルが大きすぎる (%d バイト。上限 %d バイト)", len(raw), maxProfileBytes)
	}
	var p Profile
	if err := strictDecode(raw, &p); err != nil {
		return nil, fmt.Errorf("プロファイルの形式が正しくない: %v", err)
	}
	return &p, nil
}

// Encode は、プロファイルのファイルに書く本文を作る。
func (p *Profile) Encode() ([]byte, error) {
	b, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// ReadActive は、有効なプロファイルの名前を読む。active が無ければ ErrNoActive (config.json だけがあれば ErrLegacy)。
// 中身は「名前 + 改行 1 つ」(改行は無くてもよい)。それ以外の形は、直さずにエラーにする。
func ReadActive(etc string) (string, error) {
	path := filepath.Join(etc, ActiveName)
	st, err := os.Lstat(path)
	if err != nil {
		if !os.IsNotExist(err) {
			return "", fmt.Errorf("%s を調べられない: %w", ActiveName, err)
		}
		if _, lerr := os.Lstat(filepath.Join(etc, ConfigName)); lerr == nil {
			return "", ErrLegacy
		}
		return "", ErrNoActive
	}
	if !st.Mode().IsRegular() || st.Size() > 64 {
		return "", fmt.Errorf("%s が正しくない (通常ファイルでない、または大きすぎる)", ActiveName)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s を読めない: %w", ActiveName, err)
	}
	name := strings.TrimSuffix(string(raw), "\n")
	if err := CheckProfileName(name); err != nil {
		return "", fmt.Errorf("%s の中身が正しくない: %v", ActiveName, err)
	}
	return name, nil
}

// EncodeActive は active に書く本文を作る。
func EncodeActive(name string) []byte { return []byte(name + "\n") }

// ProfileNames は、在るプロファイルの名前を、名前の順で返す。profiles/ が無ければ空。
// 数えるのは「規則に合う名前 + .json」の通常ファイルだけ (書き換える前の内容 .bak や一時ファイルは数えない)。
func ProfileNames(etc string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(etc, ProfilesDir))
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, fmt.Errorf("%s を調べられない: %w", ProfilesDir, err)
	}
	names := []string{}
	for _, e := range ents {
		name, ok := strings.CutSuffix(e.Name(), ProfileExt)
		if !ok || CheckProfileName(name) != nil || !e.Type().IsRegular() {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	return names, nil
}

// ReadMachine は machine.json を読んで確かめる。
func ReadMachine(etc string) (*Machine, error) {
	raw, err := os.ReadFile(filepath.Join(etc, MachineName))
	if err != nil {
		return nil, fmt.Errorf("%s を読めない: %w", MachineName, err)
	}
	var m Machine
	if err := strictDecode(raw, &m); err != nil {
		return nil, fmt.Errorf("%s の形式が正しくない: %v", MachineName, err)
	}
	if m.HostIf == "" || m.CarrierIf == "" || m.HostIf == m.CarrierIf {
		return nil, fmt.Errorf("%s: host_if と carrier_if に別々の名前が要る", MachineName)
	}
	if m.Listen != "" {
		if _, err := net.ResolveUDPAddr("udp4", m.Listen); err != nil {
			return nil, fmt.Errorf("%s: listen を解釈できない: %w", MachineName, err)
		}
	}
	return &m, nil
}

// file は、プロファイルとマシン共通の値から、トンネルが使う設定 (File) を組み立てる。省いた時間と MTU は既定値。
func (p *Profile) file(m *Machine) File {
	d := defaults(p.Role)
	f := File{
		Role: p.Role, PrivateKeyFile: PrivateKeyName, PeerPublicKey: p.PeerPublicKey,
		Listen: p.Listen, Endpoints: append([]string{}, p.Endpoints...),
		KeepaliveSec: p.KeepaliveSec, RekeySec: p.RekeySec, DeadSec: p.DeadSec,
		HostIf: m.HostIf, CarrierIf: m.CarrierIf, HostCIDR: p.HostCIDR, MTU: p.MTU,
	}
	if f.KeepaliveSec == 0 {
		f.KeepaliveSec = d.KeepaliveSec
	}
	if f.RekeySec == 0 {
		f.RekeySec = d.RekeySec
	}
	if f.DeadSec == 0 {
		f.DeadSec = d.DeadSec
	}
	if f.MTU == 0 {
		f.MTU = d.MTU
	}
	return f
}

// CheckProfile は、p を etc のプロファイルとして使う場合に serve が行うのと同じ検証をする (etc の machine.json と
// 秘密鍵は読む。プロファイルのファイルは読まない・書かない)。書く前に、書いたあとの内容が通るかを確かめるために使う。
// 相手の公開鍵・事前共有鍵・宛先 (initiator) が欠けたものは通さない。エラー文に鍵の値は入れない。
func CheckProfile(etc string, p *Profile) (*Loaded, error) {
	if err := checkDir(etc); err != nil {
		return nil, err
	}
	m, err := ReadMachine(etc)
	if err != nil {
		return nil, err
	}
	if p.PSK == "" {
		return nil, errors.New("事前共有鍵 (psk) が未設定")
	}
	psk, err := DecodeKey(p.PSK)
	if err != nil {
		return nil, fmt.Errorf("psk: %v", err)
	}
	f := p.file(m)
	l, err := check(etc, &f, LoadOpt{}, psk)
	if err != nil {
		return nil, err
	}
	l.PeerIP = p.PeerIP
	return l, nil
}

// LoadProfile は、名前のプロファイルを読み、鍵と設定を検証する。
func LoadProfile(etc, name string) (*Loaded, error) {
	if err := CheckProfileName(name); err != nil {
		return nil, err
	}
	base := filepath.Join(ProfilesDir, name+ProfileExt)
	path := ProfilePath(etc, name)
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("プロファイル %s が無い (%s)", name, base)
		}
		return nil, fmt.Errorf("%s を調べられない: %w", base, err)
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s が通常ファイルでない", base)
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s の権限 %04o が広すぎる (chmod 600 にする)", base, st.Mode().Perm())
	}
	if st.Size() > maxProfileBytes {
		return nil, fmt.Errorf("%s が大きすぎる (%d バイト)", base, st.Size())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s を読めない: %w", base, err)
	}
	p, err := ParseProfile(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %v", base, err)
	}
	l, err := CheckProfile(etc, p)
	if err != nil {
		return nil, fmt.Errorf("プロファイル %s: %w", name, err)
	}
	l.Profile = name
	return l, nil
}

// LoadActive は、active が指すプロファイルを読み、鍵と設定を検証する (serve の読み込み)。
// active が無い・指す先が無い・内容が正しくない場合は、理由を返す。別のプロファイルへは切り替えない。
func LoadActive(etc string) (*Loaded, error) {
	if err := checkDir(etc); err != nil {
		return nil, err
	}
	name, err := ReadActive(etc)
	if err != nil {
		return nil, err
	}
	l, err := LoadProfile(etc, name)
	if err != nil {
		return nil, fmt.Errorf("有効なプロファイル (%s が指すもの) を使えない: %w", ActiveName, err)
	}
	return l, nil
}

// Equivalent は、2 つの読み込み結果が、トンネルの動作として同じ設定かどうか (鍵・相手・宛先・アドレス・時間・
// インターフェース)。事前共有鍵の持ち方 (ファイルか、プロファイルの中か) とプロファイルの名前は比べない。
func Equivalent(a, b *Loaded) bool {
	fa, fb := a.File, b.File
	fa.PSKFile, fb.PSKFile = "", ""
	fa.Endpoints, fb.Endpoints = append([]string{}, fa.Endpoints...), append([]string{}, fb.Endpoints...)
	return reflect.DeepEqual(fa, fb) &&
		bytes.Equal(a.Static.Private, b.Static.Private) && bytes.Equal(a.Static.Public, b.Static.Public) &&
		bytes.Equal(a.PeerStatic, b.PeerStatic) && bytes.Equal(a.PSK, b.PSK)
}

// ---------------------------------------------------------------- 電源断のあとに残す書き込みの部品
//
// 設定ディレクトリの「どこで止まっても読める形」は、次の 2 つで守る:
//   - 読まれる名前 (active・machine.json・profiles/<名前>.json) には、書きかけを置かない。同じディレクトリの一時ファイルに
//     全部を書き、中身をディスクへ送ってから (fsync)、名前の変更でその名前にする。
//   - 参照する側 (active) をその名前にするのは、参照される側 (プロファイルの中身と、profiles/ の中のその名前) をディスクへ
//     送り、成功を確かめたあと。fsync の失敗は無視しない (失敗したら、先へ進まない)。
//
// 下の関数は、この順序を試験で確かめられるように、行う直前に FaultHook を呼ぶ。

// FaultHook は試験用: 下の部品が 1 つの操作を行う直前に呼ばれる (op は create・write・fsync・rename・link・remove・
// mkdir・syncdir、path は対象の名前。一時ファイルへの操作では、その一時ファイルが最後に成る名前)。エラーを返すと、
// その操作は行われずに失敗する。panic すれば、その操作の手前でプロセスが止まった状態を作れる。製品では nil のまま。
var FaultHook func(op, path string) error

func fault(op, path string) error {
	if h := FaultHook; h != nil {
		return h(op, path)
	}
	return nil
}

// tempPattern は、path へ置く内容を書く一時ファイルの名前の形 (os.CreateTemp に渡す)。
func tempPattern(path string) string { return filepath.Base(path) + ".*.tmp" }

// isTempOf は、name が base へ置く内容の一時ファイルの名前かどうか (止まった書き込みの残りを見分ける)。
func isTempOf(name, base string) bool {
	return len(name) > len(base)+len("..tmp") && strings.HasPrefix(name, base+".") && strings.HasSuffix(name, ".tmp")
}

// StageSync は、path と同じディレクトリに 600 の一時ファイルを新しく作り (O_EXCL。既にある名前や symlink を開かない)、
// data を全部書いて、中身をディスクへ送る。返すのは一時ファイルの名前。path には触れない。
// エラーを返した場合、一時ファイルは残っていない。
func StageSync(path string, data []byte) (string, error) {
	if err := fault("create", path); err != nil {
		return "", err
	}
	f, err := os.CreateTemp(filepath.Dir(path), tempPattern(path))
	if err != nil {
		return "", err
	}
	tmp := f.Name()
	if err = fault("write", path); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		if err = fault("fsync", path); err == nil {
			err = f.Sync()
		}
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(tmp)
		return "", err
	}
	return tmp, nil
}

// SyncFile は、既にあるファイルの中身をディスクへ送る。
func SyncFile(path string) error {
	if err := fault("fsync", path); err != nil {
		return err
	}
	return syncPath(path)
}

// SyncDir は、ディレクトリ (その中の名前の追加・変更・削除) をディスクへ送る。失敗を返す (呼び出し側は無視しない)。
func SyncDir(dir string) error {
	if err := fault("syncdir", dir); err != nil {
		return err
	}
	return syncPath(dir)
}

func syncPath(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

// Rename は os.Rename (newPath が在れば置き換える)。
func Rename(oldPath, newPath string) error {
	if err := fault("rename", newPath); err != nil {
		return err
	}
	return os.Rename(oldPath, newPath)
}

// Link は os.Link (newPath が在れば失敗する。置き換えない)。
func Link(oldPath, newPath string) error {
	if err := fault("link", newPath); err != nil {
		return err
	}
	return os.Link(oldPath, newPath)
}

// Remove は os.Remove。
func Remove(path string) error {
	if err := fault("remove", path); err != nil {
		return err
	}
	return os.Remove(path)
}

// PublishActive は、etc の active を name にする: 一時ファイルに書いて中身をディスクへ送り、名前の変更で active にして、
// etc をディスクへ送る。active が書きかけの内容で見えることは無い。
//
// 呼ぶ前に、name のプロファイルの中身と profiles/ の中のその名前が、ディスクへ送ってあること (SyncFile・SyncDir の成功)。
// 逆の順序だと、電源断のあとに「active は新しい名前を指すが、その名前のファイルが無い」が残りうる。
//
// published は、active が name に変わったかどうか。err != nil で published が真なら、変わったが、etc をディスクへ
// 送れていない (電源断のあとに、前の active に戻りうる)。呼び出し側は、前の active が指していたものを、この時点では消さない。
func PublishActive(etc, name string) (published bool, err error) {
	path := filepath.Join(etc, ActiveName)
	tmp, err := StageSync(path, EncodeActive(name))
	if err != nil {
		return false, err
	}
	if err := Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, SyncDir(etc)
}

// MigrateResult は Migrate が行ったこと。
type MigrateResult int

const (
	MigrateNone     MigrateResult = iota // 既にプロファイル方式 (config.json が無い)。何も変えていない
	MigrateDone                          // config.json を profiles/default.json へ移した
	MigrateFinished                      // 前回の移行が、最後の名前の変更の手前で止まっていた。確かめ直して、名前の変更だけを行った
)

// Migrate は、移行前の形 (config.json と鍵のファイル) の設定ディレクトリを、プロファイル方式へ移す。
//
//   - config.json の値を、machine.json (feth の名前) と profiles/default.json (それ以外) へそのまま写す。
//     事前共有鍵は psk.key の値を profiles/default.json へ写す (psk.key 自体は消さない・変えない)。
//   - active を default にし、config.json を config.json.migrated に名前を変える。
//   - 移す前の読み込み (Load) と移したあとの読み込み (LoadActive) が、どちらも通り、同じ設定 (Equivalent) で
//     あることを確かめる。verify があれば、それも呼ぶ (呼び出し側の、場所と権限の検査)。
//   - 確かめに通らなければ、作ったものを消して、エラーを返す (移行前の形に戻る)。
//
// 手順 (どの操作の手前でプロセスが止まっても・電源が落ちても、読めるのは「移行前の形」か「そろったプロファイル方式」の
// どちらかで、もう一度呼べば最後まで進む):
//
//	① machine.json と profiles/default.json を置く。どちらも、一時ファイルに全部を書いて中身をディスクへ送ってから、
//	   名前の変更でその名前にする (書きかけの内容が、読まれる名前で見えることは無い)
//	② profiles/ と etc をディスクへ送る (① で置いた名前を残す)。失敗したら先へ進まない
//	③ active を default にする (PublishActive。① と同じく一時ファイルから。置いたあと etc をディスクへ送る)
//	④ 移したあとの読み込みと verify で確かめる。この時点では config.json は元の名前のまま
//	⑤ config.json を config.json.migrated に名前を変え、etc をディスクへ送る (移行が済んだ記録。最後に行う)
//
// active は ③ で初めて現れ、そのとき参照先 (① の 2 つ) は ② でディスクにある。以前は、active を最後の名前で直接作って
// から書いていたので、作った直後に止まると空の active が残り、次の Migrate が「別の設定がある」と見て止まっていた。
// ④ を ⑤ の前にしたのは、確かめていない設定を「移行が済んだ」と記録した状態で止まらないようにするため
// (以前は ⑤ のあとに確かめていた)。
//
// もう一度呼ばれたとき (config.json が在る) の見分け方:
//
//   - active が無い: ③ より前に止まった (または、失敗して戻す途中で止まった)。残り (machine.json・profiles/default.json・
//     一時ファイル) を消して、① から作り直す。profiles/ に、この移行が作るもの以外があれば触れない (エラー)。
//   - active が「default + 改行」の書きかけ (空を含む、先頭の一部だけ): 以前の版の Migrate が active を書く途中で
//     止まった残り。active を消して、上と同じく ① から作り直す。
//   - active がそろっている: そのプロファイル方式の読み込みが通り、config.json と同じ設定なら、③ と ⑤ の間で止まった形。
//     ② と ④ をやり直して確かめ、⑤ だけを行う (MigrateFinished)。読めない・同じ設定でないなら、この移行の残りではない
//     別の設定として、何も変えずにエラーを返す (どちらが今の設定かを、黙って決めない)。
//
// 戻すとき (undo) は、active を消して etc をディスクへ送ってから、ほかを消す (逆の順序だと、電源断のあとに
// 「active は在るが、参照先が無い」が残りうる。その形は、上の見分け方では別の設定として止まる)。
//
// 事前共有鍵の値はエラー文に入れない。
func Migrate(etc string, verify func() error) (MigrateResult, error) {
	if err := checkDir(etc); err != nil {
		return MigrateNone, err
	}
	conf, migrated := filepath.Join(etc, ConfigName), filepath.Join(etc, MigratedName)
	if _, err := os.Lstat(conf); err != nil {
		if os.IsNotExist(err) {
			return MigrateNone, nil
		}
		return MigrateNone, err
	}
	before, err := Load(etc, LoadOpt{})
	if err != nil {
		return MigrateNone, fmt.Errorf("移行前の設定が検査を通らない: %w", err)
	}
	if before.PrivateKeyFile != PrivateKeyName || before.PSKFile != PSKName {
		return MigrateNone, fmt.Errorf("移行前の設定の鍵のファイル名が既定 (%s・%s) でない。この形は移せない", PrivateKeyName, PSKName)
	}
	if _, err := os.Lstat(migrated); err == nil {
		return MigrateNone, fmt.Errorf("%s が既にある (前の移行の記録)。%s と両方あるので、どちらが今の設定かを確かめて片方を取り除く", MigratedName, ConfigName)
	}
	activePath := filepath.Join(etc, ActiveName)
	profDir := filepath.Join(etc, ProfilesDir)
	machinePath, profPath := filepath.Join(etc, MachineName), ProfilePath(etc, DefaultProfile)
	checkAfter := func() error { // ④: 移したあとの設定が、移す前と同じに読めること
		after, err := LoadActive(etc)
		if err != nil {
			return fmt.Errorf("移したあとの設定が検査を通らない: %w", err)
		}
		if !Equivalent(before, after) {
			return errors.New("移したあとの設定が、移す前と同じでない")
		}
		if verify != nil {
			if err := verify(); err != nil {
				return fmt.Errorf("移したあとの設定ディレクトリが検査を通らない: %w", err)
			}
		}
		return nil
	}

	state, err := migrateActiveState(activePath)
	if err != nil {
		return MigrateNone, err
	}
	if state == activeWhole {
		// ③ と ⑤ の間で止まった形か、別の設定。同じ設定として読める場合だけ、続きを行う
		after, err := LoadActive(etc)
		if err != nil || !Equivalent(before, after) {
			return MigrateNone, fmt.Errorf("%s と %s の両方があり、2 つが同じ設定でない (%v)。どちらが今の設定かを確かめて片方を取り除く", ConfigName, ActiveName, err)
		}
		unchanged := func(err error) (MigrateResult, error) {
			return MigrateNone, fmt.Errorf("前回の移行の続きを行えない (何も変えていない。もう一度実行すれば、続きからやり直す): %w", err)
		}
		// ② のやり直し: 前回、どこまでディスクへ送ったかは分からない
		for _, f := range []string{machinePath, ProfilePath(etc, after.Profile), activePath} {
			if err := SyncFile(f); err != nil {
				return unchanged(err)
			}
		}
		for _, d := range []string{profDir, etc} {
			if err := SyncDir(d); err != nil {
				return unchanged(err)
			}
		}
		if err := checkAfter(); err != nil {
			return unchanged(err)
		}
		if err := Rename(conf, migrated); err != nil {
			return unchanged(err)
		}
		if err := SyncDir(etc); err != nil {
			// 名前は変わったが、ディスクへ送れていない。「済んだ」とせず、名前を戻して、やり直せる形にする
			if rerr := os.Rename(migrated, conf); rerr != nil {
				return MigrateNone, fmt.Errorf("%s を %s に名前を変えたが、ディスクへ送れない (%v)。名前を戻すこともできない (%v)。設定はプロファイル方式として読める", ConfigName, MigratedName, err, rerr)
			}
			return unchanged(err)
		}
		return MigrateFinished, nil
	}

	// active が無い・書きかけ: profiles/ に、この移行が作るもの以外があれば触れない
	ents, err := os.ReadDir(profDir)
	if err != nil && !os.IsNotExist(err) {
		return MigrateNone, err
	}
	madeDir := os.IsNotExist(err)
	base := DefaultProfile + ProfileExt
	var stale []string // 前回の途中の残り (消して作り直すもの)
	for _, e := range ents {
		if e.Name() != base && !isTempOf(e.Name(), base) {
			return MigrateNone, fmt.Errorf("%s が無い (または書きかけ) のに %s に %s がある。この移行が置いたものではないので、確かめて取り除く", ActiveName, ProfilesDir, e.Name())
		}
		stale = append(stale, filepath.Join(profDir, e.Name()))
	}
	top, err := os.ReadDir(etc)
	if err != nil {
		return MigrateNone, err
	}
	for _, e := range top {
		if e.Name() == MachineName || isTempOf(e.Name(), MachineName) || isTempOf(e.Name(), ActiveName) {
			stale = append(stale, filepath.Join(etc, e.Name()))
		}
	}
	if state == activePartial {
		stale = append([]string{activePath}, stale...) // 書きかけの active を最初に消す (参照する側から)
	}

	p := Profile{
		Role: before.Role, PeerPublicKey: before.PeerPublicKey, PSK: encode(before.PSK),
		Listen: before.Listen, Endpoints: append([]string(nil), before.Endpoints...), HostCIDR: before.HostCIDR,
		KeepaliveSec: before.KeepaliveSec, RekeySec: before.RekeySec, DeadSec: before.DeadSec, MTU: before.MTU,
	}
	pb, err := p.Encode()
	if err != nil {
		return MigrateNone, err
	}
	mb, err := json.MarshalIndent(Machine{HostIf: before.HostIf, CarrierIf: before.CarrierIf}, "", "  ")
	if err != nil {
		return MigrateNone, err
	}
	renamed := false
	undo := func() error {
		if renamed {
			if err := Rename(migrated, conf); err != nil {
				return err
			}
		}
		// 参照する側 (active) を先に消し、ディスクへ送ってから、参照される側を消す
		if err := Remove(activePath); err != nil && !os.IsNotExist(err) {
			return err
		}
		if err := SyncDir(etc); err != nil {
			return fmt.Errorf("%s を消したことをディスクへ送れない: %w", ActiveName, err)
		}
		var errs []string
		for _, f := range []string{profPath, machinePath} {
			if err := Remove(f); err != nil && !os.IsNotExist(err) {
				errs = append(errs, err.Error())
			}
		}
		if madeDir {
			if err := Remove(profDir); err != nil && !os.IsNotExist(err) {
				errs = append(errs, err.Error())
			}
		}
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, " / "))
		}
		return nil
	}
	fail := func(err error) (MigrateResult, error) {
		if uerr := undo(); uerr != nil {
			return MigrateNone, fmt.Errorf("移行に失敗した (%v)。移行前の形に戻すことにも失敗した (%v)。%s の中身を確かめる (もう一度実行すれば、残りを消して作り直す)", err, uerr, etc)
		}
		return MigrateNone, fmt.Errorf("移行に失敗した (移行前の形に戻した): %w", err)
	}
	if madeDir {
		err := fault("mkdir", profDir)
		if err == nil {
			err = os.Mkdir(profDir, 0o700)
		}
		if err != nil {
			return MigrateNone, fmt.Errorf("移行に失敗した (何も変えていない): %w", err)
		}
		if err := os.Chmod(profDir, 0o700); err != nil { // umask によらず 700
			return fail(err)
		}
	}
	for _, f := range stale {
		if err := Remove(f); err != nil && !os.IsNotExist(err) {
			return fail(err)
		}
	}
	put := func(path string, data []byte) error {
		tmp, err := StageSync(path, data)
		if err != nil {
			return err
		}
		if err := Rename(tmp, path); err != nil {
			os.Remove(tmp)
			return err
		}
		return nil
	}
	// ①
	if err := put(machinePath, append(mb, '\n')); err != nil {
		return fail(err)
	}
	if err := put(profPath, pb); err != nil {
		return fail(err)
	}
	// ②
	if err := SyncDir(profDir); err != nil {
		return fail(fmt.Errorf("%s をディスクへ送れない: %w", ProfilesDir, err))
	}
	if err := SyncDir(etc); err != nil {
		return fail(fmt.Errorf("%s をディスクへ送れない: %w", etc, err))
	}
	// ③ (active が変わったあとで etc を送れなかった場合も、戻す)
	if _, err := PublishActive(etc, DefaultProfile); err != nil {
		return fail(fmt.Errorf("%s を置けない: %w", ActiveName, err))
	}
	// ④
	if err := checkAfter(); err != nil {
		return fail(err)
	}
	// ⑤
	if err := Rename(conf, migrated); err != nil {
		return fail(err)
	}
	renamed = true
	if err := SyncDir(etc); err != nil {
		return fail(fmt.Errorf("%s を %s に名前を変えたことをディスクへ送れない: %w", ConfigName, MigratedName, err))
	}
	return MigrateDone, nil
}

// active の状態 (Migrate が、止まった移行の残りを見分けるために使う)。
const (
	activeAbsent  = iota // 無い
	activePartial        // 「default + 改行」の書きかけ (空を含む)。以前の版の Migrate が、書く途中で止まった残り
	activeWhole          // それ以外 (そろっている。または、この移行が書いたものではない)
)

func migrateActiveState(path string) (int, error) {
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return activeAbsent, nil
		}
		return 0, fmt.Errorf("%s を調べられない: %w", ActiveName, err)
	}
	if !st.Mode().IsRegular() || st.Size() > 64 {
		return activeWhole, nil // 読み込み (ReadActive) が理由を付けて断る
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("%s を読めない: %w", ActiveName, err)
	}
	// 「default」(改行なし) は、名前として読めるので、そろっているものとして扱う
	if want := string(EncodeActive(DefaultProfile)); len(raw) < len(DefaultProfile) && strings.HasPrefix(want, string(raw)) {
		return activePartial, nil
	}
	return activeWhole, nil
}
