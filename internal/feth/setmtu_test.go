package feth

import (
	"errors"
	"net"
	"strings"
	"testing"
)

type stubMTUSys struct {
	calls  []string
	failAt int // 1-based; 0 = never fail
}

func (s *stubMTUSys) Ifconfig(args ...string) (string, error) {
	s.calls = append(s.calls, strings.Join(args, " "))
	if s.failAt > 0 && len(s.calls) == s.failAt {
		return "injected error", errors.New("exit status 1")
	}
	return "", nil
}

func (s *stubMTUSys) MAC(string) (net.HardwareAddr, bool) { return nil, false }
func (s *stubMTUSys) Process(int) ProcInfo                { return ProcInfo{} }
func (s *stubMTUSys) Processes() ([]Proc, error)          { return nil, nil }

func TestPairSetMTUOrderAndFailureRecovery(t *testing.T) {
	sys := &stubMTUSys{}
	p := &Pair{Host: "feth10", Carrier: "feth11", MTU: 1400, curMTU: 1400, Sys: sys, Logf: func(string, ...any) {}}

	// 同値は何もしない
	if err := p.SetMTU(1400); err != nil {
		t.Fatal(err)
	}
	if len(sys.calls) != 0 {
		t.Fatalf("同値で ifconfig が呼ばれた: %v", sys.calls)
	}

	// 下げるときは Host → Carrier
	if err := p.SetMTU(1200); err != nil {
		t.Fatal(err)
	}
	if want := []string{"feth10 mtu 1200", "feth11 mtu 1200"}; strings.Join(sys.calls, ";") != strings.Join(want, ";") {
		t.Fatalf("下げ順 = %v, want %v", sys.calls, want)
	}

	// 上げるときは Carrier → Host
	sys.calls = nil
	if err := p.SetMTU(1400); err != nil {
		t.Fatal(err)
	}
	if want := []string{"feth11 mtu 1400", "feth10 mtu 1400"}; strings.Join(sys.calls, ";") != strings.Join(want, ";") {
		t.Fatalf("上げ順 = %v, want %v", sys.calls, want)
	}

	// 2 本目が失敗したらロールバック試行＋curMTU リセットにより、次回の 1400 適用がスキップされない
	sys.calls = nil
	sys.failAt = 2
	if err := p.SetMTU(1200); err == nil {
		t.Fatal("2 本目失敗がエラーにならなかった")
	}
	sys.calls = nil
	sys.failAt = 0
	if err := p.SetMTU(1400); err != nil {
		t.Fatal(err)
	}
	if len(sys.calls) != 2 {
		t.Fatalf("失敗後の再同期がスキップされた: %v", sys.calls)
	}
}
