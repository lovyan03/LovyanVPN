package tunnel

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/flynn/noise"
	"golang.org/x/crypto/curve25519"
)

// Conn はトンネルが使う UDP の口 (*net.UDPConn が満たす)。
type Conn interface {
	ReadFromUDPAddrPort(b []byte) (int, netip.AddrPort, error)
	WriteToUDPAddrPort(b []byte, addr netip.AddrPort) (int, error)
	SetReadDeadline(t time.Time) error
}

// FrameReader は搬送側から Ethernet フレームを読む。fn に渡すスライスは呼び出しの間だけ有効。
type FrameReader interface {
	ReadFrames(fn func(frame []byte)) (int, error)
}

// FrameWriter は搬送側へ Ethernet フレームを注入する。
type FrameWriter interface {
	WriteFrame(frame []byte) error
}

// Config はトンネル 1 本 (相手 1 台) の設定。
type Config struct {
	Initiator  bool
	Static     noise.DHKey // 自機の静的鍵ペア
	PeerStatic []byte      // 相手の静的公開鍵 (32 バイト)。これ以外の相手は受け付けない
	PSK        []byte      // 事前共有鍵 (32 バイト、必須)

	// Endpoints は initiator が開始メッセージを送る宛先の候補を返す (すぐ返ること。名前解決は呼び出し側が裏で行う)。
	Endpoints func() []netip.AddrPort

	MaxFrame   int              // 運ぶ Ethernet フレームの最大長 (MTU + 14)
	DesiredMTU int              // initiator: 開始メッセージに載せる希望 MTU (0 = MaxFrame-EthHdrLen、範囲外なら 0=相手上限)。responder: 自機上限 MTU
	HostMAC    net.HardwareAddr // 自機のホスト側の MAC。nil でなければ、これが送信元のフレームだけ送り、相手からこれを名乗るフレームは入れない

	Keepalive   time.Duration // initiator: この時間なにも送っていなければ生存確認を送る
	RekeyAfter  time.Duration // initiator: 鍵がこの時間たったら新しいハンドシェイクを始める
	RejectAfter time.Duration // 鍵はこの時間を過ぎたら使わない
	DeadAfter   time.Duration // initiator: 送ったのにこの時間なにも届かなければ再ハンドシェイクを始める
	AckDelay    time.Duration // responder: フレームを受けたのにこの時間なにも送っていなければ空のデータを返す
	HSRetry     time.Duration // initiator: 開始メッセージの再送間隔 (4 回目以降は 5 倍)
	Tick        time.Duration // 時間で動く処理の刻み

	// responder: 受理した開始メッセージの時刻を、プロセスの再起動をまたいで持ち越すための口 (どちらも省略可)。
	// InitTSFloor は前回までのプロセスが受理した時刻の最大値で、これ以下の時刻の開始は受け付けない (0 = 状態なし)。
	// SaveInitTS は開始を受理するたびに、応答を返す前に、その時刻で呼ぶ。失敗しても受理は取り消さない
	// (保存できないことで正規の接続を止めない。失敗は記録に出す)。
	InitTSFloor uint64
	SaveInitTS  func(ts uint64) error

	// responder: 認証済みセッションの昇格や期限切れで実効 MTU が変わったときに呼ぶ (省略可)。
	// rxLoop / timerLoop から呼ばれるため、呼び出し側は重い I/O を同期実行せず非同期に反映すること。
	OnEffectiveMTU func(mtu int)

	Logf func(format string, args ...any)
}

// Defaults は未指定の時間に既定値を入れる。
func (c *Config) Defaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&c.Keepalive, 25*time.Second)
	def(&c.RekeyAfter, 120*time.Second)
	def(&c.RejectAfter, c.RekeyAfter+60*time.Second)
	def(&c.DeadAfter, 5*time.Second)
	def(&c.AckDelay, time.Second)
	def(&c.HSRetry, time.Second)
	def(&c.Tick, 100*time.Millisecond)
	if c.MaxFrame <= 0 {
		c.MaxFrame = 1414
	}
	if c.Logf == nil {
		c.Logf = func(string, ...any) {}
	}
}

func (c *Config) validate() error {
	if len(c.Static.Private) != 32 || len(c.Static.Public) != 32 {
		return errors.New("自機の鍵が 32 バイトでない")
	}
	if len(c.PeerStatic) != 32 {
		return errors.New("相手の公開鍵が 32 バイトでない")
	}
	if len(c.PSK) != 32 {
		return errors.New("事前共有鍵が 32 バイトでない")
	}
	if c.MaxFrame < EthHdrLen || c.MaxFrame > 9000 {
		return fmt.Errorf("MaxFrame %d が範囲外", c.MaxFrame)
	}
	if c.DesiredMTU != 0 && (c.DesiredMTU < MinMTU || c.DesiredMTU > MaxMTU) {
		return fmt.Errorf("DesiredMTU %d が範囲外 (%d〜%d)", c.DesiredMTU, MinMTU, MaxMTU)
	}
	if c.DesiredMTU != 0 && c.DesiredMTU > c.MaxFrame-EthHdrLen {
		return fmt.Errorf("DesiredMTU %d が MaxFrame-EthHdrLen (%d) を超えている", c.DesiredMTU, c.MaxFrame-EthHdrLen)
	}
	if c.Initiator && c.Endpoints == nil {
		return errors.New("initiator には宛先の候補が要る")
	}
	return nil
}

// baseMTU はこの設定の基準 MTU (DesiredMTU が指定されていればそれ、無ければ MaxFrame - EthHdrLen)。
func (c *Config) baseMTU() int {
	if c.DesiredMTU != 0 {
		return c.DesiredMTU
	}
	return c.MaxFrame - EthHdrLen
}

// wireDesiredMTU は開始メッセージの暗号化ペイロードに載せる希望 MTU (範囲外なら 0 = 相手上限に従う)。
func (c *Config) wireDesiredMTU() uint16 {
	m := c.baseMTU()
	if m < MinMTU || m > MaxMTU {
		return 0
	}
	return uint16(m)
}

// PublicFromPrivate は Curve25519 の秘密鍵から公開鍵を計算する。
func PublicFromPrivate(priv []byte) ([]byte, error) {
	if len(priv) != 32 {
		return nil, errors.New("秘密鍵が 32 バイトでない")
	}
	return curve25519.X25519(priv, curve25519.Basepoint)
}

func (c *Config) handshake() (*noise.HandshakeState, error) { return c.handshakeWith(rand.Reader) }

// handshakeWith は一時鍵のもとになる乱数の出どころを指定して Noise の状態を作る。
func (c *Config) handshakeWith(rng io.Reader) (*noise.HandshakeState, error) {
	nc := noise.Config{
		CipherSuite:           suite,
		Random:                rng,
		Pattern:               noise.HandshakeIK,
		Initiator:             c.Initiator,
		Prologue:              prologue,
		PresharedKey:          c.PSK,
		PresharedKeyPlacement: 2,
		StaticKeypair:         c.Static,
	}
	if c.Initiator {
		nc.PeerStatic = c.PeerStatic
	}
	return noise.NewHandshakeState(nc)
}

// responderPub は responder の静的公開鍵 (検証値の鍵を結びつける先)。
func (c *Config) responderPub() []byte {
	if c.Initiator {
		return c.PeerStatic
	}
	return c.Static.Public
}

// macKey は開始メッセージの検証値の鍵を返す (responder の静的公開鍵に結びつく)。
func (c *Config) macKey() ([]byte, error) { return initMACKey(c.PSK, c.responderPub()) }

