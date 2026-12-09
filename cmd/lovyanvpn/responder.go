package main

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"os"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/tunnel"
)

type runningPeer struct {
	name    string
	engine  *tunnel.Engine
	tracker *initTSTracker
}

// peerStatus includes the detailed stats retained in the private status file.
type peerStatus struct {
	Name          string `json:"name"`
	Established   bool   `json:"established"`
	Endpoint      string `json:"peer"`
	Age           *int64 `json:"session_age_sec"`
	HandshakesOK  uint64 `json:"handshakes_ok"`
	WakeCount     uint64 `json:"wake_count"`
	DroppedSource uint64 `json:"drop_overlay_source"`
	Stats         string `json:"stats"`
}

func (p runningPeer) status(state string) peerStatus {
	e := p.engine
	d := peerStatus{Name: p.name, Established: state == stateRunning && e.Established(),
		HandshakesOK: e.St.HsOK.Load(), WakeCount: e.St.Wake.Load(), DroppedSource: e.DropOverlay.Load(), Stats: e.St.Line()}
	if ep := e.Peer(); ep.IsValid() {
		d.Endpoint = ep.String()
	}
	if age, ok := e.SessionAge(); ok {
		sec := int64(age / time.Second)
		d.Age = &sec
	}
	return d
}

func peerStatePath(base string, l *config.Loaded) string {
	return fmt.Sprintf("%s.%x", base, sha256.Sum256(l.PeerStatic))
}

// Per-peer state follows the static key across renames. The old common floor
// is a conservative minimum when a responder is first upgraded from one peer.
func startEngines(l *config.Loaded, o runOpts, conn tunnel.Conn, dp *dataPlane, onMTU func(int)) (*tunnel.Engine, *initTSTracker, []runningPeer, error) {
	if len(o.peers) < 2 {
		path := o.statePath
		if len(o.peers) == 1 && l.Role == config.RoleResponder {
			keyed := peerStatePath(path, l)
			if _, err := os.Lstat(keyed); !os.IsNotExist(err) {
				path = keyed
			}
		}
		tc, tr := tunnelConfig(l, path)
		tc.OnEffectiveMTU = onMTU
		e, err := tunnel.New(tc, conn, dp, dp)
		if err != nil || len(o.peers) == 0 || l.Role != config.RoleResponder {
			return e, tr, nil, err
		}
		return e, tr, []runningPeer{{l.Profile, e, tr}}, nil
	}

	local, _ := netip.ParsePrefix(l.HostCIDR)
	floor, _, _ := loadInitTS(o.statePath, time.Now())
	peers := make([]tunnel.ResponderPeer, 0, len(o.peers))
	running := make([]runningPeer, 0, len(o.peers))
	for i, p := range o.peers {
		path := peerStatePath(o.statePath, p)
		tc, tr := tunnelConfig(p, path)
		tc.InitTSFloor = max(tc.InitTSFloor, floor)
		if i == 0 {
			tc.OnEffectiveMTU = onMTU
		}
		ip, _ := netip.ParseAddr(p.PeerIP)
		mac, _ := config.MACs(p.PeerStatic)
		peers = append(peers, tunnel.ResponderPeer{Config: tc, IP: ip, MAC: mac})
		running = append(running, runningPeer{name: p.Profile, tracker: tr})
	}
	engines, err := tunnel.NewResponder(peers, local, conn, dp, dp)
	if err != nil {
		return nil, nil, nil, err
	}
	for i, e := range engines {
		running[i].engine = e
	}
	return engines[0], running[0].tracker, running, nil
}

// loadServiceConfig takes the same lock as ctl mutations. A process publishes
// one immutable snapshot and does not reread keys or membership while running.
func loadServiceConfig(etc string) ([]*config.Loaded, error) {
	lock, err := lockConfDir(etc)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	return config.LoadService(etc)
}
