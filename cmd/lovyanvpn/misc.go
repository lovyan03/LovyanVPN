package main

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"net"
	"os"
	"strings"
	"time"
)

// ---------------------------------------------------------------- テスト用の合図
//
// 2 台テストで、測る側から受け側のスクリプトへ「トンネルのプロセスを再起動して」と伝えるための口。
// 受け口はトンネルの中のアドレスだけで待つので、合図を送れるのはトンネルの相手 (認証済み) だけ。
// 受け口は合図のファイルを作るだけで、再起動そのものはスクリプトが行う。

func cmdCtlServer(args []string) int {
	fs := flag.NewFlagSet("ctl-server", flag.ExitOnError)
	listen := fs.String("listen", "", "待ち受けアドレス (トンネルの中の自機のアドレス:ポート)")
	touch := fs.String("touch", "", "合図 restart を受けたら作るファイル")
	fs.Parse(args)
	if *listen == "" || *touch == "" {
		logf("ctl-server: -listen と -touch が要る")
		return 2
	}
	ln, err := net.Listen("tcp4", *listen)
	if err != nil {
		logf("ctl-server: %v", err)
		return 1
	}
	logf("ctl-server: listen %s", ln.Addr())
	for {
		c, err := ln.Accept()
		if err != nil {
			return 1
		}
		c.SetDeadline(time.Now().Add(3 * time.Second))
		line, _ := bufio.NewReader(&limitReader{c, 64}).ReadString('\n')
		switch strings.TrimSpace(line) {
		case "restart":
			if err := os.WriteFile(*touch, []byte(time.Now().Format(time.RFC3339)+"\n"), 0o644); err != nil {
				logf("ctl-server: 合図のファイルを作れない: %v", err)
				c.Write([]byte("error\n"))
			} else {
				logf("ctl-server: restart を受けた from=%s", c.RemoteAddr())
				c.Write([]byte("ok\n"))
			}
		default:
			c.Write([]byte("unknown\n"))
		}
		c.Close()
	}
}

type limitReader struct {
	c net.Conn
	n int
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.n <= 0 {
		return 0, fmt.Errorf("長すぎる")
	}
	if len(p) > l.n {
		p = p[:l.n]
	}
	n, err := l.c.Read(p)
	l.n -= n
	return n, err
}

func cmdCtlClient(args []string) int {
	fs := flag.NewFlagSet("ctl-client", flag.ExitOnError)
	target := fs.String("connect", "", "接続先 アドレス:ポート")
	cmd := fs.String("cmd", "restart", "送る合図")
	fs.Parse(args)
	c, err := net.DialTimeout("tcp4", *target, 3*time.Second)
	if err != nil {
		logf("ctl-client: %v", err)
		return 1
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	fmt.Fprintf(c, "%s\n", *cmd)
	line, _ := bufio.NewReader(c).ReadString('\n')
	logf("ctl-client: %s -> %s", *cmd, strings.TrimSpace(line))
	if strings.TrimSpace(line) != "ok" {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------- UDP を送り続ける (単機テストの速度用)

func cmdUDPFlood(args []string) int {
	fs := flag.NewFlagSet("udp-flood", flag.ExitOnError)
	to := fs.String("to", "", "宛先 アドレス:ポート")
	secs := fs.Float64("secs", 3, "送る秒数")
	size := fs.Int("size", 1372, "UDP の中身の長さ (1372 で MTU 1400 ちょうどのパケットになる)")
	fs.Parse(args)
	c, err := net.Dial("udp4", *to)
	if err != nil {
		logf("udp-flood: %v", err)
		return 1
	}
	defer c.Close()
	buf := make([]byte, *size)
	var pkts, bytesSent, errs uint64
	start := time.Now()
	end := start.Add(time.Duration(*secs * float64(time.Second)))
	for time.Now().Before(end) {
		if _, err := c.Write(buf); err != nil {
			errs++ // 送信バッファが埋まった等。少し待って続ける
			time.Sleep(50 * time.Microsecond)
			continue
		}
		pkts++
		bytesSent += uint64(*size)
	}
	el := time.Since(start).Seconds()
	logf("flood to=%s sent_pkts=%d sent_bytes=%d send_err=%d secs=%.2f sent_mbps=%.1f", *to, pkts, bytesSent, errs, el, float64(bytesSent)*8/el/1e6)
	return 0
}

// ---------------------------------------------------------------- 取り込みファイルの走査

// pcapPackets は取り込みファイルのパケット数を数える (pcap と pcapng)。形式が分からなければ -1。
func pcapPackets(b []byte) int {
	if len(b) < 24 {
		return -1
	}
	var bo binary.ByteOrder
	switch binary.LittleEndian.Uint32(b) {
	case 0xa1b2c3d4, 0xa1b23c4d:
		bo = binary.LittleEndian
	case 0xd4c3b2a1, 0x4d3cb2a1:
		bo = binary.BigEndian
	case 0x0a0d0d0a:
		return pcapngPackets(b)
	default:
		return -1
	}
	n := 0
	for off := 24; off+16 <= len(b); {
		incl := int(bo.Uint32(b[off+8:]))
		if incl < 0 || off+16+incl > len(b) {
			break
		}
		n++
		off += 16 + incl
	}
	return n
}

func pcapngPackets(b []byte) int {
	if len(b) < 12 {
		return -1
	}
	var bo binary.ByteOrder = binary.LittleEndian
	if binary.BigEndian.Uint32(b[8:]) == 0x1a2b3c4d {
		bo = binary.BigEndian
	}
	n := 0
	for off := 0; off+12 <= len(b); {
		typ := bo.Uint32(b[off:])
		l := int(bo.Uint32(b[off+4:]))
		if l < 12 || off+l > len(b) {
			break
		}
		if typ == 6 || typ == 3 || typ == 2 { // Enhanced / Simple / (旧) Packet Block
			n++
		}
		off += l
	}
	return n
}

// cmdPcapScan は、取り込みファイルの中に指定のバイト列が何回現れるかを数える。
// 引数は「名前=16進」の並び。1 行で「名前=回数」を出す。判定は呼び出し側が行う。
func cmdPcapScan(args []string) int {
	fs := flag.NewFlagSet("pcapscan", flag.ExitOnError)
	file := fs.String("file", "", "取り込みファイル (tcpdump -w)")
	fs.Parse(args)
	b, err := os.ReadFile(*file)
	if err != nil {
		logf("pcapscan: %v", err)
		return 2
	}
	out := fmt.Sprintf("pcapscan bytes=%d packets=%d", len(b), pcapPackets(b))
	for _, a := range fs.Args() {
		name, hx, ok := strings.Cut(a, "=")
		pat, err := hex.DecodeString(strings.NewReplacer(":", "", " ", "").Replace(hx))
		if !ok || err != nil || len(pat) < 4 {
			logf("pcapscan: %q は「名前=16進 (4 バイト以上)」の形でない", a)
			return 2
		}
		out += fmt.Sprintf(" %s=%d", name, bytes.Count(b, pat))
	}
	logf("%s", out)
	return 0
}
