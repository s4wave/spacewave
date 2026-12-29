//go:build !tinygo

// Package traceutil wraps runtime/trace so callers compile under TinyGo, which
// lacks the runtime/trace package. The TinyGo build provides no-op equivalents.
package traceutil

import (
	"context"
	"runtime/trace"
)

// Task is a runtime/trace task handle.
type Task struct {
	// inner is the runtime/trace task created while tracing was enabled.
	inner *trace.Task
}

// End ends the task when tracing was active at creation.
func (t *Task) End() {
	if t != nil && t.inner != nil {
		t.inner.End()
	}
}

// noopTask is the shared zero-allocation task returned while tracing is off.
var noopTask Task

// NewTask creates a trace task of the given type rooted at ctx.
// When tracing is disabled, it returns ctx unchanged and a shared no-op task
// without allocating a context value or task ID.
func NewTask(ctx context.Context, taskType string) (context.Context, *Task) {
	if !trace.IsEnabled() {
		return ctx, &noopTask
	}
	ctx, inner := trace.NewTask(ctx, taskType)
	return ctx, &Task{inner: inner}
}

// IsEnabled reports whether tracing is active. Callers check it before
// building an expensive log message.
func IsEnabled() bool {
	return trace.IsEnabled()
}

// Log emits a single trace log message in the given category.
func Log(ctx context.Context, category string, message string) {
	if !trace.IsEnabled() {
		return
	}
	trace.Log(ctx, category, message)
}

// Logf emits a formatted trace log message in the given category.
func Logf(ctx context.Context, category string, format string, args ...any) {
	trace.Logf(ctx, category, format, args...)
}