// respKey は応答メッセージの検証値の鍵を返す。
func (c *Config) respKey() ([]byte, error) { return respMACKey(c.PSK, c.responderPub()) }

// initAttempt は initiator の開始メッセージ 1 通ぶんの試行。
//
// 応答の読み取りに失敗した Noise の状態は使い回さない。flynn/noise v1.1.0 の ReadMessage は、認証タグの不一致では
// 状態を巻き戻すが、DH の失敗 (一時公開鍵が全ゼロ等の、X25519 が拒否する値) では巻き戻さずに返る。その状態で
// 次の応答を読むと、正しい応答でも失敗する。そこで、読み取りが失敗したら (理由を問わず) その状態を捨て、
// 一時鍵のもとの乱数と時刻から「1 通目を書き終えた状態」を作り直す。作り直した 1 通目が送ったものと 1 バイトでも
// 違えば使わない。保証は「偽の応答が何通届いても、同じ試行への正しい応答は成立する」。
// 作り直せなかった試行は hs == nil になり、応答を受け付けない (呼び出し側が試行ごと捨てて、次の開始で復帰する)。
type initAttempt struct {
	cfg     *Config
	key     []byte   // 検証値の鍵
	seed    [32]byte // 一時鍵のもとになる乱数 (状態の作り直しに使う。成立したら消す)
	idx     uint32
	ts      uint64
	msg     []byte                // 送る開始メッセージ (initLen バイト)
	hs      *noise.HandshakeState // 1 通目を書き終えた状態。読み取りに失敗したものは残さない
	peerMTU int                   // 応答から受け取った responder 側の実効 MTU (0 = 指定なし)
}

func (c *Config) newInitAttempt(key []byte, idx uint32, ts uint64) (*initAttempt, error) {
	a := &initAttempt{cfg: c, key: key, idx: idx, ts: ts}
	if _, err := io.ReadFull(rand.Reader, a.seed[:]); err != nil {
		return nil, err
	}
	hs, msg, err := a.build()
	if err != nil {
		return nil, err
	}
	a.hs, a.msg = hs, msg
	return a, nil
}

// build は seed・idx・ts から、1 通目を書き終えた Noise の状態と開始メッセージを作る (同じ入力なら同じ結果)。
func (a *initAttempt) build() (*noise.HandshakeState, []byte, error) {
	// 乱数の出どころは seed の 32 バイトだけ。ライブラリがそれ以上読もうとすれば失敗する (黙って別の値にならない)。
	hs, err := a.cfg.handshakeWith(bytes.NewReader(a.seed[:]))
	if err != nil {
		return nil, nil, err
	}
	msg := make([]byte, 8, initLen)
	msg[0] = typeInit
	be.PutUint32(msg[4:], a.idx)
	var pl [initPayloadLen]byte
	be.PutUint64(pl[:tsLen], a.ts)
	be.PutUint16(pl[tsLen:], a.cfg.wireDesiredMTU())
	if msg, _, _, err = hs.WriteMessage(msg, pl[:]); err != nil {
		return nil, nil, err
	}
	if len(msg) != initNoiseEnd {
		return nil, nil, fmt.Errorf("開始メッセージの長さ %d が想定外", len(msg))
	}
	msg = append(msg, pl[:tsLen]...)
	return hs, initMAC(msg, a.key, msg), nil
}

// readResp は応答の Noise 部分 (応答の [12:respNoiseEnd]) を読む。成立したら鍵 2 本を返す。失敗したら状態を作り直す
// (型の説明を参照)。呼び出し側は、先に応答の検証値を確かめる: 事前共有鍵を持たない者が作った偽物は、ここへ来る前に落ちる。
func (a *initAttempt) readResp(m []byte) (cs1, cs2 *noise.CipherState, ok bool) {
	if a.hs == nil {
		return nil, nil, false
	}
	payload, cs1, cs2, err := a.hs.ReadMessage(nil, m)
	a.hs = nil
	if err == nil && cs1 != nil && cs2 != nil && len(payload) == mtuLen {
		mtu := int(be.Uint16(payload))
		if mtu == 0 || (mtu >= MinMTU && mtu <= MaxMTU) {
			a.peerMTU = mtu
			a.seed = [32]byte{}
			return cs1, cs2, true
		}
	}
	if hs, msg, err := a.build(); err == nil && bytes.Equal(msg, a.msg) {
		a.hs = hs
	}
	return nil, nil, false
}

// session は 1 回のハンドシェイクで得た鍵の 1 世代。
type session struct {
	localIdx  uint32 // 相手がこちら宛てのデータに書く索引
	remoteIdx uint32 // こちらが相手宛てのデータに書く索引
	send      noise.Cipher
	recv      noise.Cipher
	sendCtr   atomic.Uint64
	win       replayWindow // 受信ループだけが触る
	rxAny     bool         // 受信ループだけが触る: この世代で 1 通でも認証済みデータを受けたか
	rxMax     uint64       // 受信ループだけが触る: 認証済みデータの最大カウンタ
	peerMTU   int          // responder: 認証済み開始メッセージで相手が要求した希望 MTU (0 = 指定なし)
	created   int64        // 作った時点の単調時刻 (Engine.mono)
}

func (s *session) expired(now int64, rejectAfter time.Duration) bool {
	return now-s.created >= int64(rejectAfter)
}

// Stats は区間ごとのカウンタ。どこで落ちたかを区別できるように分けてある。
type Stats struct {
	BpfRx, BpfRxBytes                      atomic.Uint64 // 搬送側から読んだフレーム
	DropSrc                                atomic.Uint64 // 送信元 MAC が自分のホスト側でない (読み戻しの疑い) ので送らなかった
	DropTxLen                              atomic.Uint64 // 短すぎる・MaxFrame 超えで送らなかった
	TxNoSession                            atomic.Uint64 // 使える鍵が無くて送れなかった
	UdpTx, UdpTxErr                        atomic.Uint64 // 暗号化して送ったデータ (フレーム)
	KaTx                                   atomic.Uint64 // 生存確認 (空のデータ)
	bpfReadCalls, bpfReadEmpty, udpTxCalls atomic.Uint64
	bpfReadHist                            batchHistogram
	encryptTime, sendTime                  sampledTime
	txCPU                                  atomic.Uint64
	_                                      [128]byte

	KaRx                      atomic.Uint64
	udpRxEmpty, bpfWriteCalls atomic.Uint64
	udpRxHist                 batchHistogram
	decryptTime, injectTime   sampledTime
	rxCPU                     atomic.Uint64
	cpuGeneration             atomic.Uint64

	UdpRx      atomic.Uint64 // 届いたデータグラム (全種別)
	DropLen    atomic.Uint64 // 認証の前: 長さが範囲外
	DropType   atomic.Uint64 // 認証の前: 種別・予約が不正、または役割に合わない種別
	DropIndex  atomic.Uint64 // 認証の前: 知らない索引 (鍵世代が無い)
	DropReplay atomic.Uint64 // 認証の前: 受け取り済み・古すぎるカウンタ
	DropAuth   atomic.Uint64 // 認証に失敗 (改ざん・別の鍵)
	DropPtLen  atomic.Uint64 // 認証の後: 中身の長さがフレームとして不正
	DropRefl   atomic.Uint64 // 認証の後: 相手が自分の MAC を送信元にしたフレーム
	Inj        atomic.Uint64 // 注入したフレーム
	InjBytes   atomic.Uint64
	InjErr     atomic.Uint64
	RxUnique   atomic.Uint64 // 認証済みの一意なデータグラム数 (キープアライブ含む、acceptFrame 判定前)
	RxGap      atomic.Uint64 // 最大カウンタの飛び (欠番の発生累計。未到達の近似値 = RxGap - RxReorder)
	RxReorder  atomic.Uint64 // 順序入れ替わり・遅着で埋まった欠番数

	HsInitTx     atomic.Uint64 // initiator: 開始メッセージを送った回数
	HsInitRx     atomic.Uint64 // responder: 開始メッセージを受けた回数
	HsRespTx     atomic.Uint64
	HsOK         atomic.Uint64 // 確立した鍵世代の数
	HsRejectMAC  atomic.Uint64 // responder: 開始メッセージの検証値が合わない (事前共有鍵を持たない相手・改ざん)。DH の計算の前に捨てる
	HsRejectAuth atomic.Uint64 // 開始・応答を復号できない (PSK の不一致、改ざん、時刻の写しの食い違い)
	// initiator: 進行中の試行の索引に合った応答の検証値が合わない (事前共有鍵を持たない者が作った偽物)。
	// Noise の読み取りの前に、試行の状態に触れずに捨てる
	HsRejectRespMAC atomic.Uint64
	HsRejectKey     atomic.Uint64 // responder: 復号はできたが、登録した相手の公開鍵でない
	HsRejectReplay  atomic.Uint64 // responder: 時刻が進んでいない開始メッセージ (再送されたもの・同じものが別経路で届いたもの)。DH の計算の前に捨てる
	HsRejectRate    atomic.Uint64 // responder: 毎秒の上限超え (検証値と時刻を通ったものだけを数える)
	Roam            atomic.Uint64 // responder: 相手のアドレスが変わった回数
	Wake            atomic.Uint64 // スリープからの復帰を検出した回数 (壁時計だけが大きく進んだ)
}

