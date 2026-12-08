package feth

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

type fakeProc struct{ comm, start string }

// fakeSys は ifconfig と OS の代役。インターフェースの表を持ち、指定した手順で失敗させられる。
type fakeSys struct {
	mu       sync.Mutex
	ifs      map[string]net.HardwareAddr
	failAt   string // "feth1 create" のように「名前 操作」で指定した手順を失敗させる
	calls    []string
	destroys []string
	procs    map[int]fakeProc // 生きているプロセス
	procErr  map[int]error    // この pid への問い合わせは失敗する (不明)
	listErr  error            // プロセスの一覧の取得は失敗する
	// lieAbsent[名前] = 回数: その回数だけ、あるインターフェースを「無い」と答える
	// (別の実行が作る前に済ませた確認の結果を、作った後まで持ち越した状態の再現)。
	lieAbsent map[string]int
	// hook は ifconfig の各手順の直前に呼ぶ (途中で止める・異常終了させる位置を決める)。
	hook func(call string)
}

const selfStart = "1000.000001"

func newFake() *fakeSys {
	return &fakeSys{
		ifs:       map[string]net.HardwareAddr{},
		procs:     map[int]fakeProc{os.Getpid(): {"lovyanvpn-stage1", selfStart}},
		procErr:   map[int]error{},
		lieAbsent: map[string]int{},
	}
}

func (f *fakeSys) Ifconfig(args ...string) (string, error) {
	call := strings.Join(args, " ")
	f.mu.Lock()
	hook := f.hook
	f.mu.Unlock()
	if hook != nil {
		hook(call)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, call)
	if f.failAt != "" && strings.HasPrefix(call, f.failAt) {
		return "injected failure", errors.New("exit status 1")
	}
	name, op := args[0], args[1]
	switch op {
	case "create":
		if _, ok := f.ifs[name]; ok {
			return "exists", errors.New("exit status 1")
		}
		f.ifs[name] = net.HardwareAddr{0x66, 0x65, 0x74, 0x68, 0, 1} // 既定の MAC (印なし)
	case "lladdr":
		m, err := net.ParseMAC(args[2])
		if err != nil {
			return "", err
		}
		f.ifs[name] = m
	case "destroy":
		if _, ok := f.ifs[name]; !ok {
			return "no such interface", errors.New("exit status 1")
		}
		delete(f.ifs, name)
		f.destroys = append(f.destroys, name)
	}
	return "", nil
}

func (f *fakeSys) MAC(name string) (net.HardwareAddr, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.lieAbsent[name] > 0 {
		f.lieAbsent[name]--
		return nil, false
	}
	m, ok := f.ifs[name]
	return m, ok
}

func (f *fakeSys) Process(pid int) ProcInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.procErr[pid]; err != nil {
		return ProcInfo{Err: err}
	}
	p, ok := f.procs[pid]
	if !ok {
		return ProcInfo{State: ProcDead}
	}
	return ProcInfo{State: ProcAlive, Comm: p.comm, Start: p.start}
}

func (f *fakeSys) Processes() ([]Proc, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.listErr != nil {
		return nil, f.listErr
	}
	var out []Proc
	for pid, p := range f.procs {
		out = append(out, Proc{PID: pid, Comm: p.comm})
	}
	return out, nil
}

func (f *fakeSys) snapshot() (ifs map[string]string, destroys, calls []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	ifs = map[string]string{}
	for k, v := range f.ifs {
		ifs[k] = v.String()
	}
	return ifs, append([]string(nil), f.destroys...), append([]string(nil), f.calls...)
}

func mac(last byte) net.HardwareAddr { return net.HardwareAddr{0x02, 0x6f, 0x76, 0x01, 0, last} }

func quiet(string, ...any) {}

func newPair(sys System, dir string, last byte) *Pair {
	return &Pair{
		Host: "feth1", Carrier: "feth2", HostMAC: mac(last), CarrierMAC: mac(last + 0x10),
		HostCIDR: "10.99.9.1/24", MTU: 1400, Sys: sys, StateDir: dir,
		Logf: quiet,
	}
}

// newRun は「別のプロセスとして動く実行」の代役 (pid と実行名を指定する)。同じ鍵から MAC が決まる前提で、MAC は共通。
func newRun(sys *fakeSys, dir string, pid int, comm string) *Pair {
	sys.mu.Lock()
	sys.procs[pid] = fakeProc{comm, fmt.Sprintf("%d.000000", 2000+pid)}
	sys.mu.Unlock()
	p := newPair(sys, dir, 1)
	p.pid = pid
	return p
}

