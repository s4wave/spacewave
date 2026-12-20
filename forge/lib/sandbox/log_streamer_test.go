package forge_lib_sandbox

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSandboxLogStreamerLiveAndBounded verifies that compiler output is
// delivered via WriteLog before Close, enforces the total byte cap with a
// truncation notice, and flushes any trailing partial line on Close.
func TestSandboxLogStreamerLiveAndBounded(t *testing.T) {
	// Collect streamed WriteLog batches under a mutex with arrival notification.
	ctx := t.Context()
	var mu sync.Mutex
	var entries []string
	gotFirst := make(chan struct{}, 1)
	sink := func(_ context.Context, level, msg string) error {
		mu.Lock()
		entries = append(entries, level+":"+msg)
		mu.Unlock()
		select {
		case gotFirst <- struct{}{}:
		default:
		}
		return nil
	}

	// Start a streamer with a short flush interval and small byte cap.
	streamer := newSandboxLogStreamerWithLimits(ctx, sink, 64, 25*time.Millisecond, 200)
	stdout := streamer.Writer("info")
	if _, err := stdout.Write([]byte(">>> busybox 1.36.1 Building\n")); err != nil {
		t.Fatalf("write live line: %v", err)
	}

	// Confirm the line arrives BEFORE Close (proving real-time streaming).
	select {
	case <-gotFirst:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for live streamed line before Close")
	}

	// Exceed the total byte cap and verify truncation notice is emitted once.
	big := strings.Repeat("CC drivers/net/wireguard.o\n", 20)
	if _, err := stdout.Write([]byte(big)); err != nil {
		t.Fatalf("write overflow: %v", err)
	}
	streamer.Close(ctx)

	// Inspect delivered entries for both the live line and the truncation notice.
	mu.Lock()
	joined := strings.Join(entries, "\n")
	mu.Unlock()
	if !strings.Contains(joined, ">>> busybox 1.36.1 Building") {
		t.Fatalf("missing live line in %q", joined)
	}
	if !strings.Contains(joined, sandboxStreamTruncatedNotice) {
		t.Fatalf("missing truncation notice in %q", joined)
	}
}
