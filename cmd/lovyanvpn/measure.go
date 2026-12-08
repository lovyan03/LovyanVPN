package main

import (
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"lovyanvpn/internal/bpf"
	"lovyanvpn/internal/pkt"
	"lovyanvpn/internal/tunnel"
)

type traffic struct {
	pps, size, burst, count int
	interval                time.Duration
	startAt                 int64
}

func (t *traffic) flags(fs *flag.FlagSet) {
	fs.IntVar(&t.pps, "pps", 1000, "毎秒のフレーム数（-interval でバースト周期を指定可）")
	fs.IntVar(&t.size, "size", 1400, "Ethernet フレームの長さ（FCS を除く）")
	fs.IntVar(&t.burst, "burst", 1, "1 回の送信で出すフレーム数")
	fs.IntVar(&t.count, "count", 0, "送信するフレームの総数")
	fs.DurationVar(&t.interval, "interval", 0, "バースト間隔（省略時は burst/pps 秒）")
	fs.Int64Var(&t.startAt, "start-at", 0, "開始の Unix 秒（省略時は即時）")
}

func (t traffic) validate() error {
	if t.count <= 0 || t.pps <= 0 || t.pps > 1000000 ||
		t.size < 60 || t.size > 1414 || t.burst <= 0 || t.burst > 4096 || t.interval < 0 {
		return fmt.Errorf("フレーム生成の引数が範囲外")
	}
	return nil
}

// generate schedules each burst on a monotonic grid. Missed slots are skipped
// without sending additional frames in a burst. The requested count stays fixed.
func (t traffic) generate(ctx context.Context, f []byte, write func([]byte) error) error {
	start := time.Now()
	if t.startAt != 0 {
		d := time.Unix(t.startAt, 0).Sub(start)
		if d <= 0 {
			return fmt.Errorf("開始予定時刻を過ぎた")
		}
		start = start.Add(d)
	}
	period := t.interval
	if period == 0 {
		period = time.Second * time.Duration(t.burst) / time.Duration(t.pps)
	}
	timer := time.NewTimer(max(0, time.Until(start)))
	defer timer.Stop()
	skipped := int64(0)
	for sent, next := 0, start; ; {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
		}
		for range min(t.burst, t.count-sent) {
			if err := write(f); err != nil {
				return fmt.Errorf("%d/%d フレーム送信: %w", sent, t.count, err)
			}
			sent++
		}
		if sent == t.count {
			logf("generated frames=%d skipped_slots=%d elapsed_ns=%d period_ns=%d burst=%d", sent, skipped, time.Since(start).Nanoseconds(), period.Nanoseconds(), t.burst)
			return nil
		}
		next = next.Add(period)
		if overdue := time.Since(next); overdue >= 0 {
			missed := overdue/period + 1
			skipped += int64(missed)
			next = next.Add(missed * period)
		}
		timer.Reset(max(0, time.Until(next)))
	}
}

func cmdL2Gen(args []string) int {
	fs := flag.NewFlagSet("l2gen", flag.ExitOnError)
	ifname := fs.String("if", "", "試験用のホスト側 feth 名")
	dst := fs.String("dst", "", "宛先 MAC")
	port := fs.Uint("sink-port", 47893, "vpeer の計数用ポート")
	var t traffic
	t.flags(fs)
	fs.Parse(args)
	dmac, macErr := net.ParseMAC(*dst)
	if err := t.validate(); err != nil || macErr != nil || len(dmac) != 6 || !strings.HasPrefix(*ifname, "feth") || *port == 0 || *port > 65535 {
		logf("l2gen: 無効な引数")
		return 2
	}
	ifi, err := net.InterfaceByName(*ifname)
	if err != nil || len(ifi.HardwareAddr) != 6 {
		logf("l2gen: インターフェース情報を取得できない: %v", err)
		return 1
	}
	// These test addresses are carried in Ethernet frames. vpeer counts the
	// sink port without routing the synthetic packets.
	frame := pkt.BuildUDP(dmac, ifi.HardwareAddr, net.IPv4(192, 0, 2, 1), net.IPv4(192, 0, 2, 2),
		47894, uint16(*port), make([]byte, t.size-42))
	h, err := bpf.Open(*ifname)
	if err != nil {
		logf("l2gen: %v", err)
		return 1
	}
	defer h.Close()
	ctx, cancel := withSignals()
	defer cancel()
	if err := t.generate(ctx, frame, h.WriteFrame); err != nil {
		logf("l2gen: %v", err)
		return 1
	}
	return 0
}

func requestMeasurements(ctx context.Context, e *tunnel.Engine, extra func() string) {
	request := make(chan os.Signal, 1)
	signal.Notify(request, syscall.SIGUSR1)
	go func() {
		defer signal.Stop(request)
		for {
			select {
			case <-ctx.Done():
				return
			case <-request:
				var usage syscall.Rusage
				if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
					logf("measurement_error %v", err)
					continue
				}
				logf("measurement unix_ns=%d user_us=%d sys_us=%d nvcsw=%d nivcsw=%d %s %s",
					time.Now().UnixNano(), usage.Utime.Nano()/1000, usage.Stime.Nano()/1000,
					usage.Nvcsw, usage.Nivcsw, e.St.Line(), extra())
			}
		}
	}()
}