// Line は 1 行の記録。鍵に関わる値は含まない。
func (s *Stats) Line() string {
	return fmt.Sprintf("bpf_rx=%d bpf_rx_bytes=%d drop_src=%d drop_txlen=%d tx_nosess=%d udp_tx=%d udp_tx_err=%d ka_tx=%d ka_rx=%d "+
		"udp_rx=%d drop_len=%d drop_type=%d drop_index=%d drop_replay=%d drop_auth=%d drop_ptlen=%d drop_refl=%d inj=%d inj_bytes=%d inj_err=%d "+
		"rx_unique=%d rx_gap=%d rx_reorder=%d "+
		"hs_init_tx=%d hs_init_rx=%d hs_resp_tx=%d hs_ok=%d hs_rej_auth=%d hs_rej_key=%d hs_rej_replay=%d hs_rej_rate=%d hs_rej_mac=%d hs_rej_rmac=%d roam=%d wake=%d",
		s.BpfRx.Load(), s.BpfRxBytes.Load(), s.DropSrc.Load(), s.DropTxLen.Load(), s.TxNoSession.Load(), s.UdpTx.Load(), s.UdpTxErr.Load(), s.KaTx.Load(), s.KaRx.Load(),
		s.UdpRx.Load(), s.DropLen.Load(), s.DropType.Load(), s.DropIndex.Load(), s.DropReplay.Load(), s.DropAuth.Load(), s.DropPtLen.Load(), s.DropRefl.Load(), s.Inj.Load(), s.InjBytes.Load(), s.InjErr.Load(),
		s.RxUnique.Load(), s.RxGap.Load(), s.RxReorder.Load(),
		s.HsInitTx.Load(), s.HsInitRx.Load(), s.HsRespTx.Load(), s.HsOK.Load(), s.HsRejectAuth.Load(), s.HsRejectKey.Load(), s.HsRejectReplay.Load(), s.HsRejectRate.Load(), s.HsRejectMAC.Load(), s.HsRejectRespMAC.Load(), s.Roam.Load(), s.Wake.Load()) + s.measurementLine()
}

// DH の計算まで進める開始メッセージの毎秒の上限。数えるのは検証値と時刻を通ったものだけなので、検証値の合わない
// 開始の連打と、受理済みの開始の流し直しでは減らない。受理した時刻は Config.SaveInitTS でファイルにも残すので、
// 受理済みの開始は responder の再起動をまたいでも入口で落ちる (ファイルが無い・壊れている起動では、そのプロセスが
// 受理したものだけ)。
// 事前共有鍵を持たない第三者でも枠を減らせる場合が残る: まだ受理されていない本物の開始の写しを先に届けた場合。
// responder が止まっていた間に initiator が送り続けた開始 (どれも受理されていない) の写しもこれに当たり、再起動後に
// 時刻の古い順に流せば、その数だけ枠を使えて、その間は正規の開始が上限超えで落ちうる
// (より新しい本物の開始が 1 通受理されれば、保存した列は全部無効になる)。
// もう 1 つの役目は、事前共有鍵だけが漏れた場合などに DH の計算量を抑えること。正規の initiator は 1 台で、再送は毎秒 1 回程度。
// 「毎秒」は単調時刻の 1 秒ごとの区切りで数える (壁時計を戻されても同じ秒が続かない)。
const hsPerSecond = 20

// 新しい鍵世代へ切り替えた後、古い世代での受信を続ける時間 (経路上に残ったパケットの分)。
const prevGrace = 15 * time.Second

// wakeDrift は「スリープから復帰した」と見なす、1 刻みの間の壁時計と単調時刻の進みの差。
//
// 鍵の寿命などは単調時刻で数えるが、macOS のスリープ中は単調時刻が進まない。復帰した直後の initiator は鍵を
// 「まだ新しい」と見るのに、起きていた相手は実時間の 180 秒で鍵を捨てている。放っておくと、再接続は
// 「何か送る → 5 秒なにも届かない」か、次の生存確認 (最長 25 秒) まで始まらない。そこで、壁時計だけが大きく
// 進んだことを復帰の印にして、initiator はすぐ開始メッセージを送る。
//
// 10 秒の根拠:
//   - 上側 (これより長いスリープは必ず拾いたい): 見落としたスリープの長さだけ、こちらの鍵の経過時間は相手より
//     少なく数えられる。鍵の更新 (120 秒) から使用停止 (180 秒) までの余裕は 60 秒あり、10 秒未満のずれなら、
//     相手が鍵を捨てる前にこちらの更新が始まる。10 秒未満のスリープを何度も重ねて余裕を使い切った場合は、
//     従来の経路 (応答の途絶の判定) で再接続する。
//   - 下側 (ふつうの時刻合わせで発火させない): 起きている間の時刻合わせ (NTP) の飛びは、ふつう 1 秒に満たない。
//     ゆっくり寄せる補正 (slew) は 1 刻み (既定 100ms) の間にマイクロ秒単位しか動かさない。差は刻みごとに
//     取り直すので、小さい補正が積もって閾値に届くことも無い。処理が詰まって刻みが遅れても、2 つの時計は
//     同じだけ進むので差にならない。
//
// 壁時計が 10 秒以上まとめて進められた場合 (起動直後の時刻合わせ、手での変更) も復帰と見なす。結果は開始メッセージが
// 1 往復増えるだけで、鍵の寿命の判定には影響しない。壁時計が戻る方向のずれは復帰として扱わない。
const wakeDrift = 10 * time.Second

