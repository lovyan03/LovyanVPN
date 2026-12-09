// Package feth は macOS の feth (fake ethernet) の対を /sbin/ifconfig で作成・破棄する。
//
// 片付けの考え方 (所有権):
//   - 通常の起動 (Create) は、同名のインターフェースが既にあれば何も作らず中止する。既存のものは消さない。
//   - 通常の終了・起動失敗の巻き戻し (Destroy) は、その実行が create したものだけを破棄する。
//     MAC の印 (MACPrefix) は「このツールが作った」ことしか示さず、「この実行が作った」ことは示さないので、
//     Destroy の判断には使わない (先に動いている別の実行のインターフェースを消さないため)。
//     判断に使うのは「その実行が create した一覧」と「破棄の直前に読み直した所有記録の Run」の両方。
//   - 残骸の回収は Reclaim (明示的な別コマンド) だけが行う。作成時に残す所有記録を読み、
//     所有者のプロセスが「死亡」と確認できたときだけ回収する。
//
// 所有記録の決まり:
//   - Create / Destroy / Reclaim は、所有記録の置き場所ごとに 1 つのロック (flock) を取ってから動く。
//     「インターフェースが無いことの確認 → 所有記録の書込み → ifconfig create」は 1 つの排他区間で、
//     別の実行がその途中に割り込むことはない。ロックはプロセスが死ねば OS が解放する。
//     ロックを取れなければ、何も作らず・何も破棄せずにエラーで返す。
//   - 所有記録には、実行ごとに発行する識別子 (Run) を入れる。記録は「無いときだけ」作れ (上書きしない)、
//     Create と Destroy は自分の Run の記録だけを消せる。他の実行の記録が残っていたら Create は中止する。
//     他の実行の記録を消せるのは Reclaim だけで、その所有者の死亡を確認できたときに限る。
//   - 所有者の状態は 生存 / 死亡 / 不明 の 3 つに分ける。問い合わせに失敗した・比べる材料が無い、は「不明」で、
//     不明なら回収しない (確認できないことを死亡と見なさない)。
//   - 生存の判定に実行ファイル名は使わない。pid が生きていて、記録したプロセスの開始識別 (開始時刻) が一致すれば、
//     名前が何であっても所有者は生存。開始識別が違えば、その pid は別のプロセスに再利用されたので所有者は死亡。
package feth

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

const ifconfig = "/sbin/ifconfig"

// DefaultStateDir は所有記録の置き場所。再起動で消える場所にする (feth も再起動で消えるため)。
const DefaultStateDir = "/var/run/lovyanvpn"

// ToolFamily はこのツールの実行ファイル名の先頭。所有記録の無いインターフェースを回収する (-unowned) 前に
// 「このツールのプロセスが動いていないこと」を確かめるためだけに使う (lovyanvpn / lovyanvpn-stage1 等が該当する)。
// 所有者の生死の判定には使わない。
const ToolFamily = "lovyanvpn"

// 同じ MAC プレフィックスの旧版が動いている間も、所有記録のない feth は回収しない。
const legacyToolFamily = "ownvpn"

// DefaultLockWait はロックを待つ時間の既定。
// 終了シグナルを受けてから強制終了されるまでの猶予 (試験スクリプトでは 12 秒) より短くする。
const DefaultLockWait = 5 * time.Second

const lockName = ".lock"

// MACPrefix はこのツールが作る feth に付ける MAC の先頭 3 バイト (ローカル管理アドレス)。
var MACPrefix = []byte{0x02, 0x6f, 0x76}

// ProcState はプロセスの状態。ゼロ値は「不明」。
type ProcState int

const (
	ProcUnknown ProcState = iota // 確かめられなかった
	ProcAlive                    // 生きている
	ProcDead                     // 居ない (終了済み)
)

