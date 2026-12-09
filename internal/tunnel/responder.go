package tunnel

import (
	"bytes"
	"fmt"
	"net"
	"net/netip"
	"sync"

	"lovyanvpn/internal/pkt"
)

// ResponderPeer defines the inner addresses bound to one authenticated engine.
type ResponderPeer struct {
	Config Config
	IP     netip.Addr
	MAC    net.HardwareAddr
}

type responderGroup struct {
	local  netip.Prefix
	peers  []*Engine
	byIP   map[netip.Addr]*Engine
	mtuMu  sync.Mutex
	effMTU int
}

// NewResponder runs separate sessions over one UDP socket and one frame device.
// The first engine owns both receive loops, so index allocation and dispatch
// are serialized with session promotion. Each engine runs its own timers.
func NewResponder(peers []ResponderPeer, local netip.Prefix, conn Conn, rd FrameReader, wr FrameWriter) ([]*Engine, error) {
	if len(peers) < 2 || !local.Addr().Is4() {
		return nil, fmt.Errorf("responder group requires at least two IPv4 peers")
	}
	g := &responderGroup{local: local, byIP: make(map[netip.Addr]*Engine)}
	for _, p := range peers {
		if p.Config.Initiator || !local.Contains(p.IP) || p.IP == local.Addr() || g.byIP[p.IP] != nil || len(p.MAC) != 6 {
			return nil, fmt.Errorf("invalid responder peer address %s", p.IP)
		}
		e, err := New(p.Config, conn, rd, wr)
		if err != nil {
			return nil, err
		}
		if len(g.peers) > 0 && e.cfg.MaxFrame != g.peers[0].cfg.MaxFrame {
			return nil, fmt.Errorf("responder peers must share a frame size")
		}
		for _, prev := range g.peers {
			if bytes.Equal(prev.initKey, e.initKey) {
				return nil, fmt.Errorf("responder peers must have distinct init MAC keys")
			}
		}
		e.acceptFrame = func(f []byte) bool {
			src, _, ok := overlayAddresses(f)
			return ok && src == p.IP && bytes.Equal(pkt.Src(f), p.MAC)
		}
		e.indexUsed = g.indexUsed
		e.mtuGroup = g
		g.byIP[p.IP] = e
		g.peers = append(g.peers, e)
	}
	g.effMTU = g.peers[0].cfg.baseMTU()
	g.peers[0].group = g
	return g.peers, nil
}

// recomputeMTU calculates the effective MTU across all established peers
// (minimum of base MTU and each established peer's desired MTU) and invokes
// peers[0].cfg.OnEffectiveMTU when it changes.
func (g *responderGroup) recomputeMTU() {
	g.mtuMu.Lock()
	defer g.mtuMu.Unlock()
	base := g.peers[0].cfg.baseMTU()
	want := base
	for _, e := range g.peers {
		if c := e.cur.Load(); c != nil && !c.expired(e.mono(), e.cfg.RejectAfter) {
			if c.peerMTU >= MinMTU && c.peerMTU < want {
				want = c.peerMTU
			}
		}
	}
	prev := g.effMTU
	if want == prev {
		return
	}
	g.effMTU = want
	for _, e := range g.peers {
		e.effMTU.Store(int32(want))
	}
	g.peers[0].cfg.Logf("実効 MTU を変更 (複数ピア): %d → %d (自機上限=%d)", prev, want, base)
	// OnEffectiveMTU は非同期通知の契約のため、順序逆転を防ぐべく mtuMu 保持中に呼ぶ。
	if g.peers[0].cfg.OnEffectiveMTU != nil {
		g.peers[0].cfg.OnEffectiveMTU(want)
	}
}

func (g *responderGroup) indexUsed(idx uint32) bool {
	return g.sessionPeer(idx) != nil
}

func (g *responderGroup) sessionPeer(idx uint32) *Engine {
	for _, e := range g.peers {
		for _, s := range [3]*session{e.cur.Load(), e.prev.Load(), e.next.Load()} {
			if s != nil && s.localIdx == idx {
				return e
			}
		}
	}
	return nil
}

func (g *responderGroup) receive(b []byte, limit int, from netip.AddrPort, pt, ka []byte) {
	if len(b) < dataHdrLen+tagLen || len(b) > limit || !headerOK(b) {
		return
	}
	switch b[0] {
	case typeInit:
		if len(b) != initLen {
			return
		}
		for _, e := range g.peers {
			if initMACOK(e.initKey, b) {
				e.St.UdpRx.Add(1)
				e.St.HsInitRx.Add(1)
				e.handleVerifiedInit(b, from)
				return
			}
		}
		if g.peers[0].St.HsRejectMAC.Add(1) <= 5 {
			g.peers[0].cfg.Logf("handshake 拒否: どのピアにも一致しない開始メッセージ from=%s (事前共有鍵か、相手が登録したこちらの公開鍵が食い違っている可能性)", from)
		}
	case typeData:
		if e := g.sessionPeer(be.Uint32(b[4:])); e != nil {
			e.St.UdpRx.Add(1)
			e.St.udpRxHist.add(1)
			e.handleData(b, from, pt, ka)
		}
	}
}

// overlayAddresses validates the address-bearing header; non-IPv4/ARP
// Ethernet traffic is unsupported in a group. IPv4 fragments carry the
// same addresses and can be classified without interpreting their payload.
func overlayAddresses(f []byte) (src, dst netip.Addr, ok bool) {
	if len(f) < EthHdrLen {
		return
	}
	p := f[EthHdrLen:]
	switch pkt.EtherType(f) {
	case pkt.EtherTypeIPv4:
		if len(p) < 20 || p[0]>>4 != 4 {
			return
		}
		header, total := int(p[0]&15)*4, int(be.Uint16(p[2:]))
		if header < 20 || total < header || total > len(p) {
			return
		}
		return netip.AddrFrom4([4]byte(p[12:16])), netip.AddrFrom4([4]byte(p[16:20])), true
	case pkt.EtherTypeARP:
		if len(p) < 28 || be.Uint16(p) != 1 || be.Uint16(p[2:]) != pkt.EtherTypeIPv4 ||
			p[4] != 6 || p[5] != 4 || (be.Uint16(p[6:]) != 1 && be.Uint16(p[6:]) != 2) ||
			!bytes.Equal(p[8:14], pkt.Src(f)) {
			return
		}
		return netip.AddrFrom4([4]byte(p[14:18])), netip.AddrFrom4([4]byte(p[24:28])), true
	}
	return
}

func (g *responderGroup) send(buf, f []byte) {
	_, dst, ok := overlayAddresses(f)
	if !ok {
		return
	}
	if e := g.byIP[dst]; e != nil {
		e.sendRoutedFrame(buf, f)
		return
	}
	// Host-local traffic stays local. Multicast (including Bonjour) and
	// IPv4 broadcasts originate on the host and go to every peer.
	if dst == g.local.Addr() || pkt.EtherType(f) != pkt.EtherTypeIPv4 || f[0]&1 == 0 {
		return
	}
	base := be.Uint32(g.local.Masked().Addr().AsSlice())
	broadcast := base | (^uint32(0) >> g.local.Bits())
	if dst.IsMulticast() || dst == netip.AddrFrom4([4]byte{255, 255, 255, 255}) || be.Uint32(dst.AsSlice()) == broadcast {
		for _, e := range g.peers {
			e.sendRoutedFrame(buf, f)
		}
	}
}

func (e *Engine) sendRoutedFrame(buf, frame []byte) {
	e.St.BpfRx.Add(1)
	e.St.BpfRxBytes.Add(uint64(len(frame)))
	e.send(buf, frame)
}
