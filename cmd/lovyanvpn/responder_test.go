package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"lovyanvpn/internal/config"
)

func migrateWithOldBinary(t *testing.T, bin, etc string) {
	t.Helper()
	v, err := exec.Command(bin, "version").Output()
	if err != nil || !strings.HasPrefix(string(v), "stage1-20 ") {
		t.Fatalf("stage1-20 binary expected: %v", err)
	}
	if _, err := exec.Command(bin, "migrate-profiles", "-etc", etc).CombinedOutput(); err != nil {
		t.Fatalf("stage1-20 migrate-profiles: %v", err)
	}
}

func TestResponderProfilesSnapshot(t *testing.T) {
	etc, root := legacyFixture(t, config.RoleResponder)
	port := freeUDPPort(t)
	listen := fmt.Sprintf("127.0.0.1:%d", port)
	if out, rc := run(t, "tune", "-dir", etc, "-listen", listen); rc != 0 {
		t.Fatalf("tune exit=%d: %s", rc, out)
	}
	// Use the real stage1-20 binary to create the profile when available.
	bin := os.Getenv("LOVYANVPN_STAGE1_20")
	if bin != "" {
		migrateWithOldBinary(t, bin, etc)
	} else if out, rc := run(t, "migrate-profiles", "-etc", etc); rc != 0 {
		t.Fatalf("migrate exit=%d: %s", rc, out)
	}
	varDir := mkdir(t, filepath.Join(root, "var"), 0o700)
	pubDir := mkdir(t, filepath.Join(root, "pub"), 0o755)
	pubPath := filepath.Join(pubDir, pubStatusName)
	args := []string{"vserve", "-etc", etc, "-var", varDir, "-pub", pubDir, "-status-interval", "100ms"}
	status := func() (d publicStatusDoc) {
		raw, _ := os.ReadFile(pubPath)
		_ = json.Unmarshal(raw, &d)
		return
	}

	s := start(t, args...)
	waitUntil(t, "legacy responder with one profile", 8*time.Second, func() bool {
		d := status()
		return d.State == stateRunning && d.Profile == "default" && len(d.Peers) == 1
	}, s)
	if out, rc := run(t, "switch", "-etc", etc, "default"); rc != 1 || !strings.Contains(out, "switch は無効") {
		t.Fatalf("responder switch exit=%d: %s", rc, out)
	}
	if out, rc := run(t, "remove-profile", "-etc", etc, "default"); rc != 1 || !strings.Contains(out, "最後のピア") {
		t.Fatalf("remove last exit=%d: %s", rc, out)
	}

	pathA, pathB := config.ProfilePath(etc, "default"), config.ProfilePath(etc, "other")
	a, err := config.ParseProfile(mustRead(t, pathA))
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, p *config.Profile) {
		t.Helper()
		data, err := p.Encode()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	a.PeerIP = "10.98.7.2"
	write(pathA, a)
	b, err := config.ParseProfile(profileJSON(t, config.RoleResponder, func(m map[string]any) {
		m["host_cidr"], m["peer_ip"], m["listen"], m["mtu"] = a.HostCIDR, "10.98.7.3", listen, a.MTU
	}))
	if err != nil {
		t.Fatal(err)
	}
	data, _ := b.Encode()
	if err := addProfile(etc, uint32(os.Geteuid()), "other", data); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "settings list shows other but running snapshot has one", 8*time.Second, func() bool {
		d := status()
		return len(d.Profiles) == 2 && len(d.Peers) == 1
	}, s)
	if rc := s.stop(t); rc != 0 {
		t.Fatalf("stop exit=%d", rc)
	}

	for _, invalid := range []struct {
		name string
		edit func(*config.Profile)
		want string
	}{
		{"duplicate", func(p *config.Profile) { p.PeerIP = a.PeerIP }, "peer_ip が重複"},
		{"different host", func(p *config.Profile) { p.HostCIDR = "10.98.7.4/24" }, "host_cidr が default と一致しない"},
	} {
		t.Run(invalid.name, func(t *testing.T) {
			bad := *b
			invalid.edit(&bad)
			write(pathB, &bad)
			for _, extra := range [][]string{nil, {"-check"}} {
				out, rc := run(t, append(args, extra...)...)
				if len(extra) == 0 {
					raw, _ := os.ReadFile(filepath.Join(varDir, serveLogName))
					out = string(raw)
				}
				if rc != 2 || !strings.Contains(out, invalid.want) {
					t.Fatalf("exit=%d, expected %q", rc, invalid.want)
				}
			}
		})
	}
	write(pathB, b)
	if err := os.Remove(filepath.Join(etc, config.ActiveName)); err != nil {
		t.Fatal(err)
	}
	if out, rc := run(t, append(args, "-check")...); rc != 0 || !strings.Contains(out, "peers=2") {
		t.Fatalf("responder without active exit=%d: %s", rc, out)
	}
	s = start(t, args...)
	waitUntil(t, "two live peer statuses without active", 8*time.Second, func() bool {
		d := status()
		return d.State == stateRunning && len(d.Peers) == 2 && d.Peers[0].Name == "default" && d.Peers[1].Name == "other"
	}, s)
	before := mustRead(t, pathA)
	newPort := freeUDPPort(t)
	if out, rc := run(t, "set-listen", "-etc", etc, fmt.Sprint(newPort)); rc != 0 || !strings.Contains(out, "マシン共通") {
		t.Fatalf("set-listen exit=%d: %s", rc, out)
	}
	peers, err := config.LoadService(etc)
	if err != nil || peers[0].Listen != fmt.Sprintf("127.0.0.1:%d", newPort) ||
		peers[0].Listen != peers[1].Listen || status().Listen != listen ||
		string(before) != string(mustRead(t, pathA)) || string(data) != string(mustRead(t, pathB)) {
		t.Fatal("machine listen was not atomically staged for restart")
	}
	if out, rc := run(t, "remove-profile", "-etc", etc, "default"); rc != 0 || !strings.Contains(out, "再起動後") {
		t.Fatalf("remove exit=%d: %s", rc, out)
	}
	waitUntil(t, "removed profile remains in live snapshot", 8*time.Second, func() bool {
		d := status()
		return len(d.Profiles) == 1 && len(d.Peers) == 2
	}, s)
	if rc := s.stop(t); rc != 0 {
		t.Fatalf("stop exit=%d", rc)
	}
	s = start(t, args...)
	waitUntil(t, "one remaining peer after restart", 8*time.Second, func() bool {
		d := status()
		return d.State == stateRunning && len(d.Peers) == 1 && d.Profile == "other"
	}, s)
	if rc := s.stop(t); rc != 0 {
		t.Fatalf("stop exit=%d", rc)
	}
}
