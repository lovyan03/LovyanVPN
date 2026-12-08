//go:build !darwin || !cgo

package tunnel

func threadCPUTime() uint64 { return 0 }
