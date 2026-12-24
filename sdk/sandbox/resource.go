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
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/stream"
	stream_packet "github.com/s4wave/spacewave/net/stream/packet"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_terminal "github.com/s4wave/spacewave/sdk/terminal"
)

// SandboxResource exposes on-demand interactive attachments and supervised
// commands for one spacewave/sandbox World object.
type SandboxResource struct {
	// b resolves the local viewer Session's Bifrost transport bus.
	b bus.Bus
	// ws is the viewer's granted WorldState.
	ws world.WorldState
	// sessionPeer is the viewer's local Session peer ID.
	sessionPeer peer.ID
	// spaceID is the Space shared object ID owning the sandbox, or empty
	// outside a Space.
	spaceID string
	// objectKey identifies this spacewave/sandbox World object.
	objectKey string
	// mux serves SandboxResourceService RPCs for this resource.
	mux srpc.Mux
}

// NewSandboxResource constructs the SandboxResource for objectKey in the Space
// spaceID. An empty spaceID serves terminals but refuses commands and guest
// calls. Its mux also serves the guest's own services, so a typed GuestBridge
// client made from the resource's client reaches the guest on whichever Device
// hosts it.
func NewSandboxResource(b bus.Bus, ws world.WorldState, sessionPeer peer.ID, spaceID, objectKey string) *SandboxResource {
	r := &SandboxResource{
		b:           b,
		ws:          ws,
		sessionPeer: sessionPeer,
		spaceID:     spaceID,
		objectKey:   objectKey,
	}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		if err := SRPCRegisterSandboxResourceService(mux, r); err != nil {
			return err
		}
		return r.registerGuestServices(mux)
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
	// Borrow the route to the Device running the sandbox now.
	ctx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	route, releaseRoute, err := r.borrowHostRoute(ctx, cancel)
	if err != nil {
		return err
	}
	defer releaseRoute()

	// Open the sandbox terminal stream to the hosting Device and bind close to ctx.
	ms, releaseLink, err := link.OpenStreamWithPeerEx(
		ctx,
		route.bus,
		TerminalProtocolID(r.objectKey),
		route.localPeer,
		route.devicePeer,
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

// hostRoute addresses the Device hosting the sandbox.
type hostRoute struct {
	// bus is the viewer's Session transport bus.
	bus bus.Bus
	// localPeer is the viewer's peer on that transport.
	localPeer peer.ID
	// devicePeer is the hosting Device's peer.
	devicePeer peer.ID
}

// borrowHostRoute resolves the hosting Device from the sandbox's current World
// state and borrows the viewer's Session transport until release. It calls
// invalidated when that transport stops.
func (r *SandboxResource) borrowHostRoute(ctx context.Context, invalidated func()) (*hostRoute, func(), error) {
	// Resolve the hosting Device peer.
	devicePeer, err := r.resolveHostingDevicePeer(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Borrow the viewer's Session transport bus for the local peer.
	st, release, err := transport.ResolveSessionTransport(ctx, r.b, r.sessionPeer, invalidated)
	if err != nil {
		return nil, nil, err
	}
	if st == nil {
		release()
		return nil, nil, errors.New("viewer session transport is unavailable")
	}
	sessionBus := st.GetChildBus()
	if sessionBus == nil {
		release()
		return nil, nil, errors.New("viewer session transport stopped")
	}
	return &hostRoute{bus: sessionBus, localPeer: st.GetPeerID(), devicePeer: devicePeer}, release, nil
}

// openHostClient borrows an RPC client of one of the hosting Device's relays for
// this sandbox until release. protocolID names the relay for a Space and object
// key. Each call on the client opens one Bifrost stream. A call to a Device that
// is unreachable, or that just stopped the sandbox, waits until its context ends.
// It calls invalidated when the viewer's Session transport stops.
func (r *SandboxResource) openHostClient(
	ctx context.Context,
	protocolID func(spaceID, objectKey string) protocol.ID,
	invalidated func(),
) (srpc.Client, func(), error) {
	// Refuse outside a Space, whose writers the Device admits.
	if r.spaceID == "" {
		return nil, nil, errors.New("sandbox calls require a Space")
	}

	// Address the Device that runs the sandbox now.
	route, release, err := r.borrowHostRoute(ctx, invalidated)
	if err != nil {
		return nil, nil, err
	}
	return srpc.NewClient(stream_srpc.NewOpenStreamFunc(
		route.bus,
		protocolID(r.spaceID, r.objectKey),
		route.localPeer,
		route.devicePeer,
		0,
	)), release, nil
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
