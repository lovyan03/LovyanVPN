// Package bpf は macOS の BPF デバイスで Ethernet フレームを読み書きする。
package bpf

import "encoding/binary"

// macOS の BPF_ALIGNMENT は sizeof(int32_t)。
const wordAlign = 4

func align(n int) int { return (n + wordAlign - 1) &^ (wordAlign - 1) }

// Walk は read(2) が返したバッファから bpf_hdr 付きレコードを順に取り出し、
// フレーム本体ごとに fn を呼ぶ。渡すスライスは buf を指すので、fn の外へ持ち出すなら複製する。
// 壊れたレコードに当たったらそこで打ち切り、fn を呼んだ件数を返す。
// 取り込みが途中で切られたレコード (caplen < datalen) は不完全なフレームなので fn へ渡さない。
//
// struct bpf_hdr (darwin): timeval32 (8) / caplen u32 / datalen u32 / hdrlen u16
func Walk(buf []byte, fn func(frame []byte)) int {
	n := 0
	off := 0
	for off+18 <= len(buf) {
		caplen := int(binary.LittleEndian.Uint32(buf[off+8:]))
		hdrlen := int(binary.LittleEndian.Uint16(buf[off+16:]))
		if hdrlen < 18 || caplen < 0 || off+hdrlen+caplen > len(buf) {
			break
		}
		if datalen := int(binary.LittleEndian.Uint32(buf[off+12:])); caplen == datalen {
			fn(buf[off+hdrlen : off+hdrlen+caplen])
			n++
		}
		off += align(hdrlen + caplen)
	}
	return n
}
