package main

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"net"
	"net/netip"
	"strings"
	"syscall"
)

// 経路表のダンプ (カーネルの経路表を sysctl の NET_RT_DUMP で読む。netstat -rn が見せる内容と同じ。読み取りだけで root 不要)。
//
// 経路の検査は、サブネット内の宛先を 1 件ずつ `route -n get` で引く (run.go の check)。この引き方は「その宛先に
// いちばん合う経路」しか返さないので、既定経路の複製 (WASCLONED のホスト経路) を競合と見なさないと決めた時点で、
// 複製の下に隠れた経路を見落としうる: カーネルは経路を複製するとき、親の STATIC を外し、gateway と interface を
// 引き継ぐ。親が既定経路でなく、既定経路と同じ出口を使う狭い経路 (例: 10.99.1.2/31) でも、子は「既定経路の複製」と
// 同じ見た目になる。その親の宛先がすべて複製済みだと、どの宛先を引いても親そのものは返らない。
//
// ダンプには逆の性質がある: 複製は出ないが、親になる経路 (既定経路・静的経路・直結の経路) は出る。そこで、ダンプに
// 見える経路のうちサブネットと重なるものを、宛先ごとの問い合わせとは別に検査する (check の後半)。

// routeEntry は経路表のダンプの 1 本。
type routeEntry struct {
	prefix netip.Prefix // 宛先の範囲 (既定経路は 0.0.0.0/0、ホスト経路は /32)
	routeInfo
}

// routeDump は経路表 (IPv4) の全体を返す。テストでは代役に差し替える。
type routeDump func() ([]routeEntry, error)

// dumpRoutes は実物の経路表を読む。
func dumpRoutes() ([]routeEntry, error) {
	rib, err := syscall.RouteRIB(syscall.NET_RT_DUMP, 0)
	if err != nil {
		return nil, fmt.Errorf("sysctl NET_RT_DUMP: %w", err)
	}
	names := map[int]string{}
	return parseRIB(rib, func(index int) string {
		if n, ok := names[index]; ok {
			return n
		}
		n := fmt.Sprintf("if#%d", index)
		if ifi, err := net.InterfaceByIndex(index); err == nil {
			n = ifi.Name
		}
		names[index] = n
		return n
	})
}

// ribFlagNames は経路のフラグ (rt_msghdr の rtm_flags) の名前。`route -n get` の flags: と同じ名前・同じ順。
var ribFlagNames = []struct {
	bit  uint32
	name string
}{
	{0x1, "UP"}, {0x2, "GATEWAY"}, {0x4, "HOST"}, {0x8, "REJECT"}, {0x10, "DYNAMIC"}, {0x20, "MODIFIED"}, {0x40, "DONE"},
	{0x80, "DELCLONE"}, {0x100, "CLONING"}, {0x200, "XRESOLVE"}, {0x400, "LLINFO"}, {0x800, "STATIC"}, {0x1000, "BLACKHOLE"},
	{0x4000, "PROTO2"}, {0x8000, "PROTO1"}, {0x10000, "PRCLONING"}, {0x20000, "WASCLONED"}, {0x40000, "PROTO3"},
	{0x100000, "PINNED"}, {0x200000, "LOCAL"}, {0x400000, "BROADCAST"}, {0x800000, "MULTICAST"}, {0x1000000, "IFSCOPE"},
	{0x2000000, "CONDEMNED"}, {0x4000000, "IFREF"}, {0x8000000, "PROXY"}, {0x10000000, "ROUTER"}, {0x20000000, "DEAD"},
	{0x40000000, "GLOBAL"},
}

