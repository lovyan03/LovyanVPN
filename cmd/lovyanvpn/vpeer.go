package main

import (
	"errors"
	"flag"
	"fmt"
	"net"
	"path/filepath"
	"sync/atomic"
	"time"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/initts"
	"lovyanvpn/internal/pkt"
	"lovyanvpn/internal/tunnel"
)

// vhost は feth を使わない仮想の相手。トンネルから出てきたフレームに、1 台のホストとして応答する
// (ARP と ICMP echo に応答し、決めたポート宛ての UDP は量だけ数えて捨てる)。
// 単機テストで、実物の feth + BPF を持つ側の相手役になる。
type vhost struct {
	mac      net.HardwareAddr
	ip       net.IP
	sinkPort uint16
	q        chan []byte

	arp, echo, sinkFrames, sinkBytes, other, qfull atomic.Uint64
}

// WriteFrame はトンネルから出てきた (= 相手が送った) フレームを受ける。
func (v *vhost) WriteFrame(f []byte) error {
	if smac, sip, tip, ok := pkt.ParseARPRequest(f); ok && tip.Equal(v.ip) {
		v.arp.Add(1)
		v.reply(pkt.BuildARPReply(v.mac, v.ip, smac, sip))
		return nil
	}
	if r, ok := pkt.ICMPEchoReply(f, v.mac, v.ip); ok {
		v.echo.Add(1)
		v.reply(r)
		return nil
	}
	if dport, n, ok := pkt.UDPInfo(f); ok && dport == v.sinkPort {
		v.sinkFrames.Add(1)
		v.sinkBytes.Add(uint64(n))
		return nil
	}
	v.other.Add(1)
	return nil
}

func (v *vhost) reply(f []byte) {
	select {
	case v.q <- f:
	default:
		v.qfull.Add(1)
	}
}

// ReadFrames は仮想の相手が出すフレームをトンネルへ渡す。
func (v *vhost) ReadFrames(fn func([]byte)) (int, error) {
	select {
	case f := <-v.q:
		fn(f)
		n := 1
		for n < 64 {
			select {
			case f := <-v.q:
				fn(f)
				n++
			default:
				return n, nil
			}
		}
		return n, nil
	case <-time.After(100 * time.Millisecond):
		return 0, nil
	}
}

func (v *vhost) line() string {
	return fmt.Sprintf("v_arp=%d v_echo=%d v_sink_frames=%d v_sink_bytes=%d v_other=%d v_qfull=%d",
		v.arp.Load(), v.echo.Load(), v.sinkFrames.Load(), v.sinkBytes.Load(), v.other.Load(), v.qfull.Load())
}

func cmdVPeer(args []string) int {
	fs := flag.NewFlagSet("vpeer", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ")
	sink := fs.Int("sink-port", 47803, "この UDP ポート宛てのフレームは量だけ数えて捨てる")
	blocking := rxModeFlag(fs)
	measure := fs.Bool("measure", false, "SIGUSR1 で計測スナップショットを記録")
	var gen traffic
	gen.flags(fs)
	fs.Parse(args)
	if gen.count != 0 {
		if err := gen.validate(); err != nil {
			logf("vpeer: %v", err)
			return 2
		}
	}
	l, err := config.Load(*dir, config.LoadOpt{})
	if err != nil {
		logf("設定を読めない: %v", err)
		return 2
	}
	ip, _, _ := net.ParseCIDR(l.HostCIDR)
	hostMAC, _ := config.MACs(l.Static.Public)
	ctx, cancel := withSignals()
	defer cancel()
	conn, err := openConnMode(l, *blocking)
	if err != nil {
		logf("%v", err)
		return 1
	}
	defer conn.Close()
	v := &vhost{mac: hostMAC, ip: ip.To4(), sinkPort: uint16(*sink), q: make(chan []byte, 4096)}
	tc, _ := tunnelConfig(l, filepath.Join(l.Dir, initts.FileName))
	e, err := tunnel.New(tc, conn, v, v)
	if err != nil {
		logf("トンネルを作れない: %v", err)
		return 1
	}
	if *measure {
		requestMeasurements(ctx, e, v.line)
	}
	logf("tunnel up role=%s udp=%s virtual=1 host_mac=%s overlay=%s overhead=%d", l.Role, conn.LocalAddr(), hostMAC, l.HostCIDR, tunnel.Overhead)
	go statsLoop(ctx, e, time.Second, v.line)
	generated := make(chan error, 1)
	if gen.count != 0 {
		// Use a locally administered unicast destination outside the feth
		// MAC prefix so the receiving host can discard this synthetic frame.
		dst := net.HardwareAddr{0xea, 0, 0, 0, 0, 1}
		frame := pkt.BuildUDP(dst, hostMAC, ip.To4(), net.IPv4(192, 0, 2, 2),
			47894, uint16(*sink), make([]byte, gen.size-42))
		go func() {
			err := gen.generate(ctx, frame, func(f []byte) error {
				if !e.Established() {
					return errors.New("接続未確立")
				}
				v.reply(f)
				return nil
			})
			generated <- err
			if err != nil && ctx.Err() == nil {
				logf("vpeer: %v", err)
				cancel()
			}
		}()
	}
	e.Run(ctx)
	rc := 0
	if gen.count != 0 {
		if err := <-generated; err != nil {
			rc = 1
		}
	}
	logf("final established=%d %s %s %s", b2i(e.Established()), e.StatusLine(), e.St.Line(), v.line())
	return rc
}

// cmdProbe はハンドシェイクだけを試す。成立すれば 0、しなければ 1。
// データは送らないので、成立しても稼働中のトンネルの鍵世代・相手アドレスは変わらない。
func cmdProbe(args []string) int {
	fs := flag.NewFlagSet("probe", flag.ExitOnError)
	dir := fs.String("dir", config.DefaultDir(), "設定ディレクトリ (initiator のもの)")
	tries := fs.Int("tries", 3, "開始メッセージを送る回数")
	wait := fs.Duration("wait", 1500*time.Millisecond, "1 回ごとに応答を待つ時間")
	blocking := rxModeFlag(fs)
	fs.Parse(args)
	l, err := config.Load(*dir, config.LoadOpt{})
	if err != nil {
		logf("設定を読めない: %v", err)
		return 2
	}
	if l.Role != config.RoleInitiator {
		logf("probe は initiator の設定で使う")
		return 2
	}
	var conn udpSocket
	if *blocking {
		conn, err = tunnel.ListenBlockingUDP(&net.UDPAddr{})
	} else {
		conn, err = net.ListenUDP("udp4", &net.UDPAddr{})
	}
	if err != nil {
		logf("%v", err)
		return 2
	}
	defer conn.Close()
	r := newResolver(l.Endpoints)
	eps := r.endpoints()
	for i := 0; i < 30 && len(eps) < len(l.Endpoints); i++ { // 名前の解決を少し待つ
		time.Sleep(100 * time.Millisecond)
		eps = r.endpoints()
	}
	if len(eps) == 0 {
		logf("probe result=error 宛先を解決できない %v", l.Endpoints)
		return 2
	}
	ok, from, err := tunnel.Probe(l.Tunnel(), conn, eps, *tries, *wait)
	if err != nil {
		logf("probe result=error %v", err)
		return 2
	}
	if !ok {
		logf("probe result=none 宛先=%v 試行=%d (応答が無い、または応答を認証できない = ハンドシェイク不成立)", eps, *tries)
		return 1
	}
	logf("probe result=ok from=%s (ハンドシェイク成立)", from)
	return 0
}
