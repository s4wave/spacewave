package deadline

import (
	"context"
	"os"
	"testing"
	"time"
)

// TestDeadlineEpochs checks the epoch rules the adapters rely on: extending or
// clearing a deadline keeps a running operation's context live, a passed
// deadline ends it with os.ErrDeadlineExceeded, a later Set lifts it, and the
// parent context ends it with the parent's cause.
func TestDeadlineEpochs(t *testing.T) {
	parent, cancelParent := context.WithCancel(t.Context())
	d := New(parent)
	ctx := d.Context()

	// Shorten, then extend and clear, while the operation runs.
	d.Set(time.Now().Add(20 * time.Millisecond))
	d.Set(time.Now().Add(time.Hour))
	d.Set(time.Time{})
	time.Sleep(50 * time.Millisecond)
	if err := ctx.Err(); err != nil {
		t.Fatalf("extended deadline ended the operation: %v", err)
	}

	// A passing deadline ends it with its cause.
	d.Set(time.Now().Add(10 * time.Millisecond))
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("passed deadline left the operation running")
	}
	if cause := context.Cause(ctx); cause != os.ErrDeadlineExceeded {
		t.Fatalf("cause %v, want os.ErrDeadlineExceeded", cause)
	}

	// An operation started after expiry fails at once, until Set lifts it.
	if cause := context.Cause(d.Context()); cause != os.ErrDeadlineExceeded {
		t.Fatalf("late operation cause %v", cause)
	}
	d.Set(time.Time{})
	lifted := d.Context()
	if err := lifted.Err(); err != nil {
		t.Fatalf("cleared deadline still ends operations: %v", err)
	}

	// Ending the parent ends the operation with the parent's cause.
	cancelParent()
	if cause := context.Cause(lifted); cause != context.Canceled {
		t.Fatalf("parent cancel cause %v, want context.Canceled", cause)
	}
}

// BenchmarkDeadline measures taking an operation context and moving the
// deadline.
func BenchmarkDeadline(b *testing.B) {
	d := New(b.Context())
	d.Set(time.Now().Add(time.Hour))
	b.Run("context", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			_ = d.Context()
		}
	})
	b.Run("set", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			d.Set(time.Now().Add(time.Hour))
		}
	})
}
