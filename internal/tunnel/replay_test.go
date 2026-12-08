package tunnel

import (
	"math/rand"
	"testing"
)

func TestReplayBasic(t *testing.T) {
	var w replayWindow
	step := func(ctr uint64, want bool) {
		t.Helper()
		if got := w.check(ctr); got != want {
			t.Fatalf("check(%d)=%v want %v", ctr, got, want)
		}
		if ok, _ := w.update(ctr); ok != want {
			t.Fatalf("update(%d)=%v want %v", ctr, ok, want)
		}
	}
	step(0, true)
	step(0, false) // 同じものは 2 度受け取らない
	step(1, true)
	step(5, true)
	step(3, true) // 入れ替わり
	step(3, false)
	step(5, false)
	step(5+WindowSize, true)
	step(5, false) // 窓のちょうど外 (最大値から WindowSize 個前)
	step(6, true)  // 窓の最古
	step(6, false)
	step(4, false)    // 窓より古い
	step(1<<40, true) // 大きく飛ぶ
	step(1<<40-1, true)
	step(5+WindowSize, false)
}

// 素朴な実装 (受け取ったカウンタを全部覚える) と、無作為な列で結果が一致すること。
func TestReplayAgainstModel(t *testing.T) {
	rng := rand.New(rand.NewSource(1))
	for round := 0; round < 200; round++ {
		var w replayWindow
		seen := map[uint64]bool{}
		var max uint64
		any := false
		base := uint64(rng.Intn(5000))
		for i := 0; i < 3000; i++ {
			var ctr uint64
			switch rng.Intn(10) {
			case 0: // 大きく進む
				base += uint64(rng.Intn(3 * WindowSize))
				ctr = base
			case 1: // 窓の外の古いもの
				ctr = uint64(rng.Int63n(int64(base + 1)))
			default: // 近傍
				ctr = base + uint64(rng.Intn(200))
				if rng.Intn(3) == 0 {
					base++
				}
			}
			want := !any || ctr > max || (max-ctr < WindowSize && !seen[ctr])
			wantNewest := want && (!any || ctr > max)
			if got := w.check(ctr); got != want {
				t.Fatalf("round %d i %d: check(%d)=%v want %v (max=%d)", round, i, ctr, got, want, max)
			}
			ok, newest := w.update(ctr)
			if ok != want || newest != wantNewest {
				t.Fatalf("round %d i %d: update(%d)=%v,%v want %v,%v (max=%d)", round, i, ctr, ok, newest, want, wantNewest, max)
			}
			if want {
				seen[ctr] = true
				if !any || ctr > max {
					max, any = ctr, true
				}
			}
		}
	}
}
