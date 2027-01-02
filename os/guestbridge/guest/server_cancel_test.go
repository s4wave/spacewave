//go:build !windows

package guest

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// execStream records Exec events for a test.
type execStream struct {
	srpc.Stream
	ctx    context.Context
	events chan *guestbridge.ExecEvent
}

// Context returns the stream context.
func (s *execStream) Context() context.Context { return s.ctx }

// Send records one event.
func (s *execStream) Send(ev *guestbridge.ExecEvent) error {
	s.events <- ev
	return nil
}

// SendAndClose records the last event.
func (s *execStream) SendAndClose(ev *guestbridge.ExecEvent) error { return s.Send(ev) }

// TestExecReturnsWhenCanceledWithBackgroundChild requires cancellation to end
// Exec while a background child still holds the output pipe.
func TestExecReturnsWhenCanceledWithBackgroundChild(t *testing.T) {
	// Start a command whose child outlives it and wait for its first output.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	strm := &execStream{ctx: ctx, events: make(chan *guestbridge.ExecEvent, 8)}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = NewServer(nil, nil).Exec(&guestbridge.ExecRequest{
			Argv: []string{"/bin/sh", "-c", "sleep 20 & echo started; wait"},
		}, strm)
	}()
	<-strm.events

	// Cancel the request and require the handler to return.
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Exec kept waiting for the background child after cancellation")
	}
}

// terminalStream carries terminal frames between a test and AttachTerminal.
type terminalStream struct {
	srpc.Stream
	ctx  context.Context
	recv chan *guestbridge.TerminalFrame
	sent chan *guestbridge.TerminalFrame
}

// Context returns the stream context.
func (s *terminalStream) Context() context.Context { return s.ctx }

// Send records one frame from the server.
func (s *terminalStream) Send(frame *guestbridge.TerminalFrame) error {
	s.sent <- frame
	return nil
}

// SendAndClose records the last frame from the server.
func (s *terminalStream) SendAndClose(frame *guestbridge.TerminalFrame) error { return s.Send(frame) }

// Recv returns the next frame the test queued.
func (s *terminalStream) Recv() (*guestbridge.TerminalFrame, error) {
	select {
	case frame := <-s.recv:
		return frame, nil
	case <-s.ctx.Done():
		return nil, s.ctx.Err()
	}
}

// RecvTo copies the next frame the test queued into out.
func (s *terminalStream) RecvTo(out *guestbridge.TerminalFrame) error {
	frame, err := s.Recv()
	if err != nil {
		return err
	}
	data, err := frame.MarshalVT()
	if err != nil {
		return err
	}
	return out.UnmarshalVT(data)
}

// TestAttachTerminalCloseEndsShell requires CLOSE to end a shell that ignores
// SIGTERM, and a command that ignores a hangup as well.
func TestAttachTerminalCloseEndsShell(t *testing.T) {
	for _, tc := range []struct {
		name    string
		command []string
	}{
		{name: "interactive shell", command: []string{"/bin/sh", "-c", "echo up; exec /bin/sh -i"}},
		{name: "ignores hangup", command: []string{"/bin/sh", "-c", "trap '' HUP TERM; echo up; while :; do sleep 1; done"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Open the terminal and answer once its shell has started.
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			strm := &terminalStream{
				ctx:  ctx,
				recv: make(chan *guestbridge.TerminalFrame, 2),
				sent: make(chan *guestbridge.TerminalFrame, 64),
			}
			strm.recv <- &guestbridge.TerminalFrame{
				Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
				Open: &guestbridge.TerminalOpen{Command: tc.command},
			}
			done := make(chan error, 1)
			go func() { done <- NewServer(nil, nil).AttachTerminal(strm) }()
			for frame := range strm.sent {
				if bytes.Contains(frame.GetData(), []byte("up")) {
					break
				}
			}

			// Let the interactive shell set its signal handlers, then close.
			time.Sleep(300 * time.Millisecond)
			strm.recv <- &guestbridge.TerminalFrame{Kind: guestbridge.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE}
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the shell kept running after CLOSE")
			}
		})
	}
}
