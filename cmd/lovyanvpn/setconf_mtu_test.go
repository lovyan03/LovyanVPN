package main

import (
	"os"
	"testing"

	"lovyanvpn/internal/config"
)

func TestParseMTU(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int
		ok   bool
	}{
		{"576", 576, true},
		{"1200", 1200, true},
		{"1280", 1280, true},
		{"1400", 1400, true},
		{"1500", 1500, true},
		{"575", 0, false},
		{"1501", 0, false},
		{"01200", 0, false},
		{"-1200", 0, false},
		{"1200 ", 0, false},
		{" 1200", 0, false},
		{"abc", 0, false},
		{"", 0, false},
	} {
		got, err := parseMTU(tc.in)
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("parseMTU(%q) = (%d, %v), want (%d, ok=%v)", tc.in, got, err, tc.want, tc.ok)
		}
	}
}

func TestSetMTUInitiatorAndRejectResponder(t *testing.T) {
	// initiator: 正常に MTU を書き換えられる
	etcI, _ := confFixture(t, config.RoleInitiator)
	if rc := cmdSetConf("set-mtu", []string{"-etc", etcI, "1200"}); rc != 0 {
		t.Fatalf("set-mtu initiator rc=%d, want 0", rc)
	}
	l, err := config.LoadActive(etcI)
	if err != nil {
		t.Fatal(err)
	}
	if l.MTU != 1200 {
		t.Fatalf("loaded MTU=%d, want 1200", l.MTU)
	}
	// 同じ値なら変更なしで rc=0
	if rc := cmdSetConf("set-mtu", []string{"-etc", etcI, "1200"}); rc != 0 {
		t.Fatalf("set-mtu same value rc=%d, want 0", rc)
	}
	// 範囲外は rc=2
	if rc := cmdSetConf("set-mtu", []string{"-etc", etcI, "500"}); rc != 2 {
		t.Fatalf("set-mtu out of range rc=%d, want 2", rc)
	}
	// bak が存在する
	if _, bak := profPaths(etcI); bak == "" {
		t.Fatal("bak path empty")
	} else if _, err := os.Stat(bak); err != nil {
		t.Fatalf("bak missing: %v", err)
	}

	// responder: set-mtu は役割不一致で rc=1
	etcR, _ := confFixture(t, config.RoleResponder)
	if rc := cmdSetConf("set-mtu", []string{"-etc", etcR, "1200"}); rc != 1 {
		t.Fatalf("set-mtu responder rc=%d, want 1", rc)
	}
}