// die は実行の異常終了 (プロセスが消える。片付けは走らない)。
func die(sys *fakeSys, pid int) {
	sys.mu.Lock()
	delete(sys.procs, pid)
	sys.mu.Unlock()
}

func mustOwner(t *testing.T, dir, name string) *Owner {
	t.Helper()
	o, err := readOwner(dir, name)
	if err != nil {
		t.Fatalf("%s の所有記録を読めない: %v", name, err)
	}
	return o
}

func noRecord(t *testing.T, dir string, names ...string) {
	t.Helper()
	for _, n := range names {
		if _, err := os.Stat(ownerPath(dir, n)); !os.IsNotExist(err) {
			t.Fatalf("%s の所有記録が残っている", n)
		}
	}
}

func TestCreateDestroy(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	p := newPair(sys, dir, 1)
	if err := p.Create(); err != nil {
		t.Fatal(err)
	}
	if len(sys.ifs) != 2 || sys.ifs["feth1"].String() != mac(1).String() {
		t.Fatalf("ifs=%v", sys.ifs)
	}
	o := mustOwner(t, dir, "feth1")
	if o.PID != os.Getpid() || o.MAC != mac(1).String() || o.Run == "" || o.Run != p.runID || o.Start != selfStart || o.Tool != "lovyanvpn-stage1" {
		t.Fatalf("owner=%+v", o)
	}
	if err := p.Destroy(); err != nil {
		t.Fatal(err)
	}
	if len(sys.ifs) != 0 {
		t.Fatalf("残っている: %v", sys.ifs)
	}
	noRecord(t, dir, "feth1", "feth2")
	if err := p.Destroy(); err != nil { // 2 回目は何もしない
		t.Fatal(err)
	}
	// 一時ファイルを残していない (ロックのファイルだけが残る)
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != lockName {
		t.Fatalf("置き場所に余計なものが残っている: %v", ents)
	}
}

// 自分の開始識別を取れなければ、何も作らない (後で生存を確認してもらえない記録を残さない)。
func TestCreateNeedsOwnIdentity(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	sys.procErr[os.Getpid()] = errors.New("sysctl failed")
	p := newPair(sys, dir, 1)
	if err := p.Create(); err == nil {
		t.Fatal("始めてしまった")
	}
	if len(sys.calls) != 0 {
		t.Fatalf("ifconfig を呼んだ: %v", sys.calls)
	}
	noRecord(t, dir, "feth1", "feth2")
}

// 二重起動 (順次): 2 本目は何も作らずに失敗し、片付けを呼んでも 1 本目の NIC は残る。
func TestSecondRunLeavesFirstRunAlone(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	first := newPair(sys, dir, 1)
	if err := first.Create(); err != nil {
		t.Fatal(err)
	}
	second := newPair(sys, dir, 2)
	err := second.Create()
	if !errors.Is(err, ErrExists) {
		t.Fatalf("2 本目が中止されない: %v", err)
	}
	if err := second.Destroy(); err != nil {
		t.Fatalf("2 本目の片付けがエラー: %v", err)
	}
	if len(sys.destroys) != 0 {
		t.Fatalf("2 本目が破棄を実行した: %v", sys.destroys)
	}
	if len(sys.ifs) != 2 || sys.ifs["feth1"].String() != mac(1).String() {
		t.Fatalf("1 本目の NIC が変わった: %v", sys.ifs)
	}
	if o := mustOwner(t, dir, "feth1"); o.MAC != mac(1).String() || o.Run != first.runID {
		t.Fatalf("1 本目の所有記録が変わった: %+v", o)
	}
}

// 搬送側だけが既にある (印つき): 何も作らず中止し、既存の搬送側は消さない。
func TestExistingCarrierIsNotDestroyed(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	sys.ifs["feth2"] = mac(0x77)
	p := newPair(sys, dir, 1)
	if err := p.Create(); !errors.Is(err, ErrExists) {
		t.Fatalf("中止されない: %v", err)
	}
	p.Destroy()
	if _, ok := sys.ifs["feth2"]; !ok || len(sys.destroys) != 0 {
		t.Fatalf("既存の搬送側を消した: ifs=%v destroys=%v", sys.ifs, sys.destroys)
	}
	if _, ok := sys.ifs["feth1"]; ok {
		t.Fatal("ホスト側を作ってしまった")
	}
}

