package tunnel

// replayWindow は受信カウンタの再生検査 (スライド窓のビットマップ)。
// UDP は順序が入れ替わるので、最大値から WindowSize 個前までは「まだ受け取っていなければ受け取る」。
// 窓より古いもの・受け取り済みのものは捨てる。
//
// 使い方は「check で事前に弾く → 復号 (認証) に成功したら update」。
// 認証を通っていないパケットで窓を動かさない (偽のカウンタで窓を先へ送られると、正当なパケットが捨てられる)。
type replayWindow struct {
	any  bool   // 1 つでも受け取ったか
	max  uint64 // 受け取った最大のカウンタ
	bits [windowWords]uint64
}

const (
	// WindowSize は入れ替わりを許す幅 (個)。
	WindowSize = 2048
	// 窓の端が語の途中に掛かるので、語は 1 つ余分に持つ (余分が無いと窓の最古の語と最新の語が同じ場所に重なる)。
	windowWords = WindowSize/64 + 1
)

// check は ctr が受け取り可能か (新しいか、窓の中でまだ受け取っていないか) を返す。状態は変えない。
func (w *replayWindow) check(ctr uint64) bool {
	if !w.any || ctr > w.max {
		return true
	}
	if w.max-ctr >= WindowSize {
		return false
	}
	return w.bits[(ctr/64)%windowWords]&(1<<(ctr%64)) == 0
}

// update は ctr を受け取り済みにする。受け取り可能だったかと、これまでで最大だったかを返す。
// 認証に成功したパケットに対してだけ呼ぶ。
func (w *replayWindow) update(ctr uint64) (ok, newest bool) {
	if !w.check(ctr) {
		return false, false
	}
	if !w.any || ctr > w.max {
		// 窓を進める: 古い最大値の次から新しい最大値までの語を空にする。
		if !w.any {
			w.bits = [windowWords]uint64{}
		} else {
			oldWord, newWord := w.max/64, ctr/64
			if newWord-oldWord >= windowWords {
				w.bits = [windowWords]uint64{}
			} else {
				for i := oldWord + 1; i <= newWord; i++ {
					w.bits[i%windowWords] = 0
				}
			}
		}
		w.any, w.max, newest = true, ctr, true
	}
	w.bits[(ctr/64)%windowWords] |= 1 << (ctr % 64)
	return true, newest
}
