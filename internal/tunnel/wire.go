// Package tunnel は 2 台間の L2 トンネルのプロトコル部分 (Noise のハンドシェイクと、暗号化したフレームの搬送)。
// OS の部品 (feth / BPF / ソケット) には依存せず、フレームの出し入れと UDP を呼び出し側から受け取る。
//
// 暗号の部品は自作しない。ハンドシェイクは Noise_IKpsk2_25519_ChaChaPoly_BLAKE2s (github.com/flynn/noise)、
// フレームの暗号化は、ハンドシェイクが出した鍵による ChaCha20-Poly1305。
// このパッケージが自前で持つのは、その外側の「UDP 上の形式・カウンタと再生検査・鍵世代の切り替え・相手アドレスの追従」。
//
// UDP データグラムの形式 (多バイト値はビッグエンディアン):
//
//	開始 (initiator → responder、138 バイト固定)
//	  [0] 種別=1  [1:4] 0  [4:8] 送り手の索引  [8:114] Noise 1 通目 (e 32 + 暗号化した静的公開鍵 48 + 暗号化した時刻 8 と希望 MTU 2 の計 10 + タグ 16)
//	  [114:122] 時刻 (暗号化した時刻と同じ値の写し)  [122:138] 検証値 (先頭 122 バイトに対する鍵つき BLAKE2s)
//	  検証値の鍵は事前共有鍵と responder の静的公開鍵から作る (initMACKey)。responder は DH の計算より前に
//	  検証値と時刻を確かめ、合わないものには何も返さない。
//	  この入口が DH の計算の前に落とし、処理枠 (hsPerSecond) も減らさないのは、次の 2 つまで:
//	    - 検証値の合わない開始 (事前共有鍵を持たない相手が自分で作ったもの)
//	    - 受理済みの開始の再送。受理した時刻の最大値は responder が設定ディレクトリのファイルにも残すので
//	      (Config.SaveInitTS)、responder の再起動をまたいでも落ちる。ファイルが無い・壊れている起動では、
//	      受理した時刻を覚えているのはそのプロセスの間だけになる
//	  検証値は「鍵を持つ者が作ったバイト列」であることしか示さない。本物の開始メッセージの写しを持つ第三者は、
//	  事前共有鍵が無くても次の場合に DH の計算と枠の消費を起こし、応答を受け取れる (データの鍵は得られず、
//	  今の鍵世代と相手アドレスも動かない):
//	    - まだ受理されていない本物の開始の写しを、本物より先に届けた場合 (本物の方が再送扱いで落ちる)
//	    - responder が止まっていた間に initiator が送った開始 (どれも受理されていない) を、再起動後に流した場合。
//	      時刻の古い順に流せば、その数だけ枠を使える。より新しい本物の開始が受理されると、保存した列は全部無効になる。
//	      受理した時刻のファイルが無い・壊れている起動では、過去に受理された開始の写しもこれに含まれる
//	応答 (responder → initiator、78 バイト固定)
//	  [0] 種別=2  [1:4] 0  [4:8] 送り手の索引  [8:12] 受け手の索引  [12:62] Noise 2 通目 (e 32 + 暗号化した実効 MTU 2 + 認証タグ 16)
//	  [62:78] 検証値 (先頭 62 バイトに対する鍵つき BLAKE2s)
//	  検証値の鍵は、開始メッセージのものとは別の用途の印で、事前共有鍵と responder の静的公開鍵から作る (respMACKey)。
//	  initiator は、進行中の試行の索引と合った応答について、Noise の読み取り (DH の計算と、失敗時の状態の作り直し) の前に
//	  検証値を確かめ、合わなければ試行の状態に触れずに捨てる。
//	  検証値の役割は「事前共有鍵を持たない者が作った偽物の応答を安く落とす」ことだけ。応答の流し直しを防ぐ役目は
//	  持たせていない (要らない): 記録した本物の応答は検証値を通るが、試行ごとに一時鍵が違うので、新しい試行では
//	  Noise の復号が通らない。だから initiator は、開始メッセージの時刻のような単調な状態を応答については持たない。
//	データ (双方向、32〜32+MaxFrame バイト)
//	  [0] 種別=3  [1:4] 0  [4:8] 受け手の索引  [8:16] カウンタ  [16:] 暗号文 (Ethernet フレーム) + 認証タグ 16
//	  先頭 16 バイトは認証の対象 (AEAD の付加データ)。カウンタがそのまま nonce になる。
//	  中身が空のデータは生存確認 (キープアライブ) で、フレームとしては注入しない。
package tunnel

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"

	"github.com/flynn/noise"
	"golang.org/x/crypto/blake2s"
)

