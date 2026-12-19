package s4wave_device

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
)

// AccessOSServices opens a child resource whose invoker forwards strictly the
// three whitelisted OS StarPC services to this Device over the viewer's
// authenticated Session transport. It fails closed without local fallback when
// the Device is unselectable, revoked, lacks a ready os-host capability for
// the Space, or the Session transport is unavailable.
func (r *DeviceResource) AccessOSServices(
	ctx context.Context,
	req *AccessOSServicesRequest,
) (*AccessOSServicesResponse, error) {
	// Resolve the caller resource context and Space ID binding.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}
	spaceID, err := r.resolveOSServicesSpaceID(req.GetExpectedSpaceId())
	if err != nil {
		return nil, err
	}

	// Read the current Device state in a short read-only snapshot.
	state, err := r.readDeviceSnapshot(ctx)
	if err != nil {
		return nil, err
	}
	if !state.IsSelectable() {
		return nil, errors.New("device is not selectable")
	}
	if state.GetRevokedAt().SizeVT() != 0 {
		return nil, errors.New("device is revoked")
	}

	// Require a ready, selectable os-host capability targeting spaceID.
	capability := state.FindSelectableOSHost(spaceID)
	if capability == nil {
		return nil, errors.Errorf("device has no ready os-host capability for space %q", spaceID)
	}
	protocolID, err := OSServicesProtocolID(spaceID)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(capability.GetLink().GetProtocolId()) != string(protocolID) {
		return nil, errors.Errorf("os-host capability protocol does not match space %q", spaceID)
	}

	// Open the Space-scoped OS services proxy resource over the viewer's Session transport.
	resourceID, remotePeer, err := r.openRemoteOSServices(ctx, resourceCtx, state, protocolID)
	if err != nil {
		return nil, err
	}
	return &AccessOSServicesResponse{
		ResourceId:   resourceID,
		CapabilityId: capability.GetId(),
		PeerId:       remotePeer.String(),
		SpaceId:      spaceID,
		ProtocolId:   string(protocolID),
		Services:     AllowedOSServiceIDs(),
		OsHost:       capability.GetOsHost().CloneVT(),
	}, nil
}

// resolveOSServicesSpaceID validates the Space ID bound to this DeviceResource
// against an optional caller-supplied expectedSpaceID.
func (r *DeviceResource) resolveOSServicesSpaceID(expectedSpaceID string) (string, error) {
	// Enforce exact agreement when both mount Space ID and request Space ID are set.
	want := strings.TrimSpace(expectedSpaceID)
	bound := strings.TrimSpace(r.spaceID)
	if bound != "" && want != "" && bound != want {
		return "", errors.Errorf("expected_space_id %q does not match mounted Space %q", want, bound)
	}
	spaceID := bound
	if spaceID == "" {
		spaceID = want
	}
	if spaceID == "" {
		return "", errors.New("expected_space_id is required when Device resource has no bound Space ID")
	}
	if _, err := OSServicesProtocolID(spaceID); err != nil {
		return "", err
	}
	return spaceID, nil
}

// readDeviceSnapshot loads the Device block at r.objKey and releases the World
// object handle before returning.
func (r *DeviceResource) readDeviceSnapshot(ctx context.Context) (*Device, error) {
	// Acquire a read-only WorldState view for the Device lookup.
	stateWS, err := r.readOnlyWorldState()
	if err != nil {
		return nil, err
	}
	objState, found, err := stateWS.GetObject(ctx, r.objKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, err
	}
	if !found || objState == nil {
		return nil, world.ErrObjectNotFound
	}
	return readDeviceObject(ctx, objState)
}

