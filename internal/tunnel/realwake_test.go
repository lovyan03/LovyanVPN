package tunnel

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// 復帰の検出を、製品と同じ時計 (time.Now。壁時計と単調時刻の両方を含む値) のままで確かめる。
//
// スリープからの復帰では、time.Now の値のうち壁時計の成分だけが大きく進み、単調時刻の成分は進まない。
// time.Time の公開の操作ではこの形の値を作れない (Add は両方の成分を同じだけ動かし、Round などは単調時刻の成分を
// 捨てる)。clock_test.go / wake_test.go の skewClock は Add でずらすので、単調時刻の成分も一緒に動く。壁時計の差を
// Time.Sub で求める実装は、その単調時刻の成分の飛びを見て発火するので、skewClock の試験では通るのに、実際の復帰では
// 発火しない。
//
// ここでは値を作らず、プロセスが読む壁時計そのものを動かす: 試験の子プロセスに testdata/wallshift.c の dylib を
// 差し込み、OS の壁時計の読み (clock_gettime(CLOCK_REALTIME)) だけを途中から 1 時間進める。単調時刻
// (mach_absolute_time) には触れない。Engine の時計は差し替えない。機体の時計は変えない。

const (
	wallShiftChildEnv  = "LOVYANVPN_WALLSHIFT_CHILD"
	wallShiftMarkerEnv = "LOVYANVPN_WALLSHIFT_MARKER" // testdata/wallshift.c と同じ名前
	wallShiftOKLine    = "wallshift-child: 壁時計だけの前進で復帰を検出した"
)

func TestWakeOnRealClockWallOnlyAdvance(t *testing.T) {
	if os.Getenv(wallShiftChildEnv) == "1" {
		wallShiftChild(t)
		return
	}
	if runtime.GOOS != "darwin" {
		t.Skip("macOS の dyld の差し込みを使う")
	}
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skipf("cc が無いので、壁時計を動かす dylib を作れない: %v", err)
	}
	dir := t.TempDir()
	lib := filepath.Join(dir, "wallshift.dylib")
	if out, err := exec.Command(cc, "-dynamiclib", "-o", lib, filepath.Join("testdata", "wallshift.c")).CombinedOutput(); err != nil {
		t.Skipf("壁時計を動かす dylib を作れない (この試験は未実施): %v\n%s", err, out)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestWakeOnRealClockWallOnlyAdvance$", "-test.v", "-test.count=1")
	cmd.Env = append(os.Environ(), wallShiftChildEnv+"=1", wallShiftMarkerEnv+"="+filepath.Join(dir, "marker"), "DYLD_INSERT_LIBRARIES="+lib)
	out, err := cmd.CombinedOutput()
	t.Logf("子プロセスの出力:\n%s", out)
	if err != nil || !strings.Contains(string(out), wallShiftOKLine) {
		t.Fatalf("壁時計だけが進んだとき、復帰を検出しなかった (子プロセス: %v)", err)
	}
}

func wallShiftChild(t *testing.T) {
	var ilog logSink
	w := newWorld(t)
	rc, ic := listen(t), listen(t)
	rcfg, icfg := w.responder(), w.initiator(addrOf(rc))
	quietTimers(&rcfg)
	quietTimers(&icfg)
	icfg.Logf = ilog.logf
	r, i := startNode(t, rcfg, rc), startNode(t, icfg, ic) // 時計は差し替えない (製品と同じ time.Now)
	waitFor(t, "ハンドシェイク", 2*time.Second, func() bool { return i.e.Established() && r.e.Established() })
	time.Sleep(50 * time.Millisecond)
	if i.e.St.HsInitTx.Load() != 1 || i.e.St.Wake.Load() != 0 || r.e.St.Wake.Load() != 0 {
		t.Fatalf("壁時計を動かす前に余計な開始・検出がある: %s", i.e.St.Line())
	}

	before := time.Now()
	if err := os.WriteFile(os.Getenv(wallShiftMarkerEnv), nil, 0o600); err != nil { // ここから壁時計だけが 1 時間進む
		t.Fatal(err)
	}
	after := time.Now()
	// 試験の前提: 2 つの値はどちらも単調時刻の成分を持ち、壁時計の成分は 1 時間離れ、単調時刻の成分は離れていない。
	wallAdv, subAdv := time.Duration(after.UnixNano()-before.UnixNano()), after.Sub(before)
	t.Logf("壁時計の成分の差=%v Time.Sub=%v 単調時刻の成分: 前=%v 後=%v", wallAdv, subAdv,
		strings.Contains(before.String(), " m="), strings.Contains(after.String(), " m="))
	if !strings.Contains(before.String(), " m=") || !strings.Contains(after.String(), " m=") {
		t.Fatal("試験の前提が崩れている: time.Now の値に単調時刻の成分が無い")
	}
	if wallAdv < time.Hour || wallAdv > time.Hour+time.Second || subAdv < 0 || subAdv > time.Second {
		t.Fatal("試験の前提が崩れている: 壁時計の成分だけが 1 時間進んだ形になっていない (dylib が差し込まれていない)")
	}

	waitFor(t, "復帰の検出 (両端) と開始の送信", time.Second, func() bool {
		return i.e.St.Wake.Load() == 1 && r.e.St.Wake.Load() == 1 && i.e.St.HsInitTx.Load() == 2
	})
	waitFor(t, "復帰後の再接続", time.Second, func() bool { return i.e.St.HsOK.Load() == 2 && r.e.St.HsOK.Load() == 2 })
	if ilog.count("wake detected drift=3600.0s") != 1 || ilog.count("理由=スリープからの復帰") == 0 {
		t.Fatalf("復帰の記録が無い: %v", ilog.lines)
	}
	// 検出は 1 回だけ: 壁時計が進んだままでも、差は刻みごとに取り直すので繰り返さない
	time.Sleep(200 * time.Millisecond)
	if i.e.St.Wake.Load() != 1 || r.e.St.Wake.Load() != 1 || i.e.St.HsInitTx.Load() != 2 {
		t.Fatalf("復帰の検出・開始が 1 回でない: I %s", i.e.St.Line())
	}
	t.Log(wallShiftOKLine)
}
