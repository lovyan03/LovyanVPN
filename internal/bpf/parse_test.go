package bpf

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func rec(payload []byte) []byte {
	const hdrlen = 18
	b := make([]byte, align(hdrlen+len(payload)))
	binary.LittleEndian.PutUint32(b[8:], uint32(len(payload)))
	binary.LittleEndian.PutUint32(b[12:], uint32(len(payload)))
	binary.LittleEndian.PutUint16(b[16:], hdrlen)
	copy(b[hdrlen:], payload)
	return b
}

func TestWalk(t *testing.T) {
	p1 := bytes.Repeat([]byte{0xaa}, 61) // 端数でアラインを踏ませる
	p2 := bytes.Repeat([]byte{0xbb}, 1414)
	p3 := []byte{1, 2, 3}
	buf := append(append(rec(p1), rec(p2)...), rec(p3)...)
	var got [][]byte
	n := Walk(buf, func(f []byte) { got = append(got, append([]byte(nil), f...)) })
	if n != 3 || !bytes.Equal(got[0], p1) || !bytes.Equal(got[1], p2) || !bytes.Equal(got[2], p3) {
		t.Fatalf("n=%d", n)
	}
}

func TestWalkTruncated(t *testing.T) {
	buf := append(rec([]byte{1, 2, 3, 4}), rec(bytes.Repeat([]byte{9}, 100))[:50]...)
	n := Walk(buf, func([]byte) {})
	if n != 1 {
		t.Fatalf("n=%d want 1", n)
	}
	if Walk(nil, func([]byte) {}) != 0 {
		t.Fatal("empty")
	}
}

// 取り込みが切られたレコード (caplen < datalen) は渡さず、後続のレコードは処理を続ける。
func TestWalkSkipsCaptureTruncatedRecord(t *testing.T) {
	cut := rec(bytes.Repeat([]byte{7}, 64))
	binary.LittleEndian.PutUint32(cut[12:], 1500) // 元のフレームは 1500 バイトだった
	ok := []byte{1, 2, 3, 4, 5}
	buf := append(cut, rec(ok)...)
	var got [][]byte
	n := Walk(buf, func(f []byte) { got = append(got, append([]byte(nil), f...)) })
	if n != 1 || len(got) != 1 || !bytes.Equal(got[0], ok) {
		t.Fatalf("n=%d got=%v", n, got)
	}
}
