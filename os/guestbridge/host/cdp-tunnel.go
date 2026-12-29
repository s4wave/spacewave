package host

import (
	"context"
	"io"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/os/guestbridge"
)

// CDPStream is the bidirectional StarPC client stream wrapped by CDPTunnel.
// Both GuestUIInspectionService.TunnelCDP and SandboxResourceService.TunnelCDP
// client streams satisfy it.
type CDPStream interface {
	// Context returns the stream lifetime context.
	Context() context.Context
	// Send transmits one CDPFrame toward the guest target.
	Send(*guestbridge.CDPFrame) error
	// Recv receives the next CDPFrame from the guest target.
	Recv() (*guestbridge.CDPFrame, error)
	// CloseSend closes the send half of the stream.
	CloseSend() error
}

// CDPTunnel wraps one bidirectional TunnelCDP StarPC stream.
type CDPTunnel struct {
	// stream is the underlying bidirectional TunnelCDP stream.
	stream CDPStream
	// sendMtx serializes Send and Close frame writes.
	sendMtx sync.Mutex
	// closeOnce ensures Close sends CLOSE at most once.
	closeOnce sync.Once
}

// OpenCDPTunnel performs the OPEN/READY handshake on an opened TunnelCDP stream
// after validating targetURL and returns a bounded CDPTunnel.
func OpenCDPTunnel(stream CDPStream, targetURL string) (*CDPTunnel, error) {
	// Validate the target URL and send the OPEN handshake.
	if stream == nil {
		return nil, errors.New("guestbridge: cdp tunnel stream is required")
	}
	parsed, err := guestbridge.ValidateCDPTargetURL(targetURL)
	if err != nil {
		_ = stream.CloseSend()
		return nil, err
	}
	if err := stream.Send(&guestbridge.CDPFrame{
		Kind:      guestbridge.CDPFrameKind_CDP_FRAME_KIND_OPEN,
		TargetUrl: parsed.String(),
	}); err != nil {
		_ = stream.CloseSend()
		return nil, errors.Wrap(err, "guestbridge: send cdp open frame")
	}

	// Wait for the READY confirmation frame before exposing the tunnel.
	first, err := stream.Recv()
	if err != nil {
		_ = stream.CloseSend()
		return nil, errors.Wrap(err, "guestbridge: wait for cdp tunnel ready")
	}
	if first.GetKind() == guestbridge.CDPFrameKind_CDP_FRAME_KIND_ERROR {
		_ = stream.CloseSend()
		return nil, errors.New(first.GetErrorMessage())
	}
	if first.GetKind() != guestbridge.CDPFrameKind_CDP_FRAME_KIND_READY {
		_ = stream.CloseSend()
		return nil, errors.Errorf("guestbridge: unexpected initial cdp frame %s", first.GetKind().String())
	}
	return &CDPTunnel{stream: stream}, nil
}

// Send writes one bounded raw JSON or binary CDP message to the guest target.
func (t *CDPTunnel) Send(payload []byte, isBinary bool) error {
	if err := guestbridge.ValidateCDPFramePayload(payload); err != nil {
		return err
	}
	t.sendMtx.Lock()
	defer t.sendMtx.Unlock()
	return t.stream.Send(&guestbridge.CDPFrame{
		Kind:     guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA,
		Payload:  payload,
		IsBinary: isBinary,
	})
}

// Recv reads the next bounded raw JSON or binary CDP message from the guest
// target, returning io.EOF when the tunnel closes cleanly.
func (t *CDPTunnel) Recv() ([]byte, bool, error) {
	// Read frames until a DATA, CLOSE, or ERROR frame arrives.
	for {
		frame, err := t.stream.Recv()
		if err != nil {
			return nil, false, err
		}
		switch frame.GetKind() {
		case guestbridge.CDPFrameKind_CDP_FRAME_KIND_DATA:
			payload := frame.GetPayload()
			if err := guestbridge.ValidateCDPFramePayload(payload); err != nil {
				return nil, false, err
			}
			return payload, frame.GetIsBinary(), nil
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
