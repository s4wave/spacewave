package forge_lib_sandbox

import (
	"bytes"
	"context"
	"testing"
)

func BenchmarkSandboxLogStreamerWriteAndFlush(b *testing.B) {
	ctx := context.Background()
	chunk := bytes.Repeat([]byte("2026-12-26T10:00:00Z INFO compiling module pkg/example/worker.go\n"), 32)
	s := &sandboxLogStreamer{
		ctx:           ctx,
		maxTotalBytes: 1 << 30,
		flushBytes:    1 << 20,
		pending:       make(map[string]*streamChannelState),
		flushCh:       make(chan struct{}, 1),
		sink:          func(context.Context, string, string) error { return nil },
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		s.mu.Lock()
		s.streamedBytes = 0
		s.truncated = false
		s.mu.Unlock()
		if _, err := s.writeLevel("info", chunk); err != nil {
			b.Fatal(err)
		}
		s.flushAll(ctx, false)
	}
}
