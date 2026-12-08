package main

import (
	"flag"
	"fmt"
	"net"

	"lovyanvpn/internal/config"
	"lovyanvpn/internal/tunnel"
)

type udpSocket interface {
	tunnel.Conn
	LocalAddr() net.Addr
	Close() error
}

func rxModeFlag(fs *flag.FlagSet) *bool {
	blocking := true
	fs.Func("rx-mode", "UDP 受信方式 (netpoll / blocking、既定 blocking)", func(mode string) error {
		switch mode {
		case "netpoll":
			blocking = false
		case "blocking":
			blocking = true
		default:
			return fmt.Errorf("netpoll または blocking を指定する")
		}
		return nil
	})
	return &blocking
}

func udpListenAddr(l *config.Loaded) (*net.UDPAddr, error) {
	addr := l.Listen
	if addr == "" {
		addr = ":0"
	}
	return net.ResolveUDPAddr("udp4", addr)
}

func openConnMode(l *config.Loaded, blocking bool) (udpSocket, error) {
	if !blocking {
		return openConn(l)
	}
	addr, err := udpListenAddr(l)
	if err != nil {
		return nil, err
	}
	conn, err := tunnel.ListenBlockingUDP(addr)
	if err != nil {
		return nil, fmt.Errorf("UDP の束縛に失敗 (%s): %w", addr, err)
	}
	return conn, nil
}