// wallAdvance は prev から cur までの壁時計の進みを返す。
//
// time.Now の値は壁時計と単調時刻の両方の読みを持ち、両方を持つ値どうしの Time.Sub は単調時刻の読みの差を返す。
// スリープ中に進むのは壁時計の読みだけなので、Sub をそのまま使うと復帰の前後の差が 0 に見え、復帰を検出できない。
// Round(0) で単調時刻の読みを捨ててから引くことで、必ず壁時計の読みどうしの差にする。
// (経過時間の判定は逆に単調時刻だけを使う。Engine.mono を参照。)
func wallAdvance(prev, cur time.Time) time.Duration { return cur.Round(0).Sub(prev.Round(0)) }

type pendingHS struct {
	att    *initAttempt
	sentAt int64 // 単調時刻
}

// Engine はトンネル 1 本。Run が返るまで、搬送側と UDP の間でフレームを運ぶ。
type Engine struct {
	group       *responderGroup
	mtuGroup    *responderGroup
	indexUsed   func(uint32) bool
	acceptFrame func([]byte) bool
	DropOverlay atomic.Uint64

	cfg  Config
	conn Conn
	rd   FrameReader
	wr   FrameWriter
	St   Stats

	cur  atomic.Pointer[session] // 送信に使う世代
	prev atomic.Pointer[session] // 1 つ前の世代 (受信だけ)
	next atomic.Pointer[session] // responder: 応答を返したが、相手のデータをまだ受けていない世代

	endpoint atomic.Pointer[netip.AddrPort] // 相手の最新アドレス
	effMTUMu sync.Mutex                     // 単一ピア applyEffectiveMTU の更新と通知の順序を揃える
	effMTU   atomic.Int32                   // 現在適用中の実効 MTU

	// 時計は 2 つを使い分ける。
	//   - 単調時刻 (mono): このプロセスの中の経過時間で決まる判定の全部。鍵の寿命 (更新・使用停止)、古い世代の猶予、
	//     再送間隔、応答の途絶の判定、生存確認の間隔、responder の返信の遅延、毎秒の枠の区切り。壁時計を戻されても
	//     進められても変わらない (壁時計の差で測ると、時計を 1 時間戻された鍵は 1 時間長く使われる)。
	//   - 壁時計 (wallNow): 用途は 2 つだけ。①開始メッセージに入れる時刻。相手の responder が「前回受理したものより
	//     新しいか」を比べる値で、2 台の間で意味を持つ必要があり、プロセスをまたいでも増え続ける必要がある。
	//     ②スリープからの復帰の検出 (wakeDrift)。壁時計だけが大きく進んだことを見て、initiator が開始を早める。
	//     どちらも鍵の寿命や間隔の長さは決めない。
	// 単調時刻は Go の time パッケージのもの (macOS ではスリープ中は進まない。その分を②が補う)。
	start   time.Time        // 単調時刻の起点 (New の時点)
	wallNow func() time.Time // 壁時計。テストで差し替える。値は単調時刻の読みも持つので、差は wallAdvance で求める (Time.Sub を直接使わない)

	// 以下の時刻はすべて単調時刻 (mono の値。0 は「無い」を表すので、mono は 0 を返さない)。
	lastTx     atomic.Int64 // 最後に何か送った時刻
	lastRx     atomic.Int64 // 最後に認証を通ったものを受けた時刻
	awaitSince atomic.Int64 // initiator: 「送ったのにまだ何も届いていない」状態の始まり (0 = 待っていない)
	ackSince   atomic.Int64 // responder: 「フレームを受けたのにまだ何も送っていない」状態の始まり (0 = 無い)

	hsMu      sync.Mutex
	hs        *pendingHS // initiator: 応答待ちのハンドシェイク
	hsAttempt int
	hsReason  string
	lastTS    uint64 // initiator: 最後に使った時刻値 (必ず増やす)
	// initiator: スリープからの復帰を検出してから、新しいハンドシェイクが成立するまで wakeHS が true。この間は、使える鍵が
	// あっても (相手が既に捨てている前提で) 開始メッセージを送り続ける。wakeNow は「再送間隔を待たずに次の 1 通を送る」。
	wakeHS, wakeNow bool

	initKey []byte // 開始メッセージの検証値の鍵 (New で決まり、変わらない)
	respKey []byte // 応答メッセージの検証値の鍵 (同上)

	// responder、受信ループだけが触る
	lastInitTS uint64 // 受理した開始メッセージの時刻の最大値 (相手の壁時計の値。起動時は Config.InitTSFloor)
	hsWindow   int64  // 毎秒の枠を数えている秒 (単調時刻の秒)
	hsCount    int
	saveErrs   int
}

// New はトンネルを作る。rd / wr は搬送側、conn は UDP。
func New(cfg Config, conn Conn, rd FrameReader, wr FrameWriter) (*Engine, error) {
	cfg.Defaults()
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if _, err := cfg.handshake(); err != nil {
		return nil, err
	}
	key, err := cfg.macKey()
	if err != nil {
		return nil, err
	}
	rkey, err := cfg.respKey()
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, conn: conn, rd: rd, wr: wr, initKey: key, respKey: rkey, start: time.Now(), wallNow: time.Now}
	e.effMTU.Store(int32(cfg.baseMTU()))
	if !cfg.Initiator {
		e.lastInitTS = cfg.InitTSFloor
	}
	return e, nil
}

// EffectiveMTU は現在適用中の実効 MTU を返す。
func (e *Engine) EffectiveMTU() int { return int(e.effMTU.Load()) }

// applyEffectiveMTU は実効 MTU を更新し、変化があれば OnEffectiveMTU を呼ぶ (単一ピア responder および initiator 用)。
func (e *Engine) applyEffectiveMTU(peerMTU int) {
	e.effMTUMu.Lock()
	defer e.effMTUMu.Unlock()
	want := e.cfg.baseMTU()
	if peerMTU >= MinMTU && peerMTU < want {
		want = peerMTU
	}
	prev := int(e.effMTU.Swap(int32(want)))
	if want != prev {
		e.cfg.Logf("実効 MTU を変更: %d → %d (相手値=%d 自機上限=%d)", prev, want, peerMTU, e.cfg.baseMTU())
		if e.cfg.OnEffectiveMTU != nil {
			e.cfg.OnEffectiveMTU(want)
		}
	}
}

// mono は New からの経過時間 (ナノ秒、1 以上) を単調時刻で返す。壁時計の変更の影響を受けない。
func (e *Engine) mono() int64 { return int64(time.Since(e.start)) + 1 }

// Established は使える鍵世代があるかを返す。
func (e *Engine) Established() bool {
	s := e.cur.Load()
	return s != nil && !s.expired(e.mono(), e.cfg.RejectAfter)
}

// Peer は相手の最新アドレス (まだ無ければ無効値)。
func (e *Engine) Peer() netip.AddrPort {
	if p := e.endpoint.Load(); p != nil {
		return *p
	}
	return netip.AddrPort{}
}

// SessionAge は、送信に使っている鍵世代ができてからの経過時間 (単調時刻。スリープ中は進まない)。鍵世代が無ければ ok=false。
func (e *Engine) SessionAge() (age time.Duration, ok bool) {
	s := e.cur.Load()
	if s == nil {
		return 0, false
	}
	return time.Duration(e.mono() - s.created), true
}

// StatusLine は記録用の状態 (鍵世代の経過秒・相手アドレス)。
func (e *Engine) StatusLine() string {
	age := int64(-1)
	if s := e.cur.Load(); s != nil {
		age = (e.mono() - s.created) / int64(time.Second)
	}
	peer := "-"
	if p := e.Peer(); p.IsValid() {
		peer = p.String()
	}
	return fmt.Sprintf("sess_age=%d peer=%s", age, peer)
}

