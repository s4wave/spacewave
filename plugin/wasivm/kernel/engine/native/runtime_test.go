package native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCloseDuringCompile closes the runtime while a compile of the built
// BusyBox is in progress. Unguarded, wazero panics when the compile finishes
// after Close. The compile must instead succeed or return ErrClosed, and
// every later compile must return ErrClosed.
func TestCloseDuringCompile(t *testing.T) {
	bb, err := os.ReadFile(filepath.Join("..", "..", "..", "rootfs", "out", "usr", "bin", "busybox"))
	if err != nil {
		t.Skipf("busybox not built: %v", err)
	}
	ctx := context.Background()
	for _, delay := range []time.Duration{0, 10 * time.Millisecond, 50 * time.Millisecond} {
		r := New(ctx, nil)
		done := make(chan error, 1)
		go func() {
			_, err := r.Compile(ctx, bb)
			done <- err
		}()
		// Give the compile a head start; a compile of BusyBox takes
		// hundreds of milliseconds, so Close lands inside it.
		time.Sleep(delay)
		if err := r.Close(ctx); err != nil {
			t.Fatalf("close: %v", err)
		}
		if err := <-done; err != nil && !errors.Is(err, ErrClosed) {
			t.Fatalf("compile racing close after %v: %v", delay, err)
		}
		if _, err := r.Compile(ctx, bb); !errors.Is(err, ErrClosed) {
			t.Fatalf("compile after close = %v, want ErrClosed", err)
		}
	}
}
