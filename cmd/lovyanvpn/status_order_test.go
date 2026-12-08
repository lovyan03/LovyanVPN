package main

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/initts"
	"lovyanvpn/internal/tunnel"
)

// statusFixture は、実物の設定とトンネル (動かさない) を持つ statusWriter を作る。書く間隔は長くして、
// 試験が順序を決める (すぐの 1 回のあと、定期の書き込みは起きない)。
func statusFixture(t *testing.T) (*statusWriter, string) {
	t.Helper()
	dir := t.TempDir()
	etc, peer := filepath.Join(dir, "r"), filepath.Join(dir, "i")
	for _, a := range [][]string{
		{"keygen", "-dir", etc, "-role", "responder", "-psk"},
		{"keygen", "-dir", peer, "-role", "initiator"},
	} {
		if out, rc := run(t, a...); rc != 0 {
			t.Fatalf("%v: rc=%d\n%s", a, rc, out)
		}
	}
	pub, rc := run(t, "pubkey", "-dir", peer)
	if rc != 0 {
		t.Fatal(pub)
	}
	if out, rc := run(t, "setpeer", "-dir", etc, "-pub", strings.TrimSpace(pub)); rc != 0 {
		t.Fatal(out)
	}
	l, err := config.Load(etc, config.LoadOpt{})
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	hostMAC, _ := config.MACs(l.Static.Public)
	v := &vhost{mac: hostMAC, q: make(chan []byte, 1)}
	tc, tr := tunnelConfig(l, filepath.Join(dir, initts.FileName))
	tc.Logf = func(string, ...any) {}
	e, err := tunnel.New(tc, conn, v, v)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, statusName)
	return newStatusWriter(path, time.Hour, l, e, tr, nil), path
}

// 最後の状態は、遅れて終わった定期の書き込みで上書きされない。
// 順序を固定する: 定期の書き込み (running) を rename の直前で止める → 終了の処理 (finish) を始める → 止めていた
// 書き込みを放す。finish が定期の書き込みの終わりを待たずに書くと、stopped のあとに古い running が rename される。
func TestStatusFinalNotOverwritten(t *testing.T) {
	w, path := statusFixture(t)
	entered, hold := make(chan struct{}), make(chan struct{})
	var once sync.Once
	statusBeforeRename = func(d *statusDoc) {
		if d.State == stateRunning {
			once.Do(func() { close(entered); <-hold })
		}
	}
	defer func() { statusBeforeRename = nil }()

	w.start()
	<-entered // running の内容を一時ファイルへ書き終え、rename の直前で止まっている
	finished := make(chan struct{})
	go func() { w.finish(nil); close(finished) }()
	select {
	case <-finished:
		t.Fatal("定期の書き込みが終わる前に、最後の状態を書き終えた (待っていない)")
	case <-time.After(300 * time.Millisecond):
	}
	close(hold)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("finish が戻らない")
	}
	d, err := readStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != stateStopped {
		t.Fatalf("final status overwritten: state=%s", d.State)
	}
	ents, _ := os.ReadDir(filepath.Dir(path))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("一時ファイルが残っている: %v", ents)
		}
	}
}

// 片付けに失敗して終わったときは、stopped と書かない (cleanup_failed と理由を書き、表示も「片付けて終了」としない)。
func TestStatusFinalReflectsCleanupFailure(t *testing.T) {
	w, path := statusFixture(t)
	w.start()
	w.finish(errors.New("ifconfig feth1100 destroy: 試験用の失敗"))
	d, err := readStatus(path)
	if err != nil {
		t.Fatal(err)
	}
	if d.State != stateCleanupFailed || !strings.Contains(d.CleanupError, "試験用の失敗") || d.Established {
		t.Fatalf("片付けに失敗したあとの状態: %+v", d)
	}
	now := time.Now()
	if rc := statusCode(d, now); rc != rcStatusDown {
		t.Fatalf("終了コード %d (動いていない = %d のはず)", rc, rcStatusDown)
	}
	text := formatStatus(d, now)
	if !strings.Contains(text, "片付けに失敗") || !strings.Contains(text, "試験用の失敗") || strings.Contains(text, "片付けて終了した") {
		t.Fatalf("表示:\n%s", text)
	}
	// 成功なら stopped (理由は出ない)。start していない writer の finish も書ける
	w2, path2 := statusFixture(t)
	w2.finish(nil)
	if d, err := readStatus(path2); err != nil || d.State != stateStopped || d.CleanupError != "" {
		t.Fatalf("片付けに成功したあとの状態: %+v %v", d, err)
	}
}

// status の終了コード: 0 (接続中) と 1 (未接続) は、launchd の上で動いているプロセスが状態 JSON を書いた本人で、
// かつ状態 JSON が新しい場合だけ。
func TestStatusReconcileService(t *testing.T) {
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	doc := func(state string, est bool, age time.Duration) *statusDoc {
		return &statusDoc{Schema: statusSchema, PID: 700, State: state, Established: est, IntervalSec: 5, UpdatedAt: now.Add(-age).Format(time.RFC3339Nano)}
	}
	for _, c := range []struct {
		name string
		d    *statusDoc
		svc  string
		want int
		note bool
	}{
		{"突き合わせなし: 接続中", doc(stateRunning, true, time.Second), "", 0, false},
		{"本人が動いていて接続中", doc(stateRunning, true, time.Second), "running:700", 0, false},
		{"本人が動いていて未接続", doc(stateRunning, false, time.Second), "running:700", 1, false},
		{"新しい running だが launchd では動いていない", doc(stateRunning, true, time.Second), "notrunning", 3, true},
		{"新しい running (未接続) だが launchd では動いていない", doc(stateRunning, false, time.Second), "notrunning", 3, true},
		{"新しい running だが、動いているのは別の pid", doc(stateRunning, true, time.Second), "running:701", 4, true},
		{"stopped で、別の pid が動いている (起動し直した直後)", doc(stateStopped, false, time.Second), "running:701", 4, true},
		{"本人が動いているが更新が止まっている", doc(stateRunning, true, time.Minute), "running:700", 3, false},
		{"stopped で launchd でも動いていない", doc(stateStopped, false, time.Second), "notrunning", 3, false},
		{"cleanup_failed で launchd でも動いていない", doc(stateCleanupFailed, false, time.Second), "notrunning", 3, false},
		{"更新の時刻が先 (時計が戻された)", doc(stateRunning, true, -time.Minute), "running:700", 3, false},
	} {
		rc, note, err := reconcileService(statusCode(c.d, now), c.d, c.svc)
		if err != nil || rc != c.want || (note != "") != c.note {
			t.Errorf("%s: rc=%d (期待 %d) note=%q err=%v", c.name, rc, c.want, note, err)
		}
	}
	for _, bad := range []string{"running", "running:", "running:0", "running:-3", "running:12x", "running: 12", "loaded"} {
		if _, _, err := reconcileService(0, doc(stateRunning, true, 0), bad); err == nil {
			t.Errorf("-launchd %q を受け付けた", bad)
		}
	}
	// 5 秒までの先の時刻は、時計の小さなずれとして新しいと読む
	if stale, _ := statusStale(doc(stateRunning, true, -3*time.Second), now); stale {
		t.Error("3 秒先の更新を「止まっている」と読んだ")
	}
	if text := formatStatus(doc(stateRunning, true, -time.Minute), now); !strings.Contains(text, "時計が戻された") || strings.Contains(text, "接続中") {
		t.Errorf("更新の時刻が先のときの表示:\n%s", text)
	}
}
