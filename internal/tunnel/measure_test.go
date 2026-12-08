package tunnel

import (
	"strings"
	"testing"
	"time"
)

func TestMeasurementCounters(t *testing.T) {
	var s Stats
	for _, n := range []int{1, 2, 3, 4, 7, 8, 15, 16, 31, 32, 512} {
		s.bpfReadHist.add(n)
	}
	for i := 1; i <= 33; i++ {
		start := s.encryptTime.start()
		if start.IsZero() == (i%16 == 0) {
			t.Fatalf("sample index %d", i)
		}
		if !start.IsZero() {
			start = start.Add(-time.Millisecond)
		}
		s.encryptTime.finish(start)
	}
	if s.encryptTime.totalNS.Load() < 2*uint64(time.Millisecond) {
		t.Fatal("missing sampled duration")
	}
	for _, want := range []string{" bpf_read_hist=1,2,2,2,2,2 ", " encrypt_samples=2 "} {
		if got := s.Line(); !strings.Contains(got, want) {
			t.Fatalf("missing %q in %q", want, got)
		}
	}
}
