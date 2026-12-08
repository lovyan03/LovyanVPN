package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestTrafficSendsExactCountWithPartialFinalBurst(t *testing.T) {
	gen := traffic{pps: 40000, size: 66, count: 11, burst: 4}
	if err := gen.validate(); err != nil {
		t.Fatal(err)
	}
	var count int
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := gen.generate(ctx, make([]byte, gen.size), func(f []byte) error {
		if len(f) != gen.size {
			t.Fatalf("frame length = %d", len(f))
		}
		count++
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != gen.count {
		t.Fatalf("sent %d, want %d", count, gen.count)
	}
	cancel()
	gen.startAt = time.Now().Add(time.Minute).Unix()
	if err := gen.generate(ctx, nil, func([]byte) error {
		t.Fatal("canceled source wrote a frame")
		return nil
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled source: %v", err)
	}
}