// ProcInfo は pid についての問い合わせの結果。
type ProcInfo struct {
	State ProcState
	Comm  string // 生存のとき: カーネルが持つコマンド名
	Start string // 生存のとき: プロセスの開始識別 (開始時刻)。pid が再利用されたかどうかを見分ける
	Err   error  // 不明のとき: その理由
}

// Proc は稼働中のプロセス 1 つ。
type Proc struct {
	PID  int
	Comm string
}

// System は OS への問い合わせと操作。テストでは代役に差し替える。
type System interface {
	// Ifconfig は /sbin/ifconfig を実行し、出力と成否を返す。
	Ifconfig(args ...string) (string, error)
	// MAC は名前のインターフェースの MAC を返す。無ければ ok=false。
	MAC(name string) (mac net.HardwareAddr, ok bool)
	// Process は pid のプロセスの状態を返す。確かめられなければ ProcUnknown (死亡とは答えない)。
	Process(pid int) ProcInfo
	// Processes は稼働中の全プロセスを返す。一覧を取れなければエラー (空の一覧で代用しない)。
	Processes() ([]Proc, error)
}

type realSystem struct{}

func (realSystem) Ifconfig(args ...string) (string, error) {
	out, err := exec.Command(ifconfig, args...).CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (realSystem) MAC(name string) (net.HardwareAddr, bool) {
	ifi, err := net.InterfaceByName(name)
	if err != nil {
		return nil, false
	}
	return ifi.HardwareAddr, true
}

// Real は実機の System。
var Real System = realSystem{}

// Owner は「どの実行がこのインターフェースを作ったか」の記録。create の前に書き、destroy の後に消す。
type Owner struct {
	Run     string `json:"run"`   // 実行ごとの識別子。記録を消してよいのは、同じ Run を持つ実行だけ
	PID     int    `json:"pid"`   //
	Start   string `json:"start"` // 所有者のプロセスの開始識別 (pid の再利用を見分ける)
	Tool    string `json:"tool"`  // 所有者のコマンド名 (カーネルが持つ名前)
	MAC     string `json:"mac"`   // 付ける予定の MAC
	Created string `json:"created"`
}

func ownerPath(dir, name string) string { return filepath.Join(dir, name+".json") }

func readOwner(dir, name string) (*Owner, error) {
	b, err := os.ReadFile(ownerPath(dir, name))
	if err != nil {
		return nil, err
	}
	var o Owner
	if err := json.Unmarshal(b, &o); err != nil {
		return nil, err
	}
	return &o, nil
}

// recordExists は所有記録のファイルがあるか (中身が読めるかは問わない) を返す。
func recordExists(dir, name string) (bool, error) {
	_, err := os.Lstat(ownerPath(dir, name))
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// HasRecord は既定の置き場所に name の所有記録があるかを返す。確かめられなければ「ある」と答える
// (呼び出し側が「残りは無い」と早合点しないため)。
func HasRecord(name string) bool {
	ok, err := recordExists(DefaultStateDir, name)
	return ok || err != nil
}

// ErrLocked は置き場所のロックを時間内に取れなかったことを表す。
var ErrLocked = errors.New("所有記録のロックを取れない (別の実行が作成・破棄・回収の途中)")

type dirLock struct{ f *os.File }

// acquire は dir のロックを取る。wait の間に取れなければ ErrLocked。
// ロックのファイルは消さない (消すと、古いファイルを握った実行と新しいファイルを握った実行が並んでしまう)。
func acquire(dir string, wait time.Duration) (*dirLock, error) {
	f, err := os.OpenFile(filepath.Join(dir, lockName), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, fmt.Errorf("ロックのファイルを開けない: %w", err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &dirLock{f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			f.Close()
			return nil, fmt.Errorf("ロックを取れない: %w", err)
		}
		if !time.Now().Before(deadline) {
			f.Close()
			return nil, fmt.Errorf("%w: %s 待った", ErrLocked, wait)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (l *dirLock) release() {
	syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	l.f.Close()
}

// Pair は feth の対。Host 側に IP を付け、Carrier 側を BPF で読み書きする。
type Pair struct {
	Host, Carrier       string
	HostMAC, CarrierMAC net.HardwareAddr
	HostCIDR            string // 例 "10.99.0.1/24"
	MTU                 int
	Logf                func(format string, args ...any)
	Sys                 System        // nil なら実機
	StateDir            string        // 空なら DefaultStateDir
	LockWait            time.Duration // 0 なら DefaultLockWait

	created map[string]bool // この実行が create したもの
	runID   string          // この実行の識別子 (最初の Create で発行する)
	self    ProcInfo        // この実行のプロセス (所有記録に書く)
	pid     int             // テスト用: 0 なら os.Getpid()
	mtuMu   sync.Mutex      // SetMTU の直列化
	curMTU  int             // 現在適用中の MTU
}

func (p *Pair) sys() System {
	if p.Sys != nil {
		return p.Sys
	}
	return Real
}

func (p *Pair) stateDir() string {
	if p.StateDir != "" {
		return p.StateDir
	}
	return DefaultStateDir
}

func (p *Pair) lockWait() time.Duration {
	if p.LockWait > 0 {
		return p.LockWait
	}
	return DefaultLockWait
}

func (p *Pair) selfPID() int {
	if p.pid != 0 {
		return p.pid
	}
	return os.Getpid()
}

func (p *Pair) run(args ...string) error {
	msg, err := p.sys().Ifconfig(args...)
	if err != nil {
		p.Logf("ifconfig %s -> 失敗: %v %s", strings.Join(args, " "), err, msg)
		return fmt.Errorf("ifconfig %s: %v %s", strings.Join(args, " "), err, msg)
	}
	p.Logf("ifconfig %s -> ok %s", strings.Join(args, " "), msg)
	return nil
}

// Exists は名前のインターフェースがあるかを返す。
func Exists(name string) bool {
	_, ok := Real.MAC(name)
	return ok
}

// ErrExists は同名のインターフェースが既にあって起動を中止したことを表す。
var ErrExists = errors.New("同名のインターフェースが既にある")

// ErrOwned は、他の実行の所有記録が残っていて起動を中止したことを表す。
var ErrOwned = errors.New("他の実行の所有記録が残っている")

// Create は対を作って上げる。同名が 1 つでも既にあれば、何も作らずに ErrExists で返す。
// 他の実行の所有記録が残っていれば、何も作らずに ErrOwned で返す (上書きしない)。
// 途中で失敗したら、作った分は呼び出し側が Destroy で片付ける (Destroy はこの実行が作った分だけを消す)。
// 手順は「両方作成 → MAC → peer 指定 → 搬送側 up → ホスト側 up → IP」。確認から最後の手順までロックを持ち続ける。
func (p *Pair) Create() error {
	p.created = map[string]bool{}
	if p.runID == "" {
		var b [16]byte
		if _, err := rand.Read(b[:]); err != nil {
			return fmt.Errorf("実行の識別子を作れない: %w", err)
		}
		p.runID = hex.EncodeToString(b[:])
	}
	// 自分の開始識別を記録できなければ、後で「生存」と確認してもらえない。作る前に止める。
	p.self = p.sys().Process(p.selfPID())
	if p.self.State != ProcAlive || p.self.Start == "" {
		return fmt.Errorf("自分のプロセス (pid=%d) の開始識別を取れないので始めない: %v", p.selfPID(), p.self.Err)
	}
	dir := p.stateDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("所有記録の置き場所を作れない: %w", err)
	}
	lk, err := acquire(dir, p.lockWait())
	if err != nil {
		return fmt.Errorf("何も作らない: %w", err)
	}
	defer lk.release()

	names := []string{p.Host, p.Carrier}
	for _, n := range names {
		if _, ok := p.sys().MAC(n); ok {
			return fmt.Errorf("%s: %w (先行する実行が稼働中か、前回の残り。自動では消さない。残りなら残骸回収のコマンドを実行する)", n, ErrExists)
		}
	}
	// インターフェースは無いが記録だけ残っている: 他の実行が作成の途中で死んだか、外から destroy された。
	// どちらかをここでは決めない (所有者の生死の判定は Reclaim だけが行う)。
	for _, n := range names {
		ok, err := recordExists(dir, n)
		if err != nil {
			return fmt.Errorf("%s の所有記録を確かめられない: %w", n, err)
		}
		if !ok {
			continue
		}
		if o, err := readOwner(dir, n); err == nil && o.Run == p.runID {
			if err := p.removeOwn(n); err != nil { // この実行自身の前回の試行の残り
				return err
			}
			continue
		}
		return fmt.Errorf("%s: %w (%s)。上書きしない。残骸回収のコマンドを実行する", n, ErrOwned, describeRecord(dir, n))
	}
	macOf := map[string]net.HardwareAddr{p.Host: p.HostMAC, p.Carrier: p.CarrierMAC}
	steps := [][]string{
		{p.Host, "create"},
		{p.Carrier, "create"},
		{p.Host, "lladdr", p.HostMAC.String()},
		{p.Carrier, "lladdr", p.CarrierMAC.String()},
		{p.Host, "peer", p.Carrier},
		{p.Carrier, "mtu", fmt.Sprint(p.MTU), "up"},
		{p.Host, "mtu", fmt.Sprint(p.MTU), "up"},
		{p.Host, "inet", p.HostCIDR, "alias"},
	}
	for _, s := range steps {
		if s[1] == "create" {
			if err := p.writeOwner(s[0], macOf[s[0]]); err != nil {
				return err
			}
		}
		if err := p.run(s...); err != nil {
			if s[1] == "create" {
				p.removeOwn(s[0]) // 作れなかったので、自分が書いた記録は残さない
			}
			return err
		}
		if s[1] == "create" {
			p.created[s[0]] = true
		}
	}
	p.mtuMu.Lock()
	p.curMTU = p.MTU
	p.mtuMu.Unlock()
	return nil
}

// SetMTU は稼働中の feth の対の MTU を変更する (BPF は開いたまま維持される)。
// 下げるときは Host → Carrier、上げるときは Carrier → Host の順に変える。
// 2 本目で失敗した場合は 1 本目の巻き戻しを試み、curMTU を不定 (0) にして次回確実に両方へ再適用する。
func (p *Pair) SetMTU(mtu int) error {
	if mtu < 576 || mtu > 1500 {
		return fmt.Errorf("mtu %d が範囲外 (576〜1500)", mtu)
	}
	p.mtuMu.Lock()
	defer p.mtuMu.Unlock()
	prev := p.curMTU
	if prev == mtu {
		return nil
	}
	first, second := p.Carrier, p.Host
	if prev > 0 && mtu < prev {
		first, second = p.Host, p.Carrier
	}
	s := fmt.Sprint(mtu)
	if err := p.run(first, "mtu", s); err != nil {
		return err
	}
	if err := p.run(second, "mtu", s); err != nil {
		if prev >= 576 && prev <= 1500 {
			_ = p.run(first, "mtu", fmt.Sprint(prev))
		}
		p.curMTU = 0
		return err
	}
	p.curMTU = mtu
	return nil
}

func describeRecord(dir, name string) string {
	o, err := readOwner(dir, name)
	if err != nil {
		return fmt.Sprintf("記録を読めない: %v", err)
	}
	return fmt.Sprintf("pid=%d %s 作成 %s", o.PID, o.Tool, o.Created)
}

// writeOwner は name の所有記録を作る。既に記録があれば (誰のものでも) 上書きせず ErrOwned で返す。
// 中身を書き終えた一時ファイルを hard link で置くので、「無ければ作る」が 1 回の操作で決まり、
// 書きかけの記録が見えることもない。呼び出しはロックの中から行う。
func (p *Pair) writeOwner(name string, mac net.HardwareAddr) error {
	dir := p.stateDir()
	b, _ := json.Marshal(Owner{
		Run: p.runID, PID: p.selfPID(), Start: p.self.Start, Tool: p.self.Comm,
		MAC: mac.String(), Created: time.Now().Format(time.RFC3339),
	})
	tmp := filepath.Join(dir, "."+name+"."+p.runID+".tmp")
	if err := os.WriteFile(tmp, append(b, '\n'), 0o644); err != nil {
		return fmt.Errorf("所有記録を書けない (%s): %w", name, err)
	}
	defer os.Remove(tmp)
	if err := os.Link(tmp, ownerPath(dir, name)); err != nil {
		if os.IsExist(err) {
			return fmt.Errorf("%s: %w (%s)。上書きしない", name, ErrOwned, describeRecord(dir, name))
		}
		return fmt.Errorf("所有記録を置けない (%s): %w", name, err)
	}
	return nil
}

// removeOwn は name の所有記録を、この実行の Run を持つときだけ消す。
// 他の実行の記録・読めない記録は消さずにエラーで返す。記録が無ければ何もしない。呼び出しはロックの中から行う。
func (p *Pair) removeOwn(name string) error {
	dir := p.stateDir()
	o, err := readOwner(dir, name)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		p.Logf("%s の所有記録を読めないので消さない: %v", name, err)
		return fmt.Errorf("%s の所有記録を読めないので消さない: %w", name, err)
	}
	if p.runID == "" || o.Run != p.runID {
		p.Logf("%s の所有記録はこの実行のものではない (pid=%d %s)。消さない", name, o.PID, o.Tool)
		return fmt.Errorf("%s: %w (pid=%d %s)。消さない", name, ErrOwned, o.PID, o.Tool)
	}
	if err := os.Remove(ownerPath(dir, name)); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("%s の所有記録を消せない: %w", name, err)
	}
	return nil
}

// ErrNotOwner は、破棄しようとしたインターフェースの現在の所有記録が、この実行のものでない
// (別の実行のもの・記録が無い・記録を読めない) ので破棄しなかったことを表す。
var ErrNotOwner = errors.New("現在の所有記録がこの実行のものでない")

// destroyError は Destroy が残したものの一覧。所有の不一致が 1 つでもあれば errors.Is(err, ErrNotOwner) が真になる。
type destroyError struct {
	msgs     []string
	notOwner bool
}

func (e *destroyError) Error() string { return strings.Join(e.msgs, "; ") }

func (e *destroyError) Is(target error) bool { return e.notOwner && target == ErrNotOwner }

// ownsNow は、name の現在の所有記録がこの実行のものかを確かめる。違えば理由を返す。呼び出しはロックの中から行う。
func (p *Pair) ownsNow(name string) (bool, string) {
	o, err := readOwner(p.stateDir(), name)
	switch {
	case os.IsNotExist(err):
		return false, "所有記録が無い"
	case err != nil:
		return false, fmt.Sprintf("所有記録を読めない: %v", err)
	case p.runID == "" || o.Run != p.runID:
		return false, fmt.Sprintf("所有記録は別の実行のもの (pid=%d %s 作成 %s)", o.PID, o.Tool, o.Created)
	}
	return true, ""
}

// Destroy は、この実行が create したインターフェースだけを破棄する。
// この実行が作っていない同名のインターフェースには触れず、残っていてもエラーにしない
// (それは先行する実行のもので、この実行の片付けの対象ではない)。
//
// 「この実行が作った」はメモリ内の一覧 (created) だけでは決めない。破棄の直前に、ロックの中で現在の所有記録を
// 読み直し、記録の Run がこの実行のものと一致するインターフェースだけを破棄する。一覧に載った後で、外部の操作が
// インターフェースと記録を消し、別の実行が同じ名前で作り直していることがあり、一覧だけで決めるとその実行の
// インターフェースを消してしまう。記録が別の実行のもの・無い・読めない場合は、そのインターフェースを破棄せず、
// 理由を付けて ErrNotOwner で返す (確認できないことを「自分のもの」と見なさない。一覧からも外さない)。
//
// この実行が作ったものが残ったとき・所有を確認できず破棄しなかったとき・破棄した後に自分の所有記録を
// 消せなかったときにエラーで返す。ロックを取れなければ、何も破棄せずにエラーで返す
// (残った分は、所有者が死んだ後に Reclaim で回収できる)。
func (p *Pair) Destroy() error {
	if len(p.created) == 0 {
		return nil
	}
	lk, err := acquire(p.stateDir(), p.lockWait())
	if err != nil {
		return fmt.Errorf("破棄しない (%s が残っている): %w", strings.Join(p.Created(), " "), err)
	}
	defer lk.release()
	de := &destroyError{}
	for _, n := range []string{p.Host, p.Carrier} {
		if !p.created[n] {
			continue
		}
		if _, ok := p.sys().MAC(n); !ok {
			// インターフェースはもう無い (外から破棄された)。破棄するものは無いので、自分の記録が残っていれば消すだけ。
			delete(p.created, n)
			p.removeOwn(n) // 自分の記録でなければ消さない (理由はログに出る。この実行のものは残っていないのでエラーにしない)
			continue
		}
		if own, why := p.ownsNow(n); !own {
			p.Logf("%s を破棄しない: %s", n, why)
			de.msgs = append(de.msgs, fmt.Sprintf("%s を破棄しない: %v (%s)", n, ErrNotOwner, why))
			de.notOwner = true
			continue
		}
		if err := p.run(n, "destroy"); err != nil {
			de.msgs = append(de.msgs, err.Error())
		}
		if _, ok := p.sys().MAC(n); ok {
			de.msgs = append(de.msgs, n+" が残っている")
			continue
		}
		delete(p.created, n)
		// 記録はロックの中で自分のものと確かめた直後なので、ここで消せないのは置き場所の障害。次の起動が
		// 「他の実行の所有記録が残っている」で止まるので、ログだけにせず戻り値に出す。
		if err := p.removeOwn(n); err != nil {
			de.msgs = append(de.msgs, err.Error())
		}
	}
	if len(de.msgs) > 0 {
		return de
	}
	return nil
}

// Created は、この実行が作ってまだ破棄していないインターフェース名を返す。
func (p *Pair) Created() []string {
	var out []string
	for _, n := range []string{p.Host, p.Carrier} {
		if p.created[n] {
			out = append(out, n)
		}
	}
	return out
}

// judgeOwner は所有記録の所有者の状態を決める。「死亡」と答えるのは、pid のプロセスが居ないと確認できたときと、
// pid は生きているが開始識別が記録と違う (pid が別のプロセスに再利用された) ときだけ。
// 実行ファイル名は死亡の根拠にしない。比べる材料が足りないときは「不明」。
func judgeOwner(sys System, o *Owner) (ProcState, string) {
	if o.PID <= 0 {
		return ProcUnknown, fmt.Sprintf("所有記録の pid (%d) が不正", o.PID)
	}
	info := sys.Process(o.PID)
	switch info.State {
	case ProcDead:
		return ProcDead, fmt.Sprintf("pid=%d のプロセスは居ない", o.PID)
	case ProcAlive:
		if o.Start == "" || info.Start == "" {
			return ProcUnknown, fmt.Sprintf("pid=%d (%s) は生きているが、開始識別を比べられない (記録=%q 現在=%q)。記録の実行名は %q", o.PID, info.Comm, o.Start, info.Start, o.Tool)
		}
		if o.Start != info.Start {
			return ProcDead, fmt.Sprintf("pid=%d は別のプロセス (%s 開始=%s) に再利用されている (記録の開始=%s)", o.PID, info.Comm, info.Start, o.Start)
		}
		if o.Tool != "" && o.Tool != info.Comm {
			return ProcUnknown, fmt.Sprintf("pid=%d は開始識別が一致するが、実行名が記録と違う (記録=%q 現在=%q)", o.PID, o.Tool, info.Comm)
		}
		return ProcAlive, fmt.Sprintf("pid=%d %s は稼働中 (開始=%s)", o.PID, info.Comm, info.Start)
	}
	return ProcUnknown, fmt.Sprintf("pid=%d の状態を確かめられない: %v", o.PID, info.Err)
}

// Reclaimer は残骸の回収 (明示的に呼ぶ別コマンド用)。
type Reclaimer struct {
	Sys      System // nil なら実機
	StateDir string // 空なら DefaultStateDir
	Logf     func(format string, args ...any)
	// Unowned は、所有記録が無い (または記録と MAC が合わない・記録を読めない) 印つきのインターフェースも回収の対象にする。
	// その場合でも、このツールのプロセスが 1 つでも動いていれば回収しない。プロセスの一覧を取れなければ回収しない。
	Unowned bool
	// SelfPID は「このツールのプロセス」から除く自分自身の pid。
	SelfPID  int
	LockWait time.Duration // 0 なら DefaultLockWait
}

// otherTools は、自分以外で動いているこのツールのプロセスを返す。該当するのは、新旧の実行名の接頭辞で始まるもの、
// 置き場所のどれかの所有記録に書かれた実行名と同じもの、自分自身と同じ実行名のもの
// (実行ファイルを別名で置いた場合に備える)。一覧を取れなければエラー。
func (r *Reclaimer) otherTools(sys System, dir string) ([]string, error) {
	procs, err := sys.Processes()
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	if ents, err := os.ReadDir(dir); err == nil {
		for _, e := range ents {
			if n := e.Name(); strings.HasSuffix(n, ".json") && !strings.HasPrefix(n, ".") {
				if o, err := readOwner(dir, strings.TrimSuffix(n, ".json")); err == nil && o.Tool != "" {
					names[o.Tool] = true
				}
			}
		}
	}
	for _, p := range procs {
		if p.PID == r.SelfPID && p.Comm != "" {
			names[p.Comm] = true
		}
	}
	var out []string
	for _, p := range procs {
		if p.PID == r.SelfPID {
			continue
		}
		if strings.HasPrefix(p.Comm, ToolFamily) || strings.HasPrefix(p.Comm, legacyToolFamily) || names[p.Comm] {
			out = append(out, fmt.Sprintf("%d(%s)", p.PID, p.Comm))
		}
	}
	sort.Strings(out)
	return out, nil
}

// Reclaim は names のうち「このツールの残骸で、所有者の死亡を確認できた」ものだけを破棄する。
// 回収しなかったもの・回収に失敗したものがあればエラーで返す。インターフェースも所有記録も無い名前は何もしない。
// 所有者が稼働中・不明のものには手を付けない (インターフェースも所有記録も)。
func (r *Reclaimer) Reclaim(names ...string) error {
	sys := r.Sys
	if sys == nil {
		sys = Real
	}
	dir := r.StateDir
	if dir == "" {
		dir = DefaultStateDir
	}
	wait := r.LockWait
	if wait <= 0 {
		wait = DefaultLockWait
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("所有記録の置き場所を作れない。何も回収しない: %w", err)
	}
	lk, err := acquire(dir, wait)
	if err != nil {
		r.Logf("reclaim: 何も回収しない: %v", err)
		return fmt.Errorf("何も回収しない: %w", err)
	}
	defer lk.release()

	var errs []string
	refuse := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		r.Logf("reclaim: %s", msg)
		errs = append(errs, msg)
	}
	// noTools は -unowned の前提 (このツールのプロセスが他に動いていない) を確かめる。
	noTools := func(n string) bool {
		others, err := r.otherTools(sys, dir)
		if err != nil {
			refuse("%s: 稼働中のプロセスの一覧を取れない (%v)。このツールが動いていないことを確かめられないので破棄しない", n, err)
			return false
		}
		if len(others) > 0 {
			refuse("%s は所有記録と対応が取れないが、このツールのプロセスが動いている (%s)。破棄しない", n, strings.Join(others, " "))
			return false
		}
		return true
	}
	removeRecord := func(n string) {
		if err := os.Remove(ownerPath(dir, n)); err != nil && !os.IsNotExist(err) {
			refuse("%s の所有記録を消せない: %v", n, err)
		}
	}
	for _, n := range names {
		mac, exists := sys.MAC(n)
		hasRec, serr := recordExists(dir, n)
		if serr != nil {
			refuse("%s の所有記録を確かめられない: %v", n, serr)
			continue
		}
		var o *Owner
		var rerr error
		if hasRec {
			o, rerr = readOwner(dir, n)
		}

		if !exists {
			// インターフェースは無い。残った記録は、所有者の死亡を確認できたときだけ消す。
			switch {
			case !hasRec:
				r.Logf("reclaim: %s は無い", n)
			case rerr != nil:
				if !r.Unowned {
					refuse("%s は無いが、読めない所有記録が残っている (%v)。稼働中の実行が無いことを確かめたうえで -unowned を付ける", n, rerr)
				} else if noTools(n) {
					removeRecord(n)
					r.Logf("reclaim: %s は無い。読めない所有記録を -unowned により消した", n)
				}
			default:
				st, why := judgeOwner(sys, o)
				if st != ProcDead {
					refuse("%s は無いが、所有記録の所有者の死亡を確認できない (%s)。記録を消さない", n, why)
				} else {
					removeRecord(n)
					r.Logf("reclaim: %s は無い。残っていた所有記録を消した (%s)", n, why)
				}
			}
			continue
		}
		if !bytes.HasPrefix(mac, MACPrefix) {
			refuse("%s は MAC %s でこのツールの印が無い。破棄しない", n, mac)
			continue
		}
		owned := hasRec && rerr == nil && strings.EqualFold(o.MAC, mac.String())
		if owned {
			st, why := judgeOwner(sys, o)
			switch st {
			case ProcAlive:
				refuse("%s は稼働中の実行のもの (%s)。破棄しない", n, why)
				continue
			case ProcDead:
				r.Logf("reclaim: %s の所有者はもう居ない (%s)。回収する", n, why)
			default:
				refuse("%s の所有者の生死を確認できない (%s)。破棄しない", n, why)
				continue
			}
		} else {
			if !r.Unowned {
				refuse("%s (MAC %s) は所有記録と対応が取れない。稼働中の実行が無いことを確かめたうえで -unowned を付ける", n, mac)
				continue
			}
			// 読める記録があるのに MAC が合わない: その記録の所有者の死亡も確認できなければ手を付けない。
			if hasRec && rerr == nil {
				if st, why := judgeOwner(sys, o); st != ProcDead {
					refuse("%s (MAC %s) は所有記録の MAC (%s) と合わず、記録の所有者の死亡も確認できない (%s)。破棄しない", n, mac, o.MAC, why)
					continue
				}
			}
			if !noTools(n) {
				continue
			}
			r.Logf("reclaim: %s (MAC %s) は所有記録と対応が取れないが、稼働中の実行も無い。-unowned により回収する", n, mac)
		}
		msg, err := sys.Ifconfig(n, "destroy")
		if err != nil {
			refuse("ifconfig %s destroy 失敗: %v %s", n, err, msg)
			continue
		}
		if _, still := sys.MAC(n); still {
			refuse("%s が残っている", n)
			continue
		}
		removeRecord(n)
		r.Logf("reclaim: %s を破棄した", n)
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}
