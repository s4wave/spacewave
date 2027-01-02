package jc

import (
	"bytes"
	"io"
	"testing"
	"testing/iotest"
	"time"
)

// chunkByteReads chunks n bytes without a boundary, read one byte at a time,
// and returns how long it took.
func chunkByteReads(tb testing.TB, n int) time.Duration {
	// Open a chunker over constant content, whose boundaries are at the maximum.
	tb.Helper()
	r := iotest.OneByteReader(bytes.NewReader(make([]byte, n)))
	ch, err := NewChunkerWithOptions(r, 64, uint64(n), 128, nil)
	if err != nil {
		tb.Fatal(err)
	}

	// Read every chunk.
	start := time.Now()
	total := 0
	for {
		chunk, err := ch.Next(nil)
		if err == io.EOF {
			break
		}
		if err != nil {
			tb.Fatal(err)
		}
		total += chunk.Length
	}
	if total != n {
		tb.Fatalf("chunked %d bytes, want %d", total, n)
	}
	return time.Since(start)
}

// TestChunkerByteReadsScaleLinearly checks that a reader returning one byte at
// a time costs work in proportion to the chunk, not to its square: 16 times
// the bytes takes far less than 256 times as long.
func TestChunkerByteReadsScaleLinearly(t *testing.T) {
	const n = 16 << 10
	small := min(chunkByteReads(t, n), chunkByteReads(t, n), chunkByteReads(t, n))
	large := min(chunkByteReads(t, 16*n), chunkByteReads(t, 16*n))
	if large > 100*small {
		t.Fatalf("%d bytes took %v and %d took %v", n, small, 16*n, large)
	}
}

// BenchmarkChunkerByteReads measures a chunk filled one byte per read.
func BenchmarkChunkerByteReads(b *testing.B) {
	for _, bench := range []struct {
		name string
		size int
	}{{"32KiB", 32 << 10}, {"320KiB", 320 << 10}} {
		b.Run(bench.name, func(b *testing.B) {
			b.SetBytes(int64(bench.size))
			for b.Loop() {
				chunkByteReads(b, bench.size)
			}
		})
	}
}
