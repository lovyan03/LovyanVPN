package tunnel

import (
	"fmt"
	"math/bits"
	"sync/atomic"
	"time"
)

type batchHistogram [6]atomic.Uint64

func (h *batchHistogram) add(n int) {
	h[min(bits.Len(uint(n))-1, len(h)-1)].Add(1)
}

func (h *batchHistogram) String() string {
	return fmt.Sprintf("%d,%d,%d,%d,%d,%d", h[0].Load(), h[1].Load(),
		h[2].Load(), h[3].Load(), h[4].Load(), h[5].Load())
}

type sampledTime struct {
	sequence atomic.Uint64
	totalNS  atomic.Uint64
	samples  atomic.Uint64
}

func (s *sampledTime) start() time.Time {
	if s.sequence.Add(1)&15 == 0 {
		return time.Now()
	}
	return time.Time{}
}

func (s *sampledTime) finish(start time.Time) {
	if !start.IsZero() {
		s.totalNS.Add(uint64(time.Since(start)))
		s.samples.Add(1)
	}
}

func (s *Stats) measurementLine() string {
	// Each loop samples its own OS thread on its next iteration.
	s.cpuGeneration.Add(1)
	return fmt.Sprintf(" bpf_read_calls=%d bpf_read_empty=%d bpf_read_hist=%s udp_tx_calls=%d"+
		" udp_rx_calls=%d udp_rx_empty=%d udp_rx_hist=%s bpf_write_calls=%d"+
		" encrypt_ns=%d encrypt_samples=%d sendto_ns=%d sendto_samples=%d"+
		" decrypt_ns=%d decrypt_samples=%d inject_ns=%d inject_samples=%d tx_thread_cpu_ns=%d rx_thread_cpu_ns=%d",
		s.bpfReadCalls.Load(), s.bpfReadEmpty.Load(), &s.bpfReadHist, s.udpTxCalls.Load(),
		s.UdpRx.Load(), s.udpRxEmpty.Load(), &s.udpRxHist, s.bpfWriteCalls.Load(),
		s.encryptTime.totalNS.Load(), s.encryptTime.samples.Load(), s.sendTime.totalNS.Load(), s.sendTime.samples.Load(),
		s.decryptTime.totalNS.Load(), s.decryptTime.samples.Load(), s.injectTime.totalNS.Load(), s.injectTime.samples.Load(),
		s.txCPU.Load(), s.rxCPU.Load())
}

func (s *Stats) sampleThreadCPU(generation *uint64, baseline uint64, dst *atomic.Uint64) {
	if next := s.cpuGeneration.Load(); next != *generation {
		*generation = next
		if now := threadCPUTime(); now >= baseline {
			dst.Store(now - baseline)
		}
	}
}