// 途中失敗: その実行が作った分だけ片付く。
func TestPartialFailureRollsBackOnlyOwn(t *testing.T) {
	for _, tc := range []struct {
		failAt string
		want   []string // 破棄されるべきもの
	}{
		{"feth1 create", nil},
		{"feth2 create", []string{"feth1"}},
		{"feth1 lladdr", []string{"feth1", "feth2"}},
		{"feth1 inet", []string{"feth1", "feth2"}},
	} {
		t.Run(tc.failAt, func(t *testing.T) {
			sys, dir := newFake(), t.TempDir()
			sys.ifs["feth9"] = mac(0x55) // 無関係な別の実行の NIC
			sys.failAt = tc.failAt
			p := newPair(sys, dir, 1)
			if err := p.Create(); err == nil {
				t.Fatal("失敗しない")
			}
			sys.failAt = ""
			if err := p.Destroy(); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(sys.destroys) != fmt.Sprint(tc.want) {
				t.Fatalf("destroys=%v want=%v", sys.destroys, tc.want)
			}
			if len(sys.ifs) != 1 {
				t.Fatalf("残り=%v", sys.ifs)
			}
			noRecord(t, dir, "feth1", "feth2")
		})
	}
}

// 破棄に失敗したら、この実行の分が残ったことをエラーで返す。
func TestDestroyFailureIsReported(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	p := newPair(sys, dir, 1)
	if err := p.Create(); err != nil {
		t.Fatal(err)
	}
	sys.failAt = "feth2 destroy"
	err := p.Destroy()
	if err == nil || !strings.Contains(err.Error(), "feth2 が残っている") {
		t.Fatalf("err=%v", err)
	}
	if got := fmt.Sprint(p.Created()); got != "[feth2]" {
		t.Fatalf("Created=%s", got)
	}
	if o := mustOwner(t, dir, "feth2"); o.Run != p.runID { // 残った NIC の記録は残す (後で回収できるように)
		t.Fatalf("owner=%+v", o)
	}
}

// 同時起動: A が「記録の書込み → ifconfig create」の間で止まっている間、B の Create も回収も先へ進めない。
// A が終わると、B は既存の NIC を見て何も作らずに中止し、回収は稼働中の A の NIC に手を付けない。
func TestConcurrentCreateIsExclusive(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
	b := newRun(sys, dir, 1002, "lovyanvpn-stage1")

	reached, resume := make(chan struct{}), make(chan struct{})
	var once sync.Once
	sys.hook = func(call string) {
		if call == "feth1 create" {
			once.Do(func() { close(reached); <-resume })
		}
	}
	aDone := make(chan error, 1)
	go func() { aDone <- a.Create() }()
	<-reached // A は feth1 の記録を書き終え、create の直前で止まっている

	// 待ち時間を短くした B と回収は、ロックを取れずに、何も触らずに戻る。
	bShort := newRun(sys, dir, 1003, "lovyanvpn-stage1")
	bShort.LockWait = 60 * time.Millisecond
	if err := bShort.Create(); !errors.Is(err, ErrLocked) {
		t.Fatalf("ロック待ちの時間切れにならない: %v", err)
	}
	rShort := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet, LockWait: 60 * time.Millisecond, Unowned: true}
	if err := rShort.Reclaim("feth1", "feth2"); !errors.Is(err, ErrLocked) {
		t.Fatalf("回収がロック待ちの時間切れにならない: %v", err)
	}
	if o := mustOwner(t, dir, "feth1"); o.Run != a.runID {
		t.Fatalf("A の記録が変わった: %+v", o)
	}

	bDone, rDone := make(chan error, 1), make(chan error, 1)
	go func() { bDone <- b.Create() }()
	r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
	go func() { rDone <- r.Reclaim("feth1", "feth2") }()
	select {
	case err := <-bDone:
		t.Fatalf("A の作成の途中に B の Create が戻った: %v", err)
	case err := <-rDone:
		t.Fatalf("A の作成の途中に回収が戻った: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, _, calls := sys.snapshot(); len(calls) != 0 {
		t.Fatalf("A が止まっている間に ifconfig が呼ばれた: %v", calls)
	}

	close(resume)
	if err := <-aDone; err != nil {
		t.Fatalf("A: %v", err)
	}
	if err := <-bDone; !errors.Is(err, ErrExists) {
		t.Fatalf("B が中止されない: %v", err)
	}
	if err := <-rDone; err == nil {
		t.Fatal("稼働中の A の NIC を回収した")
	}
	if err := b.Destroy(); err != nil {
		t.Fatal(err)
	}
	ifs, destroys, _ := sys.snapshot()
	if len(ifs) != 2 || ifs["feth1"] != mac(1).String() || len(destroys) != 0 {
		t.Fatalf("A の NIC が変わった: ifs=%v destroys=%v", ifs, destroys)
	}
	for _, n := range []string{"feth1", "feth2"} {
		if o := mustOwner(t, dir, n); o.Run != a.runID || o.PID != 1001 {
			t.Fatalf("%s の記録が A のものでない: %+v", n, o)
		}
	}
}

