//go:build !tinygo

package traceutil

import (
	"bytes"
	"context"
	"runtime/trace"
	"testing"
)

// TestNewTaskDisabledZeroAllocs verifies disabled tracing allocates nothing
// and handles End on returned and nil tasks safely.
func TestNewTaskDisabledZeroAllocs(t *testing.T) {
	// Confirm disabled NewTask returns ctx unchanged and allocates nothing.
	ctx := context.Background()
	if IsEnabled() {
		t.Skip("runtime/trace is already enabled")
	}
	gotCtx, task := NewTask(ctx, "test/disabled")
	if gotCtx != ctx {
		t.Fatal("disabled NewTask wrapped ctx")
	}
	task.End()
	(*Task)(nil).End()

	allocs := testing.AllocsPerRun(100, func() {
		_, tk := NewTask(ctx, "test/disabled")
		Log(ctx, "cat", "msg")
		tk.End()
	})
	if allocs != 0 {
		t.Fatalf("disabled NewTask/Log allocated %v times, want 0", allocs)
	}
}

// TestNewTaskEnabledCreatesRuntimeTask verifies enabled tracing creates a live
// runtime/trace task and emits events cleanly.
func TestNewTaskEnabledCreatesRuntimeTask(t *testing.T) {
	// Start an in-memory execution trace for this test.
	var buf bytes.Buffer
	if err := trace.Start(&buf); err != nil {
		t.Fatalf("start trace: %v", err)
	}
	defer trace.Stop()

	// Create and end a task while tracing is active.
	ctx := context.Background()
	gotCtx, task := NewTask(ctx, "test/enabled")
	if gotCtx == ctx || task == nil || task.inner == nil {
		t.Fatal("enabled NewTask did not create a runtime/trace task")
	}
	Log(gotCtx, "cat", "msg")
	task.End()
}