// Run は ctx が取り消されるまで運び続ける。
func (e *Engine) Run(ctx context.Context) {
	var wg sync.WaitGroup
	wg.Add(3)
	go func() { defer wg.Done(); e.txLoop(ctx) }()
	go func() { defer wg.Done(); e.rxLoop(ctx) }()
	go func() { defer wg.Done(); e.timerLoop(ctx) }()
	if e.group != nil {
		for _, peer := range e.group.peers[1:] {
			wg.Add(1)
			go func() { defer wg.Done(); peer.timerLoop(ctx) }()
		}
	}
	wg.Wait()
}

func newIndex() uint32 {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return be.Uint32(b[:])
}

// ---------------------------------------------------------------- 送信

// send は plaintext (フレーム、または空 = 生存確認) を今の世代で暗号化して相手へ送る。
// buf は dataHdrLen + len(plaintext) + tagLen 以上の作業領域 (呼び出しごとに専用のもの)。
func (e *Engine) send(buf, plaintext []byte) bool {
	now := e.mono()
	s := e.cur.Load()
	ep := e.endpoint.Load()
	if s == nil || ep == nil || s.expired(now, e.cfg.RejectAfter) {
		e.St.TxNoSession.Add(1)
		return false
	}
	ctr := s.sendCtr.Add(1) - 1
	if ctr >= maxCounter {
		e.St.TxNoSession.Add(1)
		return false
	}
	hdr := buf[:dataHdrLen]
	hdr[0], hdr[1], hdr[2], hdr[3] = typeData, 0, 0, 0
	be.PutUint32(hdr[4:], s.remoteIdx)
	be.PutUint64(hdr[8:], ctr)
	start := e.St.encryptTime.start()
	out := s.send.Encrypt(hdr, ctr, hdr, plaintext)
	e.St.encryptTime.finish(start)
	if _, err := e.writeUDP(out, *ep); err != nil {
		e.St.UdpTxErr.Add(1)
		return false
	}
	e.lastTx.Store(now)
	e.ackSince.Store(0)
	if e.cfg.Initiator {
		e.awaitSince.CompareAndSwap(0, now)
	}
	if len(plaintext) == 0 {
		e.St.KaTx.Add(1)
	} else {
		e.St.UdpTx.Add(1)
	}
	return true
}

func (e *Engine) writeUDP(b []byte, to netip.AddrPort) (int, error) {
	e.St.udpTxCalls.Add(1)
	start := e.St.sendTime.start()
	n, err := e.conn.WriteToUDPAddrPort(b, to)
	e.St.sendTime.finish(start)
	return n, err
}