// レビューの再現順序: A と B が同じ設定 (= 同じ MAC) で、どちらも「NIC は無い」という確認を済ませている。
// A が NIC を作って稼働し、遅れた B が A の所有記録を自分の pid で上書きしようとして、create の前に異常終了する。
// → B は A の記録を上書きできず、回収は稼働中の A の NIC を消さない。
func TestLateRunCannotOverwriteRecord(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
	if err := a.Create(); err != nil {
		t.Fatal(err)
	}
	_, _, before := sys.snapshot()

	b := newRun(sys, dir, 1002, "lovyanvpn-stage1")
	sys.lieAbsent["feth1"], sys.lieAbsent["feth2"] = 1, 1 // B の確認は A が作る前に済んでいた
	if err := b.Create(); !errors.Is(err, ErrOwned) {
		t.Fatalf("B が A の記録を見て中止しない: %v", err)
	}
	// 確認をすり抜けて記録の書込みまで進んだとしても、上書きできない。
	if err := b.writeOwner("feth1", b.HostMAC); !errors.Is(err, ErrOwned) {
		t.Fatalf("B が A の記録を上書きした: %v", err)
	}
	die(sys, 1002) // B は create の前に異常終了 (片付けは走らない)

	for _, n := range []string{"feth1", "feth2"} {
		if o := mustOwner(t, dir, n); o.Run != a.runID || o.PID != 1001 {
			t.Fatalf("%s の記録が A のものでなくなった: %+v", n, o)
		}
	}
	for _, unowned := range []bool{false, true} {
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet, Unowned: unowned, SelfPID: 4000}
		if err := r.Reclaim("feth1", "feth2"); err == nil {
			t.Fatalf("unowned=%v: 稼働中の A の NIC を回収した", unowned)
		}
	}
	ifs, destroys, after := sys.snapshot()
	if len(ifs) != 2 || len(destroys) != 0 || len(after) != len(before) {
		t.Fatalf("A の NIC に手を付けた: ifs=%v destroys=%v calls=%v", ifs, destroys, after[len(before):])
	}
	// A 自身は普通に片付けられる。
	if err := a.Destroy(); err != nil {
		t.Fatal(err)
	}
	noRecord(t, dir, "feth1", "feth2")
}

// 記録を書いた直後 (create の前) に異常終了した実行の記録は、次の実行には上書きできず、
// 回収が所有者の死亡を確認して消す。その後は普通に起動できる。
func TestCrashBetweenRecordAndCreate(t *testing.T) {
	sys, dir := newFake(), t.TempDir()
	b := newRun(sys, dir, 1002, "lovyanvpn-stage1")
	sys.hook = func(call string) {
		if call == "feth1 create" {
			panic("crash") // 異常終了の代役: この先の処理も片付けも走らない
		}
	}
	func() {
		defer func() { recover() }()
		b.Create()
	}()
	sys.hook = nil
	die(sys, 1002)
	if o := mustOwner(t, dir, "feth1"); o.PID != 1002 {
		t.Fatalf("owner=%+v", o)
	}

	a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
	if err := a.Create(); !errors.Is(err, ErrOwned) {
		t.Fatalf("A が B の記録を上書きした: %v", err)
	}
	if len(sys.ifs) != 0 {
		t.Fatalf("作ってしまった: %v", sys.ifs)
	}
	r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
	if err := r.Reclaim("feth1", "feth2"); err != nil {
		t.Fatalf("死んだ B の記録を回収できない: %v", err)
	}
	noRecord(t, dir, "feth1", "feth2")
	if err := a.Create(); err != nil {
		t.Fatal(err)
	}
	if err := r.Reclaim("feth1", "feth2"); err == nil || len(sys.ifs) != 2 {
		t.Fatalf("稼働中の A を回収した: err=%v ifs=%v", err, sys.ifs)
	}
}