// openRemoteOSServices borrows the viewer's SessionTransport and registers a
// strictly whitelisted OS services child resource targeting device.
func (r *DeviceResource) openRemoteOSServices(
	ctx context.Context,
	owner resource_server.ResourceClientContext,
	device *Device,
	protocolID protocol.ID,
) (_ uint32, _ peer.ID, rerr error) {
	// Decode the target Device peer ID and require a viewer Session transport.
	remotePeer, err := peer.IDB58Decode(strings.TrimSpace(device.GetPeerId()))
	if err != nil {
		return 0, "", errors.Wrap(err, "decode OS host Device peer ID")
	}
	if r.bus == nil || r.sessionPeerID == "" {
		return 0, "", errors.New("OS services access requires a granting Session transport")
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
		return 0, "", err
	}
	cleanupMtx.Lock()
	cleanup = append(cleanup, releaseSession)
	cleanupMtx.Unlock()
	if st == nil || st.GetChildBus() == nil {
		return 0, "", errors.New("the viewer's Session transport stopped")
	}
	if !stopOpen() {
		return 0, "", context.Canceled
	}

	// Build a per-RPC Bifrost StarPC client wrapped by a strict 3-service whitelist.
	openStream := stream_srpc.NewOpenStreamFunc(
		st.GetChildBus(),
		protocolID,
		st.GetPeerID(),
		remotePeer,
		0,
	)
	invoker := newOSServicesWhitelistInvoker(liveCtx, srpc.NewClientInvoker(srpc.NewClient(openStream)))

	// Register the child resource and guard against concurrent transport invalidation.
	id, err := owner.AddResourceValue(invoker, invoker, release)
	if err != nil {
		return 0, "", err
	}
	cleanupMtx.Lock()
	resourceID = id
	cleanupMtx.Unlock()
	if liveCtx.Err() != nil {
		owner.ReleaseResource(id)
		return 0, "", errors.New("the viewer's Session transport stopped")
	}
	return id, remotePeer, nil
}

// osServicesWhitelistInvoker forwards only the three whitelisted OS StarPC
// service IDs and ties every active call's context to liveCtx.
type osServicesWhitelistInvoker struct {
	// liveCtx cancels all active forwarded calls when the resource or Session ends.
	liveCtx context.Context
	// target is the remote StarPC client invoker.
	target srpc.Invoker
}

// newOSServicesWhitelistInvoker wraps target with strict OS service whitelisting
// and liveCtx cancellation binding.
func newOSServicesWhitelistInvoker(liveCtx context.Context, target srpc.Invoker) *osServicesWhitelistInvoker {
	return &osServicesWhitelistInvoker{
		liveCtx: liveCtx,
		target:  target,
	}
}

// InvokeMethod enforces the OS services whitelist and propagates liveCtx
// cancellation into the forwarded StarPC call.
func (w *osServicesWhitelistInvoker) InvokeMethod(serviceID, methodID string, strm srpc.Stream) (bool, error) {
	// Refuse any service outside the three OS services before opening a stream.
	if !IsAllowedOSServiceID(serviceID) {
		return true, errors.Errorf("os services proxy: service %q is not allowed", serviceID)
	}
	if w.target == nil {
		return true, errors.New("os services proxy target is unavailable")
	}
	if err := w.liveCtx.Err(); err != nil {
		return true, errors.Wrap(err, "os services proxy closed")
	}

	// Bind call context to both the incoming stream and the child resource lifetime.
	callCtx, cancel := context.WithCancel(strm.Context())
	defer cancel()
	stopLive := context.AfterFunc(w.liveCtx, cancel)
	defer stopLive()
	return w.target.InvokeMethod(serviceID, methodID, &osServicesLiveStream{
		Stream: strm,
		ctx:    callCtx,
	})
}

// osServicesLiveStream overrides Context on an srpc.Stream so resource teardown
// cancels forwarded unary and streaming calls immediately.
type osServicesLiveStream struct {
	srpc.Stream
	// ctx is canceled when either the caller stream or parent resource ends.
	ctx context.Context
}

// Context returns the bound cancellation context.
func (s *osServicesLiveStream) Context() context.Context {
	return s.ctx
}

// _ is a type assertion.
var (
	_ srpc.Invoker = (*osServicesWhitelistInvoker)(nil)
	_ srpc.Stream  = (*osServicesLiveStream)(nil)
)
