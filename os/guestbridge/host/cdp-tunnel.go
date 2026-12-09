package host

import (
	"io"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// CDPTunnel wraps one bidirectional TunnelCDP starpc stream over the persistent
// GuestBridge MuxedConn.
type CDPTunnel struct {
	// stream is the underlying bidirectional TunnelCDP stream.
	stream guestbridge.SRPCGuestUIInspectionService_TunnelCDPClient
	// sendMtx serializes Send and Close frame writes.
	sendMtx sync.Mutex
	// closeOnce ensures Close sends CLOSE at most once.
	closeOnce sync.Once
}

// newCDPTunnel constructs a CDPTunnel around an opened TunnelCDP stream.
func newCDPTunnel(stream guestbridge.SRPCGuestUIInspectionService_TunnelCDPClient) *CDPTunnel {
	return &CDPTunnel{stream: stream}
}

// Send writes one raw JSON or binary CDP message to the guest target.
func (t *CDPTunnel) Send(payload []byte, isBinary bool) error {
	t.sendMtx.Lock()
	defer t.sendMtx.Unlock()
	return t.stream.Send(&guestbridge.CDPFrame{
		Kind:     guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA,
		Payload:  payload,
		IsBinary: isBinary,
	})
}

// Recv reads the next raw JSON or binary CDP message from the guest target,
// returning io.EOF when the tunnel closes cleanly.
func (t *CDPTunnel) Recv() ([]byte, bool, error) {
	// Read frames until a DATA, CLOSE, or ERROR frame arrives.
	for {
		frame, err := t.stream.Recv()
		if err != nil {
			return nil, false, err
		}
		switch frame.GetKind() {
		case guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA:
			return frame.GetPayload(), frame.GetIsBinary(), nil
		case guestbridge.CDPFrameKind_CDP_FRAME_KIND_CLOSE:
			return nil, false, io.EOF
		case guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR:
			return nil, false, errors.New(frame.GetErrorMessage())
		}
	}
}

// Close requests a clean CDP tunnel shutdown and closes the send half.
func (t *CDPTunnel) Close() error {
	var err error
	t.closeOnce.Do(func() {
		t.sendMtx.Lock()
		_ = t.stream.Send(&guestbridge.CDPFrame{
			Kind: guestbridge.CDPFrameKind_CDP_FRAME_KIND_CLOSE,
		})
		err = t.stream.CloseSend()
		t.sendMtx.Unlock()
	})
	return err
}