// 自分の記録でないものは消せない。
func TestForeignRecordIsNotRemoved(t *testing.T) {
	t.Run("removeOwn は他の実行の記録を拒否する", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
		if err := a.Create(); err != nil {
			t.Fatal(err)
		}
		b := newRun(sys, dir, 1002, "lovyanvpn-stage1")
		b.runID = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		if err := b.removeOwn("feth1"); !errors.Is(err, ErrOwned) {
			t.Fatalf("拒否しない: %v", err)
		}
		fresh := newRun(sys, dir, 1003, "lovyanvpn-stage1") // 識別子をまだ持たない実行
		if err := fresh.removeOwn("feth1"); !errors.Is(err, ErrOwned) {
			t.Fatalf("識別子の無い実行が消した: %v", err)
		}
		if o := mustOwner(t, dir, "feth1"); o.Run != a.runID {
			t.Fatalf("owner=%+v", o)
		}
	})
	t.Run("読めない記録は消さない", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		os.WriteFile(ownerPath(dir, "feth1"), []byte("{broken"), 0o644)
		b := newRun(sys, dir, 1002, "lovyanvpn-stage1")
		if err := b.Create(); !errors.Is(err, ErrOwned) {
			t.Fatalf("読めない記録があるのに始めた: %v", err)
		}
		if b, _ := os.ReadFile(ownerPath(dir, "feth1")); string(b) != "{broken" {
			t.Fatalf("記録が変わった: %q", b)
		}
	})
	// 記録の無い既存の NIC (古い版の実行など) に対して、確認をすり抜けた B が create に失敗する:
	// B は自分が書いた記録だけを消し、片付けでも既存の NIC に触れない。
	t.Run("create に失敗した実行は自分の記録だけを消す", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		sys.ifs["feth1"], sys.ifs["feth2"] = mac(1), mac(0x11)
		b := newRun(sys, dir, 1002, "lovyanvpn-stage1")
		sys.lieAbsent["feth1"], sys.lieAbsent["feth2"] = 1, 1
		if err := b.Create(); err == nil {
			t.Fatal("失敗しない")
		}
		if err := b.Destroy(); err != nil {
			t.Fatal(err)
		}
		noRecord(t, dir, "feth1", "feth2")
		if len(sys.ifs) != 2 || len(sys.destroys) != 0 {
			t.Fatalf("既存の NIC に触れた: ifs=%v destroys=%v", sys.ifs, sys.destroys)
		}
	})
	// A が終わった後に同名で起動した C の記録を、A の遅れた片付けは消さない。
	t.Run("片付けは同名の別の実行の記録を消さない", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
		if err := a.Create(); err != nil {
			t.Fatal(err)
		}
		// 外から NIC と記録が消され、C が同名で起動した
		delete(sys.ifs, "feth1")
		delete(sys.ifs, "feth2")
		os.Remove(ownerPath(dir, "feth1"))
		os.Remove(ownerPath(dir, "feth2"))
		c := newRun(sys, dir, 1005, "lovyanvpn-stage1")
		if err := c.Create(); err != nil {
			t.Fatal(err)
		}
		a.removeOwn("feth1")
		if o := mustOwner(t, dir, "feth1"); o.Run != c.runID {
			t.Fatalf("C の記録が消えた/変わった: %+v", o)
		}
	})
}

