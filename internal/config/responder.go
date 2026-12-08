package config

import (
	"bytes"
	"fmt"
	"net/netip"
)

// LoadService preserves active-profile selection for initiators. A responder
// loads every profile, including when its legacy active file is absent.
func LoadService(etc string) ([]*Loaded, error) {
	active, activeErr := LoadActive(etc)
	if activeErr == nil && active.Role == RoleInitiator {
		return []*Loaded{active}, nil
	}
	names, err := ProfileNames(etc)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, activeErr
	}
	if len(names) > MaxProfiles {
		return nil, fmt.Errorf("responder: プロファイルは %d 件まで", MaxProfiles)
	}
	peers := make([]*Loaded, 0, len(names))
	for _, name := range names {
		l, err := LoadProfile(etc, name)
		if err != nil {
			return nil, err
		}
		if l.Role != RoleResponder && activeErr != nil {
			return nil, activeErr // initiator still requires a valid active file
		}
		peers = append(peers, l)
	}
	m, err := ReadMachine(etc)
	if err != nil {
		return nil, err
	}
	if err := ValidateResponder(peers, m.Listen); err != nil {
		return nil, err
	}
	if m.Listen != "" {
		for _, l := range peers {
			l.Listen = m.Listen
		}
	}
	return peers, nil
}

// ValidateResponder validates the next-start snapshot before publishing a change.
func ValidateResponder(peers []*Loaded, listen string) error {
	if len(peers) == 0 {
		return fmt.Errorf("responder: ピアが少なくとも 1 件必要")
	}
	first := peers[0]
	local, err := netip.ParsePrefix(first.HostCIDR)
	if err != nil || !local.Addr().Is4() {
		return fmt.Errorf("responder: host_cidr は IPv4 CIDR が必要")
	}
	addresses := make(map[netip.Addr]string)
	hostMAC, _ := MACs(first.Static.Public)
	for i, l := range peers {
		prefix, _ := netip.ParsePrefix(l.HostCIDR)
		switch {
		case l.Role != RoleResponder:
			return fmt.Errorf("プロファイル %s: responder のピア集合に initiator が混在している", l.Profile)
		case prefix != local:
			return fmt.Errorf("プロファイル %s: 自機のトンネルアドレス host_cidr が %s と一致しない", l.Profile, first.Profile)
		case l.MTU != first.MTU:
			return fmt.Errorf("プロファイル %s: MTU が %s と一致しない", l.Profile, first.Profile)
		case listen == "" && l.Listen != first.Listen:
			return fmt.Errorf("プロファイル %s: listen が %s と一致しない", l.Profile, first.Profile)
		}
		if len(peers) == 1 && l.PeerIP == "" {
			continue // stage1-20 profiles had no peer_ip
		}
		ip, err := netip.ParseAddr(l.PeerIP)
		if err != nil || !ip.Is4() || !local.Contains(ip) || ip == local.Addr() ||
			ip == local.Masked().Addr() || ip.IsMulticast() || ip.IsUnspecified() ||
			ip.Next().IsValid() && !local.Contains(ip.Next()) {
			return fmt.Errorf("プロファイル %s: peer_ip に同一サブネットの別の IPv4 ホストアドレスが必要", l.Profile)
		}
		if previous, exists := addresses[ip]; exists {
			return fmt.Errorf("プロファイル %s と %s: ピアのトンネルアドレス peer_ip が重複", previous, l.Profile)
		}
		addresses[ip] = l.Profile
		mac, _ := MACs(l.PeerStatic)
		if bytes.Equal(mac, hostMAC) {
			return fmt.Errorf("プロファイル %s: 相手の MAC が自機と同じ", l.Profile)
		}
		for _, previous := range peers[:i] {
			if bytes.Equal(l.PeerStatic, previous.PeerStatic) {
				return fmt.Errorf("プロファイル %s と %s: 相手の公開鍵が重複", previous.Profile, l.Profile)
			}
			if bytes.Equal(l.PSK, previous.PSK) {
				return fmt.Errorf("プロファイル %s と %s: PSK が重複 (ピアごとに異なる PSK が必要)", previous.Profile, l.Profile)
			}
			other, _ := MACs(previous.PeerStatic)
			if bytes.Equal(mac, other) {
				return fmt.Errorf("プロファイル %s と %s: 相手の MAC アドレスが重複", previous.Profile, l.Profile)
			}
		}
	}
	return nil
}