// rt_msghdr の中の位置 (darwin。syscall.RtMsghdr と同じ並び)。
const (
	ribOffMsglen  = 0  // uint16
	ribOffVersion = 2  // uint8
	ribOffIndex   = 4  // uint16
	ribOffFlags   = 8  // int32
	ribOffAddrs   = 12 // int32

	ribAddrMax = 8 // addrs のビットの数 (RTAX_MAX)。宛先・ゲートウェイ・マスクは先頭の 3 つ
	ribSinMin  = 8 // IPv4 のアドレス (sockaddr_in) で、アドレスの 4 バイトの終わりまでの長さ
)

// parseRIB は NET_RT_DUMP の中身から IPv4 の経路を取り出す。読み取れない所が 1 つでもあれば、分かった分を返さずに
// エラーにする (経路を見落としたまま「重なりなし」と答えないため)。
func parseRIB(b []byte, ifName func(index int) string) ([]routeEntry, error) {
	var out []routeEntry
	for n := 0; len(b) > 0; n++ {
		if len(b) < syscall.SizeofRtMsghdr {
			return nil, fmt.Errorf("経路表の %d 本目が途中で切れている (残り %d バイト)", n+1, len(b))
		}
		l := int(binary.NativeEndian.Uint16(b[ribOffMsglen:]))
		if l < syscall.SizeofRtMsghdr || l > len(b) {
			return nil, fmt.Errorf("経路表の %d 本目の長さ %d が合わない (残り %d バイト)", n+1, l, len(b))
		}
		msg := b[:l]
		b = b[l:]
		if v := msg[ribOffVersion]; v != syscall.RTM_VERSION {
			return nil, fmt.Errorf("経路表の %d 本目の版 %d を読めない (読めるのは %d)", n+1, v, syscall.RTM_VERSION)
		}
		flags := binary.NativeEndian.Uint32(msg[ribOffFlags:])
		addrs := binary.NativeEndian.Uint32(msg[ribOffAddrs:])
		index := int(binary.NativeEndian.Uint16(msg[ribOffIndex:]))

		// ヘッダの後ろに、addrs のビットが立っている順 (宛先・ゲートウェイ・マスク…) でアドレスが並ぶ。
		// 1 つの長さは先頭の 1 バイト。次のアドレスは 4 バイト境界から (長さ 0 のものも 4 バイトを占める)。
		// addrs が「在る」と言っているアドレスは、本体と境界までの詰め物が全部そろっていなければならない。
		// 足りない所を「無い」「0」と読み替えて先へ進むと、壊れた 1 本が「経路なし」や「既定経路」に化ける。
		var dst, gw, mask []byte
		hasDst, hasGw, hasMask := false, false, false
		sa := msg[syscall.SizeofRtMsghdr:]
		for i := 0; i < ribAddrMax; i++ {
			if addrs&(1<<i) == 0 {
				continue
			}
			if len(sa) == 0 {
				return nil, fmt.Errorf("経路表の %d 本目: 在るはずの %d 番目のアドレスが無い (addrs=%#x)", n+1, i+1, addrs)
			}
			salen := int(sa[0])
			slot := max((salen+3)&^3, 4)
			if slot > len(sa) {
				return nil, fmt.Errorf("経路表の %d 本目: %d 番目のアドレスが途中で切れている (長さ %d、境界まで %d バイト要るが、残り %d バイト)", n+1, i+1, salen, slot, len(sa))
			}
			switch i {
			case 0: // RTA_DST
				dst, hasDst = sa[:salen], true
			case 1: // RTA_GATEWAY
				gw, hasGw = sa[:salen], true
			case 2: // RTA_NETMASK
				mask, hasMask = sa[:salen], true
			}
			sa = sa[slot:]
		}
		// 宛先: 無い・family まで届かないものは、IPv4 かどうかも分からないので読み飛ばさない。
		// family が読めて IPv4 でないもの (IPv6 など) は、正当な別の種類なので読み飛ばす。
		if !hasDst {
			return nil, fmt.Errorf("経路表の %d 本目に宛先が無い (addrs=%#x)", n+1, addrs)
		}
		if len(dst) < 2 {
			return nil, fmt.Errorf("経路表の %d 本目の宛先が短すぎる (長さ %d。種類を判断できない)", n+1, len(dst))
		}
		if dst[1] != syscall.AF_INET {
			continue // IPv4 以外 (IPv6 など)
		}
		// IPv4 の宛先とゲートウェイは、アドレスの 4 バイトまで全部入っていること (マスクと違い、末尾は省かれない)
		if len(dst) < ribSinMin {
			return nil, fmt.Errorf("経路表の %d 本目の IPv4 の宛先が短すぎる (長さ %d。アドレスまで %d バイト要る)", n+1, len(dst), ribSinMin)
		}
		if hasGw {
			switch {
			case len(gw) < 2:
				return nil, fmt.Errorf("経路表の %d 本目のゲートウェイが短すぎる (長さ %d。種類を判断できない)", n+1, len(gw))
			case gw[1] == syscall.AF_INET && len(gw) < ribSinMin:
				return nil, fmt.Errorf("経路表の %d 本目の IPv4 のゲートウェイが短すぎる (長さ %d)", n+1, len(gw))
			case gw[1] == syscall.AF_LINK && len(gw) < 4:
				return nil, fmt.Errorf("経路表の %d 本目のリンク層のゲートウェイが短すぎる (長さ %d)", n+1, len(gw))
			}
		}
		ip := [4]byte(dst[4:8])
		ones := 0
		switch {
		case flags&syscall.RTF_HOST != 0:
			ones = 32
		case hasMask:
			// マスクは末尾の 0 を省いた形で入る (長さ 7 なら 3 バイト分 = /24)。長さ 0 は /0 (既定経路)。
			m := binary.BigEndian.Uint32(maskBytes(mask))
			if ones = bits.OnesCount32(m); bits.LeadingZeros32(^m) != ones {
				return nil, fmt.Errorf("経路表の %s 宛ての経路のマスク %#08x が連続していない (範囲を判断できない)", netip.AddrFrom4(ip), m)
			}
		default:
			if ip != [4]byte{} { // ホスト経路でもなく、マスクも無い。範囲が分からないものを既定経路として読み飛ばさない
				return nil, fmt.Errorf("経路表の %s 宛ての経路にマスクが無い (範囲を判断できない)", netip.AddrFrom4(ip))
			}
		}
		prefix := netip.PrefixFrom(netip.AddrFrom4(ip), ones)
		e := routeEntry{prefix: prefix.Masked(), routeInfo: routeInfo{iface: ifName(index), flags: map[string]bool{}}}
		switch {
		case ones == 0 && ip == [4]byte{}:
			e.dest = "default"
		case ones == 32:
			e.dest = prefix.Addr().String()
		default:
			e.dest = e.prefix.String()
		}
		switch {
		case hasGw && gw[1] == syscall.AF_INET:
			e.gateway = netip.AddrFrom4([4]byte(gw[4:8])).String()
		case hasGw && gw[1] == syscall.AF_LINK:
			e.gateway = fmt.Sprintf("link#%d", binary.NativeEndian.Uint16(gw[2:]))
		}
		var names []string
		for _, f := range ribFlagNames {
			if flags&f.bit != 0 {
				e.flags[f.name] = true
				names = append(names, f.name)
			}
		}
		e.rawFlags = "<" + strings.Join(names, ",") + ">"
		out = append(out, e)
	}
	return out, nil
}

// maskBytes は、マスクのバイト列から 4 バイトを取り出す。マスクだけは、カーネルが末尾の 0 を省いた長さで入れる
// (長さ 7 なら 3 バイト分 = /24、長さ 0 なら /0) ので、省かれた末尾を 0 で補う。宛先とゲートウェイには使わない。
func maskBytes(sa []byte) []byte {
	m := make([]byte, 4)
	if len(sa) > 4 {
		copy(m, sa[4:])
	}
	return m
}