// レビューの再現順序: A.Create → 外部の操作で A の NIC と所有記録が消える → C が同じ名前で作り直す → A.Destroy。
// A の一覧には名前が残っているが、現在の所有記録は C のものなので、A は C の NIC を破棄せず、戻り値で不一致を知らせる。
func TestStaleDestroyPreservesReplacement(t *testing.T) {
	replaced := func(t *testing.T) (*fakeSys, string, *Pair, *Pair) {
		sys, dir := newFake(), t.TempDir()
		a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
		if err := a.Create(); err != nil {
			t.Fatal(err)
		}
		sys.mu.Lock()
		delete(sys.ifs, "feth1")
		delete(sys.ifs, "feth2")
		sys.mu.Unlock()
		os.Remove(ownerPath(dir, "feth1"))
		os.Remove(ownerPath(dir, "feth2"))
		c := newRun(sys, dir, 1005, "lovyanvpn-stage1")
		if err := c.Create(); err != nil {
			t.Fatal(err)
		}
		return sys, dir, a, c
	}
	t.Run("作り直した別の実行の NIC を消さない", func(t *testing.T) {
		sys, dir, a, c := replaced(t)
		err := a.Destroy()
		ifs, destroys, _ := sys.snapshot()
		if len(ifs) != 2 || len(destroys) != 0 {
			t.Fatalf("C の NIC を消した: remaining=%v destroys=%v Destroy_error=%v", ifs, destroys, err)
		}
		if !errors.Is(err, ErrNotOwner) {
			t.Fatalf("戻り値で不一致が分からない: %v", err)
		}
		for _, n := range []string{"feth1", "feth2"} {
			if !strings.Contains(err.Error(), n+" を破棄しない") {
				t.Fatalf("%s を破棄しなかった理由が戻り値に無い: %v", n, err)
			}
			if o := mustOwner(t, dir, n); o.Run != c.runID {
				t.Fatalf("%s の記録が C のものでなくなった: %+v", n, o)
			}
		}
		// C 自身は普通に片付けられる。
		if err := c.Destroy(); err != nil {
			t.Fatal(err)
		}
		if ifs, _, _ := sys.snapshot(); len(ifs) != 0 {
			t.Fatalf("C の片付けで残った: %v", ifs)
		}
		noRecord(t, dir, "feth1", "feth2")
	})
	t.Run("片方だけ作り直されていれば、自分の分だけ消す", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
		if err := a.Create(); err != nil {
			t.Fatal(err)
		}
		// 搬送側の記録だけが別の実行のものに置き換わっている
		other := *mustOwner(t, dir, "feth2")
		other.Run, other.PID = "cccccccccccccccccccccccccccccccc", 1005
		b, _ := json.Marshal(other)
		os.WriteFile(ownerPath(dir, "feth2"), b, 0o644)
		err := a.Destroy()
		ifs, destroys, _ := sys.snapshot()
		if !errors.Is(err, ErrNotOwner) || fmt.Sprint(destroys) != "[feth1]" || len(ifs) != 1 {
			t.Fatalf("err=%v destroys=%v ifs=%v", err, destroys, ifs)
		}
		if got := fmt.Sprint(a.Created()); got != "[feth2]" {
			t.Fatalf("Created=%s", got)
		}
		noRecord(t, dir, "feth1")
	})
	for name, breakIt := range map[string]func(path string){
		"所有記録が無ければ消さない":   func(path string) { os.Remove(path) },
		"所有記録を読めなければ消さない": func(path string) { os.WriteFile(path, []byte("{broken"), 0o644) },
	} {
		t.Run(name, func(t *testing.T) {
			sys, dir := newFake(), t.TempDir()
			a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
			if err := a.Create(); err != nil {
				t.Fatal(err)
			}
			breakIt(ownerPath(dir, "feth1"))
			breakIt(ownerPath(dir, "feth2"))
			err := a.Destroy()
			ifs, destroys, _ := sys.snapshot()
			if !errors.Is(err, ErrNotOwner) || len(ifs) != 2 || len(destroys) != 0 {
				t.Fatalf("err=%v ifs=%v destroys=%v", err, ifs, destroys)
			}
		})
	}
	// NIC が外から消されただけ (作り直されていない) なら、破棄するものは無く、自分の記録を消して正常に終わる。
	t.Run("NIC が既に無ければ記録だけ片付ける", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		a := newRun(sys, dir, 1001, "lovyanvpn-stage1")
		if err := a.Create(); err != nil {
			t.Fatal(err)
		}
		sys.mu.Lock()
		delete(sys.ifs, "feth1")
		delete(sys.ifs, "feth2")
		sys.mu.Unlock()
		if err := a.Destroy(); err != nil {
			t.Fatal(err)
		}
		if _, destroys, _ := sys.snapshot(); len(destroys) != 0 {
			t.Fatalf("destroys=%v", destroys)
		}
		noRecord(t, dir, "feth1", "feth2")
	})
}