func (e *Engine) txLoop(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	baseline := threadCPUTime()
	defer func() { e.St.txCPU.Store(threadCPUTime() - baseline) }()
	var generation uint64
	buf := make([]byte, dataHdrLen+e.cfg.MaxFrame+tagLen)
	for ctx.Err() == nil {
		e.St.sampleThreadCPU(&generation, baseline, &e.St.txCPU)
		n, err := e.rd.ReadFrames(func(f []byte) {
			if e.group == nil {
				e.St.BpfRx.Add(1)
				e.St.BpfRxBytes.Add(uint64(len(f)))
			}
			if len(f) < EthHdrLen || len(f) > e.cfg.MaxFrame {
				e.St.DropTxLen.Add(1)
				return
			}
			// 相手へ運ぶのは、自分のホスト側が出したフレームだけ。注入したフレームを読み戻して送り返すと 2 台の間で増幅する。
			if e.cfg.HostMAC != nil && !bytes.Equal(f[6:12], e.cfg.HostMAC) {
				e.St.DropSrc.Add(1)
				return
			}
			if e.group != nil {
				e.group.send(buf, f)
			} else {
				e.send(buf, f)
			}
		})
		if n > 0 {
			e.St.bpfReadCalls.Add(1)
			e.St.bpfReadHist.add(n)
		} else if err == nil {
			e.St.bpfReadEmpty.Add(1)
		}
		if err != nil && ctx.Err() == nil {
			e.cfg.Logf("搬送側の読み取りに失敗: %v", err)
			sleepCtx(ctx, 200*time.Millisecond)
		}
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// ---------------------------------------------------------------- 受信

// fastUDPConn は固定タイムアウト受信と単一ピア connect() 高速送信に対応する UDP ソケットの拡張インタフェース。
type fastUDPConn interface {
	ReadUDPWithDefaultTimeout(b []byte) (int, netip.AddrPort, error)
	ConnectPeer(to netip.AddrPort) error
	DisconnectPeer()
}

func (e *Engine) rxLoop(ctx context.Context) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	baseline := threadCPUTime()
	defer func() { e.St.rxCPU.Store(threadCPUTime() - baseline) }()
	var generation uint64
	limit := maxDatagram(e.cfg.MaxFrame)
	buf := make([]byte, limit+1) // 1 バイト余分に読んで、上限を超えたものを見分ける
	pt := make([]byte, 0, e.cfg.MaxFrame+tagLen)
	ka := make([]byte, dataHdrLen+tagLen)
	fast, hasFast := e.conn.(fastUDPConn)
	for ctx.Err() == nil {
		e.St.sampleThreadCPU(&generation, baseline, &e.St.rxCPU)
		var (
			n    int
			from netip.AddrPort
			err  error
		)
		if hasFast {
			n, from, err = fast.ReadUDPWithDefaultTimeout(buf)
		} else {
			e.conn.SetReadDeadline(time.Now().Add(200 * time.Millisecond))
			n, from, err = e.conn.ReadFromUDPAddrPort(buf)
		}
		if err != nil {
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				e.St.udpRxEmpty.Add(1)
				continue
			}
			if hasFast && e.cfg.Initiator && errors.Is(err, syscall.ECONNREFUSED) {
				fast.DisconnectPeer()
				continue
			}
			if ctx.Err() == nil {
				e.cfg.Logf("UDP の読み取りに失敗: %v", err)
				sleepCtx(ctx, 200*time.Millisecond)
			}
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		if e.group != nil {
			e.group.receive(buf[:n], limit, from, pt, ka)
			continue
		}
		e.St.UdpRx.Add(1)
		e.St.udpRxHist.add(1)
		e.handle(buf[:n], limit, from, pt, ka)
	}
}

// handle は届いたデータグラム 1 個を処理する。認証の前に、長さの上限と種別を検査する。
func (e *Engine) handle(b []byte, limit int, from netip.AddrPort, pt, ka []byte) {
	if len(b) > limit || len(b) < dataHdrLen+tagLen {
		e.St.DropLen.Add(1)
		return
	}
	if !headerOK(b) {
		e.St.DropType.Add(1)
		return
	}
	switch b[0] {
	case typeData:
		e.handleData(b, from, pt, ka)
	case typeInit:
		if e.cfg.Initiator {
			e.St.DropType.Add(1)
			return
		}
		if len(b) != initLen {
			e.St.DropLen.Add(1)
			return
		}
		e.handleInit(b, from)
	case typeResp:
		if !e.cfg.Initiator {
			e.St.DropType.Add(1)
			return
		}
		if len(b) != respLen {
			e.St.DropLen.Add(1)
			return
		}
		e.handleResp(b, from, ka)
	default:
		e.St.DropType.Add(1)
	}
}

func (e *Engine) handleData(b []byte, from netip.AddrPort, pt, ka []byte) {
	// 長さの上限は handle で検査済み (dataHdrLen + MaxFrame + tagLen 以下)。
	idx := be.Uint32(b[4:])
	ctr := be.Uint64(b[8:])
	now := e.mono()
	var s *session
	isNext := false
	if c := e.cur.Load(); c != nil && c.localIdx == idx {
		s = c
	} else if p := e.prev.Load(); p != nil && p.localIdx == idx {
		s = p
	} else if x := e.next.Load(); x != nil && x.localIdx == idx {
		s, isNext = x, true
	}
	if s == nil || s.expired(now, e.cfg.RejectAfter) {
		e.St.DropIndex.Add(1)
		return
	}
	if !s.win.check(ctr) {
		e.St.DropReplay.Add(1)
		return
	}
	start := e.St.decryptTime.start()
	plain, err := s.recv.Decrypt(pt[:0], ctr, b[:dataHdrLen], b[dataHdrLen:])
	e.St.decryptTime.finish(start)
	if err != nil {
		e.St.DropAuth.Add(1)
		return
	}
	// ここから先は認証済み。再生窓・鍵世代・相手アドレスは、認証を通ったパケットでだけ動かす。
	ok, newest := s.win.update(ctr)
	if ok {
		e.St.RxUnique.Add(1)
		if !newest {
			e.St.RxReorder.Add(1)
		} else {
			if !s.rxAny {
				if ctr > 0 {
					e.St.RxGap.Add(ctr)
				}
			} else if ctr > s.rxMax+1 {
				e.St.RxGap.Add(ctr - s.rxMax - 1)
			}
			s.rxAny, s.rxMax = true, ctr
		}
	}
	if len(plain) != 0 && e.acceptFrame != nil && !e.acceptFrame(plain) {
		// 照合で配送を拒んでも、認証済みの送信が届いたことは通常の AckDelay で知らせる。
		// 配送できないことだけで initiator が応答の途絶と判断し、再鍵するのを防ぐ。
		e.ackSince.CompareAndSwap(0, now)
		e.DropOverlay.Add(1)
		return
	}
	e.lastRx.Store(now)
	if e.cfg.Initiator {
		e.awaitSince.Store(0)
	} else {
		if isNext {
			// 相手が新しい鍵でデータを送ってきた = 相手もこの鍵を持っている。ここで世代を切り替える。
			e.prev.Store(e.cur.Load())
			e.cur.Store(s)
			e.next.Store(nil)
			e.St.HsOK.Add(1)
			e.cfg.Logf("handshake 完了 (responder) peer=%s 鍵世代=%d 希望MTU=%d", from, e.St.HsOK.Load(), s.peerMTU)
			if e.mtuGroup != nil {
				e.mtuGroup.recomputeMTU()
			} else {
				e.applyEffectiveMTU(s.peerMTU)
			}
		}
		// 相手のアドレスは、今の世代で認証を通った最新のパケットの送信元に追従する。
		if s == e.cur.Load() && newest {
			if old := e.endpoint.Load(); old == nil || *old != from {
				e.endpoint.Store(&from)
				if old != nil {
					e.St.Roam.Add(1)
					e.cfg.Logf("相手のアドレスが変わった: %s → %s", *old, from)
				}
			}
		}
	}
	if len(plain) == 0 {
		e.St.KaRx.Add(1)
		if !e.cfg.Initiator {
			e.send(ka, nil) // 生存確認にはすぐ返す (initiator は返さないので往復は 1 回で止まる)
		}
		return
	}
	if len(plain) < EthHdrLen || len(plain) > e.cfg.MaxFrame {
		e.St.DropPtLen.Add(1)
		return
	}
	if eff := e.EffectiveMTU(); eff >= MinMTU && len(plain) > eff+EthHdrLen {
		e.St.DropPtLen.Add(1)
		return
	}
	if e.cfg.HostMAC != nil && bytes.Equal(plain[6:12], e.cfg.HostMAC) {
		e.St.DropRefl.Add(1)
		return
	}
	if !e.cfg.Initiator {
		e.ackSince.CompareAndSwap(0, now)
	}
	e.St.bpfWriteCalls.Add(1)
	start = e.St.injectTime.start()
	err = e.wr.WriteFrame(plain)
	e.St.injectTime.finish(start)
	if err != nil {
		e.St.InjErr.Add(1)
		return
	}
	e.St.Inj.Add(1)
	e.St.InjBytes.Add(uint64(len(plain)))
}

// handleInit は responder が開始メッセージを処理する。
//
// DH の計算より前に、状態を持たずに確かめられるものを先に確かめる: ①検証値 (事前共有鍵を持つ相手が作ったか)
// ②時刻が前回受理したものより進んでいるか (このプロセスが受理したものの流し直しでないか)。どちらかで落ちたものには
// 何も返さず、毎秒の枠も減らさない。応答を返すのは Noise の認証まで通った開始メッセージに対してだけで、応答 (78 バイト) は
// 開始 (138 バイト) より短い。認証されるのは開始メッセージの中身で、届けた送信元ではない: 未受理の本物の写し
// (responder が止まっていた間に送られたものを含む) は、ここを通って枠を使い、応答が送信元へ返る
// (wire.go 冒頭と hsPerSecond の説明を参照)。
//
// ②の「前回受理したもの」は、起動時は Config.InitTSFloor (前回までのプロセスがファイルに残した値) から始まる。
// 以前は受理した時刻をプロセスの中にしか持たず、再起動の直後は過去に受理された開始の写しが全部ここを通った。
// 比べるのは相手 (initiator) の壁時計の値どうしで、この端末の時計は使わない。
func (e *Engine) handleInit(b []byte, from netip.AddrPort) {
	e.St.HsInitRx.Add(1)
	if !initMACOK(e.initKey, b) {
		if e.St.HsRejectMAC.Add(1) <= 5 {
			e.cfg.Logf("handshake 拒否: 開始メッセージの検証値が合わない from=%s (事前共有鍵か、相手が登録したこちらの公開鍵が食い違っている可能性)", from)
		}
		return
	}
	e.handleVerifiedInit(b, from)
}

func (e *Engine) handleVerifiedInit(b []byte, from netip.AddrPort) {
	ts := be.Uint64(b[initNoiseEnd:])
	if ts <= e.lastInitTS {
		e.St.HsRejectReplay.Add(1)
		return
	}
	now := e.mono()
	if sec := now / int64(time.Second); sec != e.hsWindow {
		e.hsWindow, e.hsCount = sec, 0
	}
	if e.hsCount++; e.hsCount > hsPerSecond {
		e.St.HsRejectRate.Add(1)
		return
	}
	hs, err := e.cfg.handshake()
	if err != nil {
		return
	}
	payload, _, _, err := hs.ReadMessage(nil, b[8:initNoiseEnd])
	if err != nil {
		e.St.HsRejectAuth.Add(1)
		return
	}
	if subtle.ConstantTimeCompare(hs.PeerStatic(), e.cfg.PeerStatic) != 1 {
		if e.St.HsRejectKey.Add(1) <= 5 {
			e.cfg.Logf("handshake 拒否: 登録していない公開鍵の相手 from=%s", from)
		}
		return
	}
	// 時刻と希望 MTU の正本は Noise が認証した中身。外に出ている時刻の写しと違えば受け付けない
	// (写しだけを進めた開始メッセージで、取り置いた 1 通目を通させない)。
	if len(payload) != initPayloadLen || be.Uint64(payload[:tsLen]) != ts {
		e.St.HsRejectAuth.Add(1)
		return
	}
	peerMTU := int(be.Uint16(payload[tsLen:]))
	if peerMTU != 0 && (peerMTU < MinMTU || peerMTU > MaxMTU) {
		e.St.HsRejectAuth.Add(1)
		return
	}
	s := &session{localIdx: e.freshIndex(), remoteIdx: be.Uint32(b[4:]), peerMTU: peerMTU, created: now}
	respMTU := e.cfg.baseMTU()
	if peerMTU >= MinMTU && peerMTU < respMTU {
		respMTU = peerMTU
	}
	var respPayload [mtuLen]byte
	if respMTU >= MinMTU && respMTU <= MaxMTU {
		be.PutUint16(respPayload[:], uint16(respMTU))
	}
	out := make([]byte, 12, respLen)
	out[0] = typeResp
	be.PutUint32(out[4:], s.localIdx)
	be.PutUint32(out[8:], s.remoteIdx)
	out, cs1, cs2, err := hs.WriteMessage(out, respPayload[:])
	if err != nil || cs1 == nil || cs2 == nil {
		e.cfg.Logf("handshake 応答の作成に失敗: %v", err)
		return
	}
	// 検証値は、ここまでの全バイト (種別・索引 2 つ・Noise 2 通目) に対して付ける。相手はこれを Noise の読み取りの前に確かめる。
	out = respMAC(out, e.respKey, out)
	// Noise の取り決め: 1 つ目が initiator → responder、2 つ目が responder → initiator。
	s.recv, s.send = cs1.Cipher(), cs2.Cipher()
	e.lastInitTS = ts
	// 受理した時刻を、応答を返す前に残す (返した後に落ちても、この開始は再起動後に通らない)。
	if e.cfg.SaveInitTS != nil {
		if err := e.cfg.SaveInitTS(ts); err != nil {
			if e.saveErrs++; e.saveErrs <= 5 {
				e.cfg.Logf("受理した開始の時刻を保存できない (受理は続ける。再起動後は、保存できた最後の値までしか拒否できない): %v", err)
			}
		}
	}
	// 応答を返しただけでは世代も相手アドレスも切り替えない。相手が新しい鍵でデータを送ってきた時点で切り替える
	// (開始メッセージを盗み取って流し直しただけの第三者は、鍵を持たないのでそこへ進めない)。
	e.next.Store(s)
	if _, err := e.writeUDP(out, from); err != nil {
		e.St.UdpTxErr.Add(1)
		return
	}
	e.St.HsRespTx.Add(1)
}

// freshIndex は使用中の世代と重ならない索引を返す。
func (e *Engine) freshIndex() uint32 {
	for {
		idx := newIndex()
		if e.indexUsed != nil {
			if !e.indexUsed(idx) {
				return idx
			}
			continue
		}
		clash := false
		for _, p := range []*session{e.cur.Load(), e.prev.Load(), e.next.Load()} {
			if p != nil && p.localIdx == idx {
				clash = true
			}
		}
		if !clash {
			return idx
		}
	}
}

// handleResp は initiator が応答を処理する。
//
// 順序は ①進行中の試行の索引との照合 ②検証値 ③Noise の読み取り。②で落ちたものは、試行の状態 (Noise の状態・
// 再送の予定) に一切触れずに捨て、hs_rej_rmac に数える。以前は②が無く、索引さえ合えば誰が作った応答でも③まで進み、
// 偽物 1 通ごとに DH の計算と状態の作り直し (約 350µs) を受信ループにさせられた。開始メッセージの入口
// (handleInit の検証値) と同じ考え方を応答にも入れたもの。
// ②の役割は「偽物を安く落とす」ことだけ: 記録した本物の応答は②を通るが、その応答の索引と一時鍵は過去の試行のもの
// なので、①か③で落ちる。応答の新しさを見分けるための状態は持たない。
func (e *Engine) handleResp(b []byte, from netip.AddrPort, ka []byte) {
	e.hsMu.Lock()
	p := e.hs
	if p == nil || be.Uint32(b[8:]) != p.att.idx {
		e.hsMu.Unlock()
		e.St.DropIndex.Add(1)
		return
	}
	if !respMACOK(e.respKey, b) {
		e.hsMu.Unlock()
		if e.St.HsRejectRespMAC.Add(1) <= 5 {
			e.cfg.Logf("handshake 応答を捨てた: 検証値が合わない from=%s (偽の応答、または相手の版・事前共有鍵が食い違っている可能性)", from)
		}
		return
	}
	// 検証値を通った応答でも、進行中の試行は壊れない: 読み取りに失敗した Noise の状態は捨てて作り直す (initAttempt の説明を参照)。
	cs1, cs2, ok := p.att.readResp(b[12:respNoiseEnd])
	if !ok {
		n := e.St.HsRejectAuth.Add(1)
		lost := p.att.hs == nil
		if lost {
			// 状態を作り直せなかった。この試行は捨て、次の刻みで新しい開始メッセージを送る。
			e.hs = nil
		}
		e.hsMu.Unlock()
		if lost {
			e.cfg.Logf("handshake の状態を作り直せないので、この試行を捨てて開始し直す")
		}
		if n <= 5 {
			e.cfg.Logf("handshake 応答を認証できない from=%s (相手の公開鍵が食い違っている、または偽の応答の可能性)", from)
		}
		return
	}
	now := e.mono()
	s := &session{localIdx: p.att.idx, remoteIdx: be.Uint32(b[4:]), created: now}
	s.send, s.recv = cs1.Cipher(), cs2.Cipher()
	rtt := time.Duration(now - p.sentAt)
	attempt, reason, respMTU := e.hsAttempt, e.hsReason, p.att.peerMTU
	e.hs, e.hsAttempt = nil, 0
	e.wakeHS, e.wakeNow = false, false // 復帰後の再接続が済んだ
	e.prev.Store(e.cur.Load())
	e.cur.Store(s)
	e.endpoint.Store(&from)
	e.awaitSince.Store(0)
	e.lastRx.Store(now)
	e.hsMu.Unlock()
	e.applyEffectiveMTU(respMTU)
	if fast, ok := e.conn.(fastUDPConn); ok {
		_ = fast.ConnectPeer(from)
	}
	e.cfg.Logf("handshake 完了 (initiator) peer=%s 往復=%.1fms 試行=%d 理由=%s 鍵世代=%d", from, float64(rtt)/1e6, attempt, reason, e.St.HsOK.Add(1))
	// すぐに空のデータを送る: responder は、新しい鍵のデータを受けて初めて世代と相手アドレスを切り替える。
	e.send(ka, nil)
}

// ---------------------------------------------------------------- 時間で動く処理

func (e *Engine) timerLoop(ctx context.Context) {
	t := time.NewTicker(e.cfg.Tick)
	defer t.Stop()
	ka := make([]byte, dataHdrLen+tagLen)
	prevWall, prevMono := e.wallNow(), e.mono()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := e.mono()
		// スリープからの復帰の検出 (wakeDrift の説明を参照)。前の刻みからの壁時計の進みが、単調時刻の進みより
		// wakeDrift 以上大きければ復帰と見なす。基準は刻みごとに取り直す。戻る方向 (差が負) は何もしない。
		wall := e.wallNow()
		drift := wallAdvance(prevWall, wall) - time.Duration(now-prevMono)
		prevWall, prevMono = wall, now
		if drift >= wakeDrift {
			e.St.Wake.Add(1)
			e.cfg.Logf("wake detected drift=%.1fs (壁時計だけが進んだ = スリープからの復帰と見なす)", drift.Seconds())
			if e.cfg.Initiator {
				e.hsMu.Lock()
				// 確立済みでも試行中でも、再送間隔を待たずにすぐ開始メッセージを送る。再送の数え直しもする (短い間隔から)。
				e.wakeHS, e.wakeNow, e.hsAttempt = true, true, 0
				e.hsMu.Unlock()
			}
		}
		// 古い世代を捨てる (鍵を持ち続けない)。
		if p := e.prev.Load(); p != nil {
			c := e.cur.Load()
			if p.expired(now, e.cfg.RejectAfter) || (c != nil && now-c.created >= int64(prevGrace)) {
				e.prev.CompareAndSwap(p, nil)
			}
		}
		if e.cfg.Initiator {
			e.initiatorTick(now, ka)
		} else {
			if e.group != nil {
				e.group.recomputeMTU()
			} else if e.mtuGroup == nil {
				if c := e.cur.Load(); c == nil || c.expired(now, e.cfg.RejectAfter) {
					e.applyEffectiveMTU(0)
				}
			}
			if since := e.ackSince.Load(); since != 0 && now-since >= int64(e.cfg.AckDelay) {
				// フレームを受け続けているのに返すものが無いとき、相手が「届いている」と分かるように空のデータを返す。
				e.ackSince.Store(0) // 送れなくても (鍵世代が無い等) 刻みごとに繰り返さない
				e.send(ka, nil)
			}
		}
	}
}

