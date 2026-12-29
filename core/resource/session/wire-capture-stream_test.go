package resource_session_test

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
)

// wireMessage is a protobuf response that can marshal and clone itself.
type wireMessage[T any] interface {
	// MarshalVT encodes the message to deterministic protobuf wire bytes.
	MarshalVT() ([]byte, error)
	// SizeVT reports the expected encoded byte length.
	SizeVT() int
	// CloneVT returns an independent copy of the message.
	CloneVT() T
}

// wireFrame records one message delivered over a watched stream.
type wireFrame[T any] struct {
	// msg is the cloned protobuf response.
	msg T
	// wireBytes is the exact MarshalVT byte length.
	wireBytes int
}

// wireCaptureStream captures every response sent by a server-streaming RPC
// along with its exact protobuf wire byte size.
type wireCaptureStream[T wireMessage[T]] struct {
	// Stream satisfies unused srpc.Stream methods.
	srpc.Stream
	// ctx bounds the server stream lifetime.
	ctx context.Context
	// frames receives every sent message in delivery order.
	frames chan wireFrame[T]
}

// newWireCaptureStream constructs a buffered capture stream for ctx.
func newWireCaptureStream[T wireMessage[T]](ctx context.Context) *wireCaptureStream[T] {
	return &wireCaptureStream[T]{
		ctx:    ctx,
		frames: make(chan wireFrame[T], 512),
	}
}

// Context returns the stream context.
func (s *wireCaptureStream[T]) Context() context.Context {
	return s.ctx
}

// Send encodes msg to protobuf wire bytes and queues the captured frame.
func (s *wireCaptureStream[T]) Send(msg T) error {
	// Marshal the message to record its exact protobuf wire length.
	raw, err := msg.MarshalVT()
	if err != nil {
		return err
	}

	// Queue the frame unless the stream context has ended.
	select {
	case s.frames <- wireFrame[T]{msg: msg.CloneVT(), wireBytes: len(raw)}:
		return nil
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// SendAndClose forwards the final frame to Send.
func (s *wireCaptureStream[T]) SendAndClose(msg T) error {
	return s.Send(msg)
}

// MsgRecv is a no-op for server-streaming capture tests.
func (s *wireCaptureStream[T]) MsgRecv(srpc.Message) error {
	return nil
}

// MsgSend is a no-op for server-streaming capture tests.
func (s *wireCaptureStream[T]) MsgSend(srpc.Message) error {
	return nil
}

// CloseSend is a no-op for server-streaming capture tests.
func (s *wireCaptureStream[T]) CloseSend() error {
	return nil
}

// Close is a no-op for server-streaming capture tests.
func (s *wireCaptureStream[T]) Close() error {
	return nil
}