func TestReclaim(t *testing.T) {
	// setup は pid=1001 の実行 (実行名 comm) が NIC を作って稼働している状態を作る。
	setup := func(t *testing.T, comm string) (*fakeSys, string, *Pair) {
		sys, dir := newFake(), t.TempDir()
		p := newRun(sys, dir, 1001, comm)
		if err := p.Create(); err != nil {
			t.Fatal(err)
		}
		return sys, dir, p
	}
	intact := func(t *testing.T, sys *fakeSys, dir string) {
		t.Helper()
		if len(sys.ifs) != 2 || len(sys.destroys) != 0 {
			t.Fatalf("NIC に手を付けた: ifs=%v destroys=%v", sys.ifs, sys.destroys)
		}
		mustOwner(t, dir, "feth1")
		mustOwner(t, dir, "feth2")
	}

	t.Run("所有者が稼働中なら消さない", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn-stage1")
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err == nil {
			t.Fatal("稼働中なのに回収した")
		}
		intact(t, sys, dir)
	})
	// LaunchDaemon が使う正式な実行名 (stage1- の接頭辞でない名前) でも保護される。
	for _, comm := range []string{"lovyanvpn", "lovyanvpnd", "renamed-tool"} {
		t.Run("実行名が "+comm+" の所有者が稼働中なら消さない", func(t *testing.T) {
			sys, dir, _ := setup(t, comm)
			if o := mustOwner(t, dir, "feth1"); o.Tool != comm {
				t.Fatalf("owner=%+v", o)
			}
			for _, unowned := range []bool{false, true} {
				r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet, Unowned: unowned, SelfPID: 4000}
				if err := r.Reclaim("feth1", "feth2"); err == nil {
					t.Fatalf("unowned=%v: 稼働中なのに回収した", unowned)
				}
			}
			intact(t, sys, dir)
		})
	}
	t.Run("生存の問い合わせが失敗したら消さない", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn-stage1")
		sys.procErr[1001] = errors.New("sysctl: operation not permitted")
		for _, unowned := range []bool{false, true} {
			r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet, Unowned: unowned, SelfPID: 4000}
			err := r.Reclaim("feth1", "feth2")
			if err == nil || !strings.Contains(err.Error(), "確認できない") {
				t.Fatalf("unowned=%v: err=%v", unowned, err)
			}
		}
		intact(t, sys, dir)
		// 所有者が死んでいても、問い合わせが失敗する間は消さない
		die(sys, 1001)
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err == nil {
			t.Fatal("確かめられないのに回収した")
		}
		intact(t, sys, dir)
	})
	t.Run("所有者が居なければ回収する", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn-stage1")
		die(sys, 1001)
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err != nil {
			t.Fatal(err)
		}
		if len(sys.ifs) != 0 {
			t.Fatalf("ifs=%v", sys.ifs)
		}
		noRecord(t, dir, "feth1", "feth2")
	})
	t.Run("pid が再利用されていれば (開始識別が違う) 同じ実行名でも回収する", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn-stage1")
		sys.procs[1001] = fakeProc{"lovyanvpn-stage1", "9999.000000"}
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err != nil || len(sys.ifs) != 0 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
	})
	t.Run("開始識別が同じなら、実行名が違って見えても消さない", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn-stage1")
		sys.procs[1001] = fakeProc{"launchd", sys.procs[1001].start}
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err == nil {
			t.Fatal("実行名だけを根拠に回収した")
		}
		intact(t, sys, dir)
	})
	t.Run("開始識別の無い記録 (古い版) は、pid が生きていれば不明として消さない", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		sys.ifs["feth1"] = mac(1)
		os.WriteFile(ownerPath(dir, "feth1"), []byte(`{"pid":1001,"tool":"lovyanvpn-stage1","mac":"`+mac(1).String()+`","created":"x"}`), 0o644)
		sys.procs[1001] = fakeProc{"launchd", "5.000000"} // 古い判定なら「名前が違う = 死亡」で消していた
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1"); err == nil || len(sys.ifs) != 1 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
		die(sys, 1001) // pid が居ないと確認できれば回収する
		if err := r.Reclaim("feth1"); err != nil || len(sys.ifs) != 0 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
	})
	t.Run("印の無い NIC は消さない", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		sys.ifs["feth1"] = net.HardwareAddr{0x66, 0x65, 0x74, 0x68, 0, 1}
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet, Unowned: true}
		if err := r.Reclaim("feth1"); err == nil || len(sys.ifs) != 1 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
	})
	t.Run("記録の無い印つき NIC は -unowned が無ければ消さない", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		delete(sys.procs, os.Getpid())
		sys.ifs["feth1"] = mac(9)
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1"); err == nil || len(sys.ifs) != 1 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
		r.Unowned = true
		// 稼働中のツールがあれば -unowned でも消さない (正式な実行名でも)
		for _, comm := range []string{"lovyanvpn-stage0", "lovyanvpn", "ownvpn-stage1", "ownvpn"} {
			sys.procs[4242] = fakeProc{comm, "1.000000"}
			if err := r.Reclaim("feth1"); err == nil || len(sys.ifs) != 1 {
				t.Fatalf("稼働中の %s があるのに回収した: err=%v", comm, err)
			}
		}
		delete(sys.procs, 4242)
		// プロセスの一覧を取れなければ消さない
		sys.listErr = errors.New("sysctl failed")
		if err := r.Reclaim("feth1"); err == nil || len(sys.ifs) != 1 {
			t.Fatalf("一覧を取れないのに回収した: err=%v", err)
		}
		sys.listErr = nil
		// 回収コマンドと同じ実行名 (別名で置いたツール) のプロセスが動いていれば消さない
		sys.procs[777] = fakeProc{"renamed-tool", "2.000000"}
		sys.procs[778] = fakeProc{"renamed-tool", "3.000000"}
		r.SelfPID = 777
		if err := r.Reclaim("feth1"); err == nil || len(sys.ifs) != 1 {
			t.Fatalf("同じ実行名のプロセスがあるのに回収した: err=%v", err)
		}
		delete(sys.procs, 778) // 自分自身は数えない
		if err := r.Reclaim("feth1"); err != nil || len(sys.ifs) != 0 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
	})
	t.Run("-unowned は、他の所有記録にある実行名のプロセスが動いていれば消さない", func(t *testing.T) {
		sys, dir, _ := setup(t, "renamed-tool") // feth1/feth2 を別名のツールが持っている
		sys.ifs["feth7"] = mac(7)               // 記録の無い印つき NIC
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet, Unowned: true, SelfPID: os.Getpid()}
		delete(sys.procs, os.Getpid())
		if err := r.Reclaim("feth7"); err == nil || len(sys.ifs) != 3 {
			t.Fatalf("err=%v ifs=%v", err, sys.ifs)
		}
	})
	t.Run("記録と MAC が合わなければ所有物と見なさない", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn-stage1")
		sys.ifs["feth1"] = mac(0x99) // 記録の後に別の実行が作り直した想定
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1"); err == nil {
			t.Fatal("回収した")
		}
		// -unowned でも、記録の所有者が稼働中なら消さない (プロセスの名前の一覧に頼らない)
		sys.procs[1001] = fakeProc{"renamed-tool", sys.procs[1001].start}
		r.Unowned, r.SelfPID = true, 4000
		if err := r.Reclaim("feth1"); err == nil {
			t.Fatal("回収した")
		}
		if _, ok := sys.ifs["feth1"]; !ok {
			t.Fatal("消した")
		}
		mustOwner(t, dir, "feth1")
	})
	t.Run("無い名前は何もしない", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("NIC が無く記録だけ残っているとき、所有者の死亡を確認できたときだけ記録を消す", func(t *testing.T) {
		sys, dir, _ := setup(t, "lovyanvpn")
		delete(sys.ifs, "feth1")
		delete(sys.ifs, "feth2")
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1", "feth2"); err == nil { // 稼働中
			t.Fatal("稼働中の所有者の記録を消した")
		}
		mustOwner(t, dir, "feth1")
		sys.procErr[1001] = errors.New("x") // 不明
		if err := r.Reclaim("feth1", "feth2"); err == nil {
			t.Fatal("確かめられないのに記録を消した")
		}
		mustOwner(t, dir, "feth1")
		delete(sys.procErr, 1001)
		die(sys, 1001)
		if err := r.Reclaim("feth1", "feth2"); err != nil {
			t.Fatal(err)
		}
		noRecord(t, dir, "feth1", "feth2")
	})
	t.Run("NIC が無く読めない記録だけ残っているときは -unowned が要る", func(t *testing.T) {
		sys, dir := newFake(), t.TempDir()
		delete(sys.procs, os.Getpid())
		os.WriteFile(ownerPath(dir, "feth1"), []byte("{broken"), 0o644)
		r := &Reclaimer{Sys: sys, StateDir: dir, Logf: quiet}
		if err := r.Reclaim("feth1"); err == nil {
			t.Fatal("消した")
		}
		r.Unowned = true
		sys.procs[4242] = fakeProc{"lovyanvpn", "1.000000"}
		if err := r.Reclaim("feth1"); err == nil {
			t.Fatal("稼働中のツールがあるのに消した")
		}
		delete(sys.procs, 4242)
		if err := r.Reclaim("feth1"); err != nil {
			t.Fatal(err)
		}
		noRecord(t, dir, "feth1")
	})
}

