package plugin_host_isojs

import (
	"context"
	"sync"

	"github.com/pkg/errors"
)

// stopCause latches the error that began an invocation's stop. The first set
// wins, so an error that teardown causes, such as the accept loop failing on
// the closed transport, cannot replace the result. Read err only after set
// returned on the reading goroutine.
type stopCause struct {
	// once guards err.
	once sync.Once
	// err is the latched result; nil is a clean exit.
	err error
}

// set records err unless a cause was already recorded.
func (s *stopCause) set(err error) {
	s.once.Do(func() { s.err = err })
}

// runResult maps a boot or event loop outcome to the invocation result. A
// canceled run reports context.Canceled; an error carries the last stderr
// line, which names the plugin's own failure.
func runResult(ctx context.Context, stage string, err error, stderr *lastLineWriter) error {
	// Cancellation wins, then a clean exit, then the annotated error.
	if ctx.Err() != nil {
		return context.Canceled
	}
	if err == nil {
		return nil
	}
	if reason := stderr.lastLine(); reason != "" {
		return errors.Wrapf(err, "%s: %s", stage, reason)
	}
	return errors.Wrap(err, stage)
}
