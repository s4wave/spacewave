package frametrack

import (
	"context"
	"io"

	"github.com/s4wave/spacewave/media/track"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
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
// handler writes nothing to the control stream, and closes it when it returns.
func ServeInput(le *logrus.Entry, sinks func() InputSink) func(context.Context, io.ReadWriteCloser) {
	return ServeInputWithCursor(le, sinks, nil)
}

// ServeInputWithCursor behaves like ServeInput and, when subscribeCursor is
// non-nil, streams deduplicated server-to-client CursorImage updates back over
// the same bidirectional control stream with zero extra QUIC streams.
func ServeInputWithCursor(
	le *logrus.Entry,
	sinks func() InputSink,
	subscribeCursor func() (<-chan *CursorImage, func()),
) func(context.Context, io.ReadWriteCloser) {
	return ServeInputWithEvents(le, sinks, subscribeCursor, nil)
}

// ServeInputWithEvents behaves like ServeInput and multiplexes optional
// server-to-client CursorImage and AudioFrame FrameEvents back over the same
// bidirectional control stream with zero extra QUIC streams. It closes the
// control stream when it returns.
func ServeInputWithEvents(
	le *logrus.Entry,
	sinks func() InputSink,
	subscribeCursor func() (<-chan *CursorImage, func()),
	subscribeAudio func() (<-chan *AudioFrame, func()),
) func(context.Context, io.ReadWriteCloser) {
	return func(ctx context.Context, control io.ReadWriteCloser) {
		// Release this viewer's held input when its control stream ends.
		sink := sinks()
		defer func() {
			if err := sink.Close(); err != nil && ctx.Err() == nil {
				le.WithError(err).Warn("release display input")
			}
		}()

		// Forward server-to-client cursor and audio FrameEvents on the control stream.
		eventCtx, stopEvents := context.WithCancel(ctx)
		var eventDone chan struct{}
		if subscribeCursor != nil || subscribeAudio != nil {
			var cursorCh <-chan *CursorImage
			releaseCursor := func() {}
			if subscribeCursor != nil {
				cursorCh, releaseCursor = subscribeCursor()
			}
			var audioCh <-chan *AudioFrame
			releaseAudio := func() {}
			if subscribeAudio != nil {
				audioCh, releaseAudio = subscribeAudio()
			}
			eventDone = make(chan struct{})
			go func() {
				// Release both subscriptions and reuse one packet session for outgoing events.
				defer close(eventDone)
				defer releaseCursor()
				defer releaseAudio()
				session := stream_packet.NewSession(control, track.MaxControlMessageSize)

				// Select the next available cursor or audio event until both channels close.
				for cursorCh != nil || audioCh != nil {
					var ev *FrameEvent
					select {
					case <-eventCtx.Done():
						return
					case cur, ok := <-cursorCh:
						if !ok {
							cursorCh = nil
							continue
						}
						if cur == nil {
							continue
						}
						ev = &FrameEvent{State: &FrameEvent_Cursor{Cursor: cur}}
					case aud, ok := <-audioCh:
						if !ok {
							audioCh = nil
							continue
						}
						if aud == nil {
							continue
						}
						ev = &FrameEvent{State: &FrameEvent_Audio{Audio: aud}}
					}
					if ev.SizeVT() > track.MaxControlMessageSize {
						continue
					}
					if err := session.SendMsg(ev); err != nil {
						return
					}
				}
			}()
		}
		defer func() {
			// End a write to a viewer that reads no events, and join the writer.
			stopEvents()
			_ = control.Close()
			if eventDone != nil {
				<-eventDone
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