func (e *Engine) initiatorTick(now int64, ka []byte) {
	e.maybeInit(now)
	// まだ 1 度も送れていない (lastTx が 0) なら、間隔を待たずに送る。
	if c := e.cur.Load(); c != nil && !c.expired(now, e.cfg.RejectAfter) {
		if last := e.lastTx.Load(); last == 0 || now-last >= int64(e.cfg.Keepalive) {
			e.send(ka, nil)
		}
	}
}

// handshakeReason は、新しいハンドシェイクが要る理由を返す (要らなければ空)。hsMu を持って呼ぶ。now は単調時刻。
func (e *Engine) handshakeReason(now int64) string {
	c := e.cur.Load()
	switch {
	case c == nil:
		return "初回"
	case e.wakeHS:
		// 使える鍵があるように見えても、スリープの間に相手が捨てている可能性がある。成立するまでこの理由が続く。
		return "スリープからの復帰"
	case now-c.created >= int64(e.cfg.RekeyAfter):
		return "鍵の更新"
	}
	if since := e.awaitSince.Load(); since != 0 && now-since >= int64(e.cfg.DeadAfter) {
		return "応答が途絶えた"
	}
	return ""
}

// maybeInit は、ハンドシェイクが要る状態で再送間隔が過ぎていれば、新しい開始メッセージを送る。
// 再送のたびに一時鍵と時刻を作り直す (前の試行への遅れた応答は索引が合わないので捨てられる)。
//
// 要否の判断は hsMu の中で行う: 応答の処理 (handleResp) は同じ鍵の中で世代を入れ替えるので、
// 外で判断すると「応答が届いて確立した直後に、古い判断のまま次の開始メッセージを送る」ことが起きる。
//
// now は単調時刻で、要否と再送間隔の判断に使う。開始メッセージに入れる時刻だけは壁時計から取る (相手が前回の
// 受理と比べる値なので、プロセスをまたいで増え続ける必要がある)。壁時計が戻っても、同じプロセスの中では
// 前回の値 + 1 を使うので、時刻は必ず増える。
func (e *Engine) maybeInit(now int64) {
	e.hsMu.Lock()
	reason := e.handshakeReason(now)
	if reason == "" {
		e.hsMu.Unlock()
		return
	}
	if e.hs != nil && !e.wakeNow { // 復帰の直後の 1 通は、再送間隔を待たない
		wait := e.cfg.HSRetry
		if e.hsAttempt > 3 {
			wait *= 5
		}
		if now-e.hs.sentAt < int64(wait) {
			e.hsMu.Unlock()
			return
		}
	}
	ts := uint64(e.wallNow().UnixNano())
	if ts <= e.lastTS {
		ts = e.lastTS + 1
	}
	e.lastTS = ts
	att, err := e.cfg.newInitAttempt(e.initKey, newIndex(), ts)
	if err != nil {
		e.hsMu.Unlock()
		e.cfg.Logf("handshake 開始メッセージの作成に失敗: %v", err)
		return
	}
	msg := att.msg
	e.hs = &pendingHS{att: att, sentAt: now}
	e.wakeNow = false
	e.hsAttempt++
	e.hsReason = reason
	attempt := e.hsAttempt
	e.hsMu.Unlock()

	eps := e.cfg.Endpoints()
	if fast, ok := e.conn.(fastUDPConn); ok {
		curEP := e.endpoint.Load()
		if attempt > 1 || reason != "鍵の更新" || len(eps) != 1 || curEP == nil || *curEP != eps[0] {
			fast.DisconnectPeer()
		}
	}
	sent := 0
	for _, ep := range eps {
		if _, err := e.writeUDP(msg, ep); err == nil {
			sent++
		}
	}
	e.St.HsInitTx.Add(1)
	if attempt <= 3 || attempt%12 == 0 {
		e.cfg.Logf("handshake 開始 試行=%d 理由=%s 宛先=%v 送れた数=%d", attempt, reason, eps, sent)
	}
}

