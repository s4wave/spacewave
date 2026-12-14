package frametrack

import (
	"context"
	"io"

	"github.com/sirupsen/logrus"
)

// InputSink is one admitted viewer's input sink.
type InputSink interface {
	// Send forwards an event within the viewer's control-stream lifetime.
	Send(ctx context.Context, input *Input) error
	// Close releases the viewer's held inputs.
	Close() error
}

// ObserveInput binds a stateless event callback for each viewer.
func ObserveInput(observe func(*Input)) func() InputSink {
	return func() InputSink { return inputObserver(observe) }
}

// ServeInput returns a track control handler that applies each admitted
// viewer's input events to its own sink until the control stream ends. The
// handler only reads the control stream.
func ServeInput(le *logrus.Entry, sinks func() InputSink) func(context.Context, io.ReadWriteCloser) {
	return func(ctx context.Context, control io.ReadWriteCloser) {
		// Release this viewer's held input when its control stream ends.
		sink := sinks()
		defer func() {
			if err := sink.Close(); err != nil && ctx.Err() == nil {
				le.WithError(err).Warn("release display input")
			}
		}()

		// Apply only complete input events from the live subscription using one
		// reused packet framing session.
		inputs := NewInputStream(control)
		for {
			input, err := inputs.Read()
			if err != nil || ctx.Err() != nil {
				return
			}
			if err := sink.Send(ctx, input); err != nil {
				if ctx.Err() == nil {
					le.WithError(err).Warn("send display input")
				}
				return
			}
		}
	}
}

// inputObserver applies events to a source without tracking held inputs.
type inputObserver func(*Input)

// Send applies an event to the source.
func (f inputObserver) Send(_ context.Context, input *Input) error {
	f(input)
	return nil
}

// Close ends the binding.
func (f inputObserver) Close() error {
	return nil
}

// _ is a type assertion.
var _ InputSink = inputObserver(nil)
