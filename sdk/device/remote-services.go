package s4wave_device

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
	resource_server "github.com/s4wave/spacewave/resource/server"
)

// Endpoint is where a Device serves the calls of one capability. The zero value
// reaches nothing.
type Endpoint struct {
	// PeerID is the Device's Session peer.
	PeerID peer.ID
	// ProtocolID is the protocol the capability publishes.
	ProtocolID protocol.ID
}

// NewEndpoint returns the endpoint of a capability of device.
func NewEndpoint(device *Device, capability *DeviceCapability) (Endpoint, error) {
	// Require both halves of the address.
	peerID, err := peer.IDB58Decode(strings.TrimSpace(device.GetPeerId()))
	if err != nil {
		return Endpoint{}, errors.Wrap(err, "decode Device peer ID")
	}
	protocolID := protocol.ID(capability.GetLink().GetProtocolId())
	if err := protocolID.Validate(); err != nil {
		return Endpoint{}, errors.Wrap(err, "capability protocol")
	}
	return Endpoint{PeerID: peerID, ProtocolID: protocolID}, nil
}

// Call calls fn with a client of the endpoint's services, reached through the
// running Session transport of sessionPeer. The client works until fn returns.
// The context passed to fn also ends when the Session transport stops.
func (e Endpoint) Call(ctx context.Context, b bus.Bus, sessionPeer peer.ID, fn func(ctx context.Context, client srpc.Client) error) error {
	// Borrow the viewer's Session transport for the call.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	st, release, err := transport.ResolveSessionTransport(ctx, b, sessionPeer, cancel)
	if err != nil {
		return err
	}
	defer release()
	if st == nil || st.GetChildBus() == nil {
		return errors.New("the viewer's Session transport stopped")
	}
	return fn(ctx, srpc.NewClient(stream_srpc.NewOpenStreamFunc(st.GetChildBus(), e.ProtocolID, st.GetPeerID(), e.PeerID, 0)))
}

// openRemoteServices borrows the viewer's SessionTransport and registers a
// child resource that forwards calls of the listed services, and no others, to
// endpoint.
func (r *DeviceResource) openRemoteServices(
	ctx context.Context,
	owner resource_server.ResourceClientContext,
	endpoint Endpoint,
	services []string,
) (_ uint32, rerr error) {
	// Require a viewer Session transport.
	if r.bus == nil || r.sessionPeerID == "" {
		return 0, errors.New("reaching the Device requires a granting Session transport")
	}

	// Tie child resource lifetime to the owner context and release on any open error.
	liveCtx, cancel := context.WithCancel(owner.Context())
	stopOpen := context.AfterFunc(ctx, cancel)
	defer stopOpen()
	var cleanupMtx sync.Mutex
	var resourceID uint32
	cleanup := []func(){cancel}
	release := func() {
		// Take ownership of registered cleanups once and run them in reverse order.
		cleanupMtx.Lock()
		fns := cleanup
		cleanup = nil
		cleanupMtx.Unlock()
		for _, fn := range slices.Backward(fns) {
			fn()
		}
	}
	defer func() {
		if rerr != nil {
			release()
		}
	}()

	// Borrow the viewer's running SessionTransport; release the child resource if it stops.
	onInvalidated := func() {
		// Cancel active RPCs and detach the child resource if already registered.
		cancel()
		cleanupMtx.Lock()
		id := resourceID
		cleanupMtx.Unlock()
		if id != 0 {
			owner.ReleaseResource(id)
		}
	}
	st, releaseSession, err := transport.ResolveSessionTransport(liveCtx, r.bus, r.sessionPeerID, onInvalidated)
	if err != nil {
		return 0, err
	}
	cleanupMtx.Lock()
	cleanup = append(cleanup, releaseSession)
	cleanupMtx.Unlock()
	if st == nil || st.GetChildBus() == nil {
		return 0, errors.New("the viewer's Session transport stopped")
	}
	if !stopOpen() {
		return 0, context.Canceled
	}

	// Build a per-RPC Bifrost StarPC client limited to the listed services.
	openStream := stream_srpc.NewOpenStreamFunc(
		st.GetChildBus(),
		endpoint.ProtocolID,
		st.GetPeerID(),
		endpoint.PeerID,
		0,
	)
	invoker := &serviceProxy{
		liveCtx:  liveCtx,
		target:   srpc.NewClientInvoker(srpc.NewClient(openStream)),
		services: services,
	}

	// Register the child resource and guard against concurrent transport invalidation.
	id, err := owner.AddResourceValue(invoker, invoker, release)
	if err != nil {
		return 0, err
	}
	cleanupMtx.Lock()
	resourceID = id
	cleanupMtx.Unlock()
	if liveCtx.Err() != nil {
		owner.ReleaseResource(id)
		return 0, errors.New("the viewer's Session transport stopped")
	}
	return id, nil
}

// serviceProxy forwards calls of a fixed set of services to a Device and ties
// each call to liveCtx.
type serviceProxy struct {
	// liveCtx cancels all forwarded calls when the resource or Session ends.
	liveCtx context.Context
	// target is the remote StarPC client invoker.
	target srpc.Invoker
	// services contains the StarPC service IDs that may be called.
	services []string
}

// InvokeMethod refuses a service outside the set and forwards the call.
func (p *serviceProxy) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Refuse other services before opening a stream.
	if !slices.Contains(p.services, serviceID) {
		return true, errors.Errorf("device service proxy: service %q is not allowed", serviceID)
	}
	if err := p.liveCtx.Err(); err != nil {
		return true, errors.Wrap(err, "device service proxy closed")
	}

	// Bind call context to both the incoming stream and the child resource lifetime.
	callCtx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	stopLive := context.AfterFunc(p.liveCtx, cancel)
	defer stopLive()
	return p.target.InvokeMethod(serviceID, methodID, &liveStream{
		Stream: strm,
		ctx:    callCtx,
	})
}

// liveStream overrides Context on an srpc.Stream so resource teardown cancels
// forwarded unary and streaming calls immediately.
type liveStream struct {
	srpc.Stream
	// ctx is canceled when either the caller stream or parent resource ends.
	ctx context.Context
}

// Context returns the bound cancellation context.
func (s *liveStream) Context() context.Context {
	return s.ctx
}

// _ is a type assertion.
var (
	_ srpc.Invoker = (*serviceProxy)(nil)
	_ srpc.Stream  = (*liveStream)(nil)
)