const (
	typeInit = 1
	typeResp = 2
	typeData = 3

	tsLen          = 8
	mtuLen         = 2
	initPayloadLen = tsLen + mtuLen // 10: 時刻 8 + 希望 MTU 2

	initNoiseEnd = 8 + 32 + (32 + 16) + (initPayloadLen + 16) // 114: Noise 1 通目の終わり = 時刻の写しの始まり
	initMACOff   = initNoiseEnd + tsLen                       // 122: 検証値の始まり
	initMACLen   = 16
	initLen      = initMACOff + initMACLen // 138
	respNoiseEnd = 12 + 32 + (mtuLen + 16) // 62: Noise 2 通目の終わり = 検証値の始まり
	respMACLen   = 16
	respLen      = respNoiseEnd + respMACLen // 78
	dataHdrLen   = 16
	tagLen       = 16

	// MinMTU / MaxMTU はネゴシエーションおよび設定で許容する内側 MTU の範囲。
	MinMTU = 576
	MaxMTU = 1500

	// Overhead はフレーム 1 個あたりの増分 (ヘッダ 16 + 認証タグ 16)。
	// MTU 1400 のフレーム 1414 バイト → UDP の中身 1446 → IPv4/UDP を足して 1474 (LAN の 1500 に収まる)。
	Overhead = dataHdrLen + tagLen

	// EthHdrLen は Ethernet ヘッダ長。これ未満のフレームは運ばない。
	EthHdrLen = 14

	// maxCounter を超える前に鍵を替える。鍵の寿命 (数分) では到達しないが、nonce の再利用だけは形の上でも起こさない。
	maxCounter = 1 << 62
)

// プロトコルの版と用途を束縛する値。相手と食い違えばハンドシェイクが成立しない。
// v2: 開始メッセージに時刻の写しと検証値を足した (112 → 136 バイト)。v1 とは互いに通じない。
// v3: 応答メッセージに検証値を足した (60 → 76 バイト)。v2 とは互いに通じない (両機を同時に入れ替える)。
// v4: 開始メッセージの暗号化ペイロードに希望 MTU (2 バイト、136 → 138 バイト)、応答メッセージの暗号化ペイロードに実効 MTU (2 バイト、76 → 78 バイト) を足した。v3 とは互いに通じない (両機を同時に入れ替える)。
var prologue = []byte("ownvpn L2 tunnel v4")

// 検証値の鍵を作るときの用途の印 (事前共有鍵を Noise とは別の用途に使うので、鍵を分ける)。
// 開始用と応答用も別の鍵にする: 片方の検証値を、もう片方の種別のメッセージの検証値として流用できない。
var (
	initMACLabel = []byte("ownvpn init mac v4")
	respMACLabel = []byte("ownvpn resp mac v4")
)

var suite = noise.NewCipherSuite(noise.DH25519, noise.CipherChaChaPoly, noise.HashBLAKE2s)

var be = binary.BigEndian

// maxDatagram は受け取る UDP の中身の上限。これを超えるものは認証の前に捨てる。
func maxDatagram(maxFrame int) int {
	n := dataHdrLen + maxFrame + tagLen
	if n < initLen {
		n = initLen
	}
	return n
}

// macKey は検証値の鍵を作る: 事前共有鍵を鍵にした BLAKE2s-256 (用途の印 + responder の静的公開鍵)。
// responder の公開鍵を混ぜるので、同じ事前共有鍵を別の responder と使い回していても検証値は流用できない。
func macKey(label, psk, responderPub []byte) ([]byte, error) {
	h, err := blake2s.New256(psk)
	if err != nil {
		return nil, err
	}
	h.Write(label)
	h.Write(responderPub)
	return h.Sum(nil), nil
}

// initMACKey は開始メッセージの検証値の鍵を作る。
func initMACKey(psk, responderPub []byte) ([]byte, error) {
	return macKey(initMACLabel, psk, responderPub)
}

// respMACKey は応答メッセージの検証値の鍵を作る (開始メッセージのものとは用途の印が違う別の鍵)。
func respMACKey(psk, responderPub []byte) ([]byte, error) {
	return macKey(respMACLabel, psk, responderPub)
}

// mac16 は covered に対する検証値 (鍵つき BLAKE2s、16 バイト) を dst に足して返す。
func mac16(dst, key, covered []byte) []byte {
	h, err := blake2s.New128(key)
	if err != nil {
		panic(err) // 鍵長は macKey が決める 32 バイトなので起きない
	}
	h.Write(covered)
	return h.Sum(dst)
}

// initMAC は開始メッセージの先頭 initMACOff バイトに対する検証値を dst に足して返す。
func initMAC(dst, key, msg []byte) []byte { return mac16(dst, key, msg[:initMACOff]) }

// respMAC は応答メッセージの先頭 respNoiseEnd バイト (検証値より前の全バイト) に対する検証値を dst に足して返す。
func respMAC(dst, key, msg []byte) []byte { return mac16(dst, key, msg[:respNoiseEnd]) }

// respMACOK は応答メッセージ (respLen バイト) の検証値を確かめる。
func respMACOK(key, msg []byte) bool {
	var sum [respMACLen]byte
	return subtle.ConstantTimeCompare(respMAC(sum[:0], key, msg), msg[respNoiseEnd:respLen]) == 1
}

// initMACOK は開始メッセージ (initLen バイト) の検証値を確かめる。
func initMACOK(key, msg []byte) bool {
	var sum [initMACLen]byte
	return subtle.ConstantTimeCompare(initMAC(sum[:0], key, msg), msg[initMACOff:initLen]) == 1
}

// headerOK は種別の後ろの予約 3 バイトが 0 であることを確かめる。
func headerOK(b []byte) bool { return b[1] == 0 && b[2] == 0 && b[3] == 0 }

// GenerateKeypair は静的鍵ペア (Curve25519) を作る。
func GenerateKeypair() (noise.DHKey, error) { return noise.DH25519.GenerateKeypair(rand.Reader) }
