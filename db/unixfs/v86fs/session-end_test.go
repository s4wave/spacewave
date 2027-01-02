package unixfs_v86fs

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

// busyStream is a guest that always has another request and reads no replies.
type busyStream struct {
	SRPCV86FsService_RelayV86FsStream
	// ctx is the stream context, which outlives the session.
	ctx context.Context
}

// errGuestGone is the failure to send to the guest.
var errGuestGone = errors.New("guest gone")

// Context returns the stream context.
func (s *busyStream) Context() context.Context { return s.ctx }

// Recv returns another request.
func (s *busyStream) Recv() (*V86FsMessage, error) {
	return &V86FsMessage{Body: &V86FsMessage_StatfsRequest{StatfsRequest: &V86FsStatfsRequest{}}}, nil
}

// Send fails.
func (s *busyStream) Send(*V86FsMessage) error { return errGuestGone }

// TestSessionEndStopsReceiving checks that a session that ends on a failed send
// leaves no goroutine behind holding a received message. The bubble fails the
// test when one stays blocked.
func TestSessionEndStopsReceiving(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		sess := &session{server: NewServer(nil, nil), strm: &busyStream{ctx: context.Background()}}
		if err := sess.run(); !errors.Is(err, errGuestGone) {
			t.Fatalf("run = %v, want the send failure", err)
		}
	})
}
