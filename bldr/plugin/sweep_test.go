package bldr_plugin

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
)

type stubForwardingClient struct {
	outgoing *stubOutgoingStream
}

func (c *stubForwardingClient) ExecCall(context.Context, string, string, srpc.Message, srpc.Message) error {
	return nil
}

func (c *stubForwardingClient) NewStream(context.Context, string, string, srpc.Message) (srpc.Stream, error) {
	return c.outgoing, nil
}

type stubOutgoingStream struct {
	ctx       context.Context
	closeOnce sync.Once
	closedCh  chan struct{}
	recvReady chan struct{}
}

func (s *stubOutgoingStream) Context() context.Context { return s.ctx }

func (s *stubOutgoingStream) MsgSend(srpc.Message) error { return nil }

func (s *stubOutgoingStream) MsgRecv(srpc.Message) error {
	select {
	case <-s.closedCh:
		return io.EOF
	case <-s.recvReady:
		return nil
	}
}

func (s *stubOutgoingStream) CloseSend() error { return nil }

func (s *stubOutgoingStream) Close() error {
	s.closeOnce.Do(func() { close(s.closedCh) })
	return nil
}

type stubIncomingStream struct {
	ctx           context.Context
	recvErr       error
	returned      *atomic.Bool
	sendAfterRet  *atomic.Bool
	sendOnce      sync.Once
	sendEnteredCh chan struct{}
	sendReleaseCh chan struct{}
}

func (s *stubIncomingStream) Context() context.Context { return s.ctx }

func (s *stubIncomingStream) MsgSend(srpc.Message) error {
	if s.returned.Load() {
		s.sendAfterRet.Store(true)
	}
	s.sendOnce.Do(func() { close(s.sendEnteredCh) })
	<-s.sendReleaseCh
	if s.returned.Load() {
		s.sendAfterRet.Store(true)
	}
	return nil
}

func (s *stubIncomingStream) MsgRecv(srpc.Message) error {
	<-s.sendEnteredCh
	return s.recvErr
}

func (s *stubIncomingStream) CloseSend() error { return nil }
func (s *stubIncomingStream) Close() error     { return nil }

// TestClientForwardingInvokerJoinsServerRelayOnClientError verifies
// InvokeMethod waits for writeServerToClient to exit before returning when the
// client stream fails, preventing a concurrent MsgSend race with stream finish.
func TestClientForwardingInvokerJoinsServerRelayOnClientError(t *testing.T) {
	ctx := t.Context()
	outgoing := &stubOutgoingStream{
		ctx:       ctx,
		closedCh:  make(chan struct{}),
		recvReady: make(chan struct{}),
	}
	close(outgoing.recvReady)

	var returned atomic.Bool
	var sendAfterRet atomic.Bool
	sendEntered := make(chan struct{})
	sendRelease := make(chan struct{})
	incoming := &stubIncomingStream{
		ctx:           ctx,
		recvErr:       errors.New("client read failed"),
		returned:      &returned,
		sendAfterRet:  &sendAfterRet,
		sendEnteredCh: sendEntered,
		sendReleaseCh: sendRelease,
	}

	invoker := newClientForwardingInvoker(&stubForwardingClient{outgoing: outgoing}, "")
	done := make(chan error, 1)
	go func() {
		_, err := invoker.InvokeMethod("svc", "m", incoming)
		returned.Store(true)
		done <- err
	}()

	// Wait for the server-to-client relay to enter MsgSend. InvokeMethod must
	// not return before MsgSend exits, even though MsgRecv already failed.
	<-sendEntered
	select {
	case err := <-done:
		close(sendRelease)
		t.Fatalf("InvokeMethod returned (%v) while writeServerToClient was still in MsgSend", err)
	case <-time.After(30 * time.Millisecond):
	}
	close(sendRelease)

	err := <-done
	if err == nil {
		t.Fatal("expected client read error")
	}
	if sendAfterRet.Load() {
		t.Fatal("InvokeMethod returned while writeServerToClient was still in MsgSend")
	}
}