// 実機への問い合わせ (root 不要・feth は使わない): 自分と子プロセスの 生存 / 死亡 を見分けられること。
func TestRealProcess(t *testing.T) {
	self := Real.Process(os.Getpid())
	if self.State != ProcAlive || self.Start == "" || self.Comm == "" {
		t.Fatalf("自分: %+v", self)
	}
	if again := Real.Process(os.Getpid()); again.Start != self.Start || again.Comm != self.Comm {
		t.Fatalf("開始識別が安定しない: %+v / %+v", self, again)
	}
	for _, pid := range []int{0, -1} {
		if got := Real.Process(pid); got.State != ProcUnknown {
			t.Fatalf("pid=%d: %+v", pid, got)
		}
	}
	procs, err := Real.Processes()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range procs {
		if p.PID == os.Getpid() && p.Comm == self.Comm {
			found = true
		}
	}
	if !found {
		t.Fatalf("一覧に自分が居ない (%d 件)", len(procs))
	}

	cmd := exec.Command("/bin/sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := cmd.Process.Pid
	child := Real.Process(pid)
	if child.State != ProcAlive || child.Comm != "sleep" || child.Start == "" {
		cmd.Process.Kill()
		cmd.Wait()
		t.Fatalf("子: %+v", child)
	}
	cmd.Process.Kill()
	// 終了済みで親の回収待ち (zombie) は「死亡」。終了の反映を少し待つ。
	var z ProcInfo
	for i := 0; i < 100; i++ {
		if z = Real.Process(pid); z.State == ProcDead {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if z.State != ProcDead {
		t.Fatalf("終了した子 (回収前): %+v", z)
	}
	cmd.Wait()
	if got := Real.Process(pid); got.State != ProcDead {
		t.Fatalf("回収後の子: %+v", got)
	}
}
