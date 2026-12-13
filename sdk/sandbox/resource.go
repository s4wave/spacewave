package s4wave_sandbox

import (
	"context"
	"io"
	"sync/atomic"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/stream"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// SandboxResource exposes on-demand interactive attachments for one
// spacewave/sandbox World object.
type SandboxResource struct {
	// b resolves the local viewer Session's Bifrost transport bus.
	b bus.Bus
	// ws is the viewer's granted WorldState.
	ws world.WorldState
	// sessionPeer is the viewer's local Session peer ID.
	sessionPeer peer.ID
	// objectKey identifies this spacewave/sandbox World object.
	objectKey string
	// mux serves SandboxResourceService RPCs for this resource.
	mux srpc.Mux
}

// NewSandboxResource constructs the SandboxResource for objectKey.
func NewSandboxResource(b bus.Bus, ws world.WorldState, sessionPeer peer.ID, objectKey string) *SandboxResource {
	r := &SandboxResource{
		b:           b,
		ws:          ws,
		sessionPeer: sessionPeer,
		objectKey:   objectKey,
	}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		return SRPCRegisterSandboxResourceService(mux, r)
	})
	return r
}

// GetMux returns the starpc mux serving this sandbox resource.
func (r *SandboxResource) GetMux() srpc.Mux {
	return r.mux
}

// ConnectTerminal opens an on-demand interactive PTY stream to the Device
// currently hosting this running sandbox and relays TerminalFrame packets.
func (r *SandboxResource) ConnectTerminal(strm SRPCSandboxResourceService_ConnectTerminalStream) error {
	// Resolve the hosting Device peer from the sandbox's current World state.
	ctx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	devicePeer, err := r.resolveHostingDevicePeer(ctx)
	if err != nil {
		return err
	}

	// Borrow the viewer's Session transport bus for the local peer.
	st, releaseSession, err := transport.ResolveSessionTransport(ctx, r.b, r.sessionPeer, cancel)
	if err != nil {
		return err
	}
	defer releaseSession()
	if st == nil {
		return errors.New("viewer session transport is unavailable")
	}
	sessionBus := st.GetChildBus()
	if sessionBus == nil {
		return errors.New("viewer session transport stopped")
	}

	// Open the sandbox terminal stream to the hosting Device and bind close to ctx.
	ms, releaseLink, err := link.OpenStreamWithPeerEx(
		ctx,
		sessionBus,
		TerminalProtocolID(r.objectKey),
		st.GetPeerID(),
		devicePeer,
		0,
		stream.OpenOpts{},
	)
	if err != nil {
		return errors.Wrap(err, "open sandbox terminal stream")
	}
	defer releaseLink()
	remote := ms.GetStream()
	stopClose := context.AfterFunc(ctx, func() {
		_ = remote.Close()
	})
	defer func() {
		if stopClose() {
			_ = remote.Close()
		}
	}()

	// Relay TerminalFrame packets bidirectionally until either side ends.
	frameSession := stream_packet.NewSession(remote, MaxTerminalFrameSize)
	if err := frameSession.SendMsg(&s4wave_terminal.TerminalFrame{
		Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
	}); err != nil {
		return errors.Wrap(err, "send sandbox terminal open")
	}

	// Pump client and remote TerminalFrame packets concurrently.
	var clientClosed atomic.Bool
	errCh := make(chan error, 2)
	go func() {
		errCh <- forwardSandboxClientFrames(ctx, strm, frameSession, &clientClosed)
	}()
	go func() {
		errCh <- forwardSandboxRemoteFrames(strm, frameSession, &clientClosed)
	}()

	// Stop the peer pump once either side ends and report non-EOF errors.
	firstErr := <-errCh
	cancel()
	if errors.Is(firstErr, io.EOF) || clientClosed.Load() {
		return nil
	}
	return firstErr
}

// resolveHostingDevicePeer looks up the Device peer currently hosting this
// running sandbox.
func (r *SandboxResource) resolveHostingDevicePeer(ctx context.Context) (peer.ID, error) {
	// Read the current Sandbox state and ensure it is running on a Device.
	sb, err := world.LookupObjectBody[Sandbox](ctx, r.ws, r.objectKey)
	if err != nil {
		return "", err
	}
	if sb.GetObservedState() != SandboxLifecycleState_SANDBOX_LIFECYCLE_STATE_RUNNING {
		return "", errors.New("sandbox is not running")
	}
	deviceKey := sb.GetDeviceKey()
	if deviceKey == "" {
		return "", errors.New("sandbox has no hosting Device")
	}

	// Read the hosting Device object and parse its Bifrost peer ID.
	dev, err := world.LookupObjectBody[s4wave_device.Device](ctx, r.ws, deviceKey)
	if err != nil {
		return "", errors.Wrap(err, "read hosting Device")
	}
	peerID, err := peer.IDB58Decode(dev.GetPeerId())
	if err != nil {
		return "", errors.Wrap(err, "parse hosting Device peer ID")
	}
	return peerID, nil
}

// forwardSandboxClientFrames forwards viewer input, resize, and close frames
// onto the Bifrost stream.
func forwardSandboxClientFrames(
	ctx context.Context,
	strm SRPCSandboxResourceService_ConnectTerminalStream,
	frameSession *stream_packet.Session,
	clientClosed *atomic.Bool,
) error {
	for {
		frame, err := strm.Recv()
		if err != nil {
			_ = frameSession.SendMsg(&s4wave_terminal.TerminalFrame{
				Kind: s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE,
			})
			return err
		}
		if frame == nil {
			continue
		}
		switch frame.GetKind() {
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_OPEN,
			s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_INPUT,
			s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_RESIZE,
			s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE:
			if frame.GetKind() == s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE {
				clientClosed.Store(true)
			}
			if err := frameSession.SendMsg(frame); err != nil {
				return err
			}
			if frame.GetKind() == s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_CLOSE {
				return nil
			}
		default:
			return errors.Errorf("unsupported sandbox terminal frame kind %s", frame.GetKind().String())
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
}

// forwardSandboxRemoteFrames forwards remote PTY output, ready, exit, and error
// frames to the viewer RPC stream.
func forwardSandboxRemoteFrames(
	strm SRPCSandboxResourceService_ConnectTerminalStream,
	frameSession *stream_packet.Session,
	clientClosed *atomic.Bool,
) error {
	for {
		frame := &s4wave_terminal.TerminalFrame{}
		if err := frameSession.RecvMsg(frame); err != nil {
			if clientClosed.Load() {
				return nil
			}
			return err
		}
		if err := strm.Send(frame); err != nil {
			return err
		}
		switch frame.GetKind() {
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_ERROR:
			if msg := frame.GetError(); msg != "" {
				return errors.New(msg)
			}
			return errors.New("sandbox terminal failed")
		case s4wave_terminal.TerminalFrameKind_TERMINAL_FRAME_KIND_EXIT:
			return nil
		}
	}
}

// _ is a type assertion.
var _ SRPCSandboxResourceServiceServer = (*SandboxResource)(nil)
