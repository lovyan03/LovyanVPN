package main

import (
	"encoding/binary"
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// macOS のアクセス権は、所有者・グループ・他人の権限 (mode) と、拡張 ACL の両方で決まる。mode が 700 / 600 でも、
// 「誰でも書ける」「誰でも読める」を許す ACL の項目が付いていれば、その利用者は書ける・読める。
// 管理下の場所の検査 (checkManaged ほか) は、mode に加えてここで ACL を読み、権限を与える項目が 1 つでもあれば通さない。
//
// 通すのは「ACL が無い」か「権限を取り上げる項目 (deny) だけ」の場合。deny は誰の権限も増やさないので、
// 差し替え・読み取りの余地を作らない (macOS は利用者のホームと ~/Library に「everyone deny delete」を標準で付ける。
// /・/usr・/usr/local・/Library・/Library/LaunchDaemons には標準では何も付かない)。
// 相手が誰か (root か、管理者か) は見ない: 権限を与える項目は、相手が誰でも通さない。継承だけを指定した項目
// (そのディレクトリ自体には効かず、中に作るものへ写る) も同じ扱いで、通さない。

// getattrlist(2) の引数。<sys/attr.h> の struct attrlist。
type attrList struct {
	bitmapCount uint16
	reserved    uint16
	commonAttr  uint32
	volAttr     uint32
	dirAttr     uint32
	fileAttr    uint32
	forkAttr    uint32
}

const (
	attrBitmapCount         = 5
	attrCmnExtendedSecurity = 0x00400000 // ATTR_CMN_EXTENDED_SECURITY
	fsoptNoFollow           = 0x1        // FSOPT_NOFOLLOW: 最後の要素が symlink なら、その symlink 自体を調べる

	// 返ってくる struct kauth_filesec (<sys/kauth.h>) の形:
	//   magic(4) 所有者の GUID(16) グループの GUID(16) 項目の数(4) ACL のフラグ(4) 項目 × 数
	//   項目 = 相手の GUID(16) フラグ(4) 権限(4)。フラグの下位 4 ビットが種類。
	filesecMagic     = 0x012cc16d
	filesecHeaderLen = 4 + 16 + 16 + 4 + 4
	aceLen           = 16 + 4 + 4
	aceKindMask      = 0xf
	aceKindDeny      = 2          // KAUTH_ACE_DENY (許可は 1、監査・警報は 3・4)
	filesecNoACL     = 0xffffffff // KAUTH_FILESEC_NOACL: 項目の数がこの値なら ACL は無い
	aclMaxEntries    = 128        // KAUTH_ACL_MAX_ENTRIES
	aclBufLen        = 16 << 10   // 最大でも 44 + 128 × 24 バイトなので十分
)

// aclEntries は path (symlink はたどらない) の拡張 ACL の項目の種類を、順に返す。ACL が無ければ空。
func aclEntries(path string) ([]uint32, error) {
	p, err := syscall.BytePtrFromString(path)
	if err != nil {
		return nil, err
	}
	al := attrList{bitmapCount: attrBitmapCount, commonAttr: attrCmnExtendedSecurity}
	buf := make([]byte, aclBufLen)
	_, _, errno := syscall.Syscall6(syscall.SYS_GETATTRLIST, uintptr(unsafe.Pointer(p)), uintptr(unsafe.Pointer(&al)),
		uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), fsoptNoFollow, 0)
	if errno != 0 {
		return nil, errno
	}
	return parseFilesec(buf)
}

// parseFilesec は getattrlist の結果 (全体の長さ(4)、データの位置(4)・長さ(4)、データ) から項目の種類を取り出す。
// 読み取れない形は、ACL なしと読まずにエラーで返す。
func parseFilesec(buf []byte) ([]uint32, error) {
	bad := errors.New("ACL の読み取り結果の形が想定と違う")
	if len(buf) < 12 {
		return nil, bad
	}
	total := binary.LittleEndian.Uint32(buf)
	if total < 12 || int64(total) > int64(len(buf)) {
		return nil, bad // 長すぎて収まらなかった場合も、ここで止める
	}
	off := int64(int32(binary.LittleEndian.Uint32(buf[4:]))) + 4 // 位置は、この 8 バイトの組の先頭から数える
	n := int64(binary.LittleEndian.Uint32(buf[8:]))
	if n == 0 {
		return nil, nil // ACL なし
	}
	if off < 12 || n < filesecHeaderLen || off+n > int64(total) {
		return nil, bad
	}
	sec := buf[off : off+n]
	if binary.LittleEndian.Uint32(sec) != filesecMagic {
		return nil, bad
	}
	count := binary.LittleEndian.Uint32(sec[36:])
	if count == filesecNoACL {
		return nil, nil
	}
	if count > aclMaxEntries || filesecHeaderLen+int64(count)*aceLen > n {
		return nil, bad
	}
	kinds := make([]uint32, count)
	for i := range kinds {
		kinds[i] = binary.LittleEndian.Uint32(sec[filesecHeaderLen+i*aceLen+16:]) & aceKindMask
	}
	return kinds, nil
}

// checkACL は、path の拡張 ACL に権限を与える項目 (deny 以外) が無いことを確かめる。読めなければ通さない。
func checkACL(path string) error {
	kinds, err := aclEntries(path)
	if err != nil {
		return fmt.Errorf("%s の ACL を調べられない: %w", path, err)
	}
	for i, k := range kinds {
		if k != aceKindDeny {
			return fmt.Errorf("%s の ACL の %d 番目の項目が権限を与えている (権限 (mode) とは別に、管理者以外が読み書きできる。ls -lde で確かめ、chmod -N で取り除く)", path, i)
		}
	}
	return nil
}
