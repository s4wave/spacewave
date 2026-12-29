package rwc

import (
	"context"
	"os"

	"github.com/s4wave/spacewave/net/util/deadline"
)

// readPacket waits for a packet until the read deadline's context ends, under
// the deadline as it stands while the read waits. An ended context fails the
// read even when a packet is queued.
func readPacket(rd *deadline.Deadline, packets <-chan *[]byte) (*[]byte, bool, error) {
	ctx := rd.Context()
	if ctx.Err() == nil {
		select {
		case <-ctx.Done():
		case packet, ok := <-packets:
			return packet, ok, nil
		}
	}
	return nil, false, contextError(ctx)
}

// contextError returns os.ErrDeadlineExceeded when the deadline ended ctx,
// and ctx.Err() when the connection context did.
func contextError(ctx context.Context) error {
	if context.Cause(ctx) == os.ErrDeadlineExceeded {
		return os.ErrDeadlineExceeded
	}
	return ctx.Err()
}