// ---------------------------------------------------------------- 単発の確認

// Probe はハンドシェイクだけを試す (データは送らないので、成立しても responder の今の鍵世代・相手アドレスは変わらない)。
// 応答を認証できたら true。tries 回の開始メッセージそれぞれに wait まで待つ。
func Probe(cfg Config, conn Conn, eps []netip.AddrPort, tries int, wait time.Duration) (bool, netip.AddrPort, error) {
	cfg.Initiator = true
	if cfg.Endpoints == nil {
		cfg.Endpoints = func() []netip.AddrPort { return eps }
	}
	cfg.Defaults()
	if err := cfg.validate(); err != nil {
		return false, netip.AddrPort{}, err
	}
	key, err := cfg.macKey()
	if err != nil {
		return false, netip.AddrPort{}, err
	}
	rkey, err := cfg.respKey()
	if err != nil {
		return false, netip.AddrPort{}, err
	}
	buf := make([]byte, respLen+1)
	for i := 0; i < tries; i++ {
		idx := newIndex()
		// 開始メッセージの時刻は壁時計 (相手が前回の受理と比べる値)。待ち時間の判定は time.Time どうしの比較で、単調時刻で測られる。
		att, err := cfg.newInitAttempt(key, idx, uint64(time.Now().UnixNano()))
		if err != nil {
			return false, netip.AddrPort{}, err
		}
		for _, ep := range eps {
			conn.WriteToUDPAddrPort(att.msg, ep)
		}
		deadline := time.Now().Add(wait)
		for time.Now().Before(deadline) {
			conn.SetReadDeadline(deadline)
			n, from, err := conn.ReadFromUDPAddrPort(buf)
			if err != nil {
				break
			}
			b := buf[:n]
			if n != respLen || b[0] != typeResp || !headerOK(b) || be.Uint32(b[8:]) != idx || !respMACOK(rkey, b) {
				continue
			}
			// 偽の応答が先に届いても、同じ試行への正しい応答は成立する (initAttempt の説明を参照)。
			if _, _, ok := att.readResp(b[12:respNoiseEnd]); ok {
				return true, netip.AddrPortFrom(from.Addr().Unmap(), from.Port()), nil
			}
		}
	}
	return false, netip.AddrPort{}, nil
}
