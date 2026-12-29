//go:build !js

package oshost_controller

import (
	"context"
	"strings"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	device_policy "github.com/s4wave/spacewave/core/device/policy"
	"github.com/s4wave/spacewave/core/oshost"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	"github.com/s4wave/spacewave/sdk/world/objecttype"
	"github.com/sirupsen/logrus"
)

// controllerVersion is the os-host controller version.
var controllerVersion = controller.MustParseVersion("0.0.1")

// activeOSStream records one live remote OS service stream so Space membership
// removal or local DevicePolicy revocation terminates it immediately.
type activeOSStream struct {
	// remotePeer is the authenticated remote peer ID of this stream.
	remotePeer peer.ID
	// cancel cancels the stream's RPC context.
	cancel context.CancelFunc
	// closeConn closes the underlying Bifrost stream.
	closeConn func()
}

// Controller serves Space-scoped remote OS service RPCs over Bifrost on a
// Linux Device Session bus. It enforces Bifrost SpaceReaders admission, local
// DevicePolicy consent, live Space membership verification, immediate stream
// revocation on role loss or policy withdrawal, and a strict 3-service
// whitelist dispatching into the Space's long-lived served SpaceResource.
type Controller struct {
	// le logs stream admission, revocation, and teardown events.
	le *logrus.Entry
	// sessionBus is the Device Session bus handling incoming Bifrost streams.
	sessionBus bus.Bus
	// rootBus is the daemon root bus where SpaceResource publishes LookupSpaceOSServices.
	rootBus bus.Bus
	// policy enforces daemon-local os-host node type and Space consent.
	policy *device_policy.PolicyStore
	// spaceID is the Space shared object ID served by this controller.
	spaceID string
	// protocolID is "spacewave/os-services/1/" + spaceID.
	protocolID protocol.ID
	// admit admits incoming streams via Bifrost SpaceReaders(spaceID).
	admit transport.StreamAdmission

	// lifecycleCtx bounds the controller and all served streams until Close.
	lifecycleCtx context.Context
	// lifecycleCancel cancels lifecycleCtx during Close.
	lifecycleCancel context.CancelFunc

	// mtx guards spaceRes, spaceRef, watchedPeerID, active, and monitorStarted.
	mtx sync.Mutex
	// spaceRes is the cached long-lived SpaceResource for this Space.
	spaceRes *resource_space.SpaceResource
	// membershipFailed blocks admission until the served mount is replaced.
	membershipFailed bool
	// spaceRef holds the active LookupSpaceOSServices watch on rootBus.
	spaceRef directive.Reference
	// watchedPeerID is the local session peer ID for which spaceRef is active.
	watchedPeerID string
	// resolving serializes cold lookups without holding mtx over bus calls.
	resolving chan struct{}
	// active tracks all open streams for O(1) insert/delete and revocation.
	active map[*activeOSStream]struct{}
	// spaceChanged wakes the Space membership revocation watcher when spaceRes changes.
	spaceChanged chan struct{}
	// monitorDone closes when the background revocation monitor exits.
	monitorDone chan struct{}
	// closed prevents starting new streams after Close.
	closed bool
}

// NewController constructs a Space-scoped OS host Controller.
func NewController(
	le *logrus.Entry,
	sessionBus bus.Bus,
	rootBus bus.Bus,
	policy *device_policy.PolicyStore,
	spaceID string,
) (*Controller, error) {
	// Validate the Space ID and derive its Bifrost protocol ID before allocating state.
	cleanSpaceID := strings.TrimSpace(spaceID)
	protoID, err := s4wave_device.OSServicesProtocolID(cleanSpaceID)
	if err != nil {
		return nil, err
	}
	if le == nil {
		le = logrus.NewEntry(logrus.StandardLogger())
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Controller{
		le:              le.WithField("space-id", cleanSpaceID),
		sessionBus:      sessionBus,
		rootBus:         rootBus,
		policy:          policy,
		spaceID:         cleanSpaceID,
		protocolID:      protoID,
		admit:           transport.SpaceReaders(cleanSpaceID),
		lifecycleCtx:    ctx,
		lifecycleCancel: cancel,
		resolving:       make(chan struct{}, 1),
		active:          make(map[*activeOSStream]struct{}),
		spaceChanged:    make(chan struct{}, 1),
	}, nil
}

// GetControllerInfo returns controller identity metadata.
func (c *Controller) GetControllerInfo() *controller.Info {
	return controller.NewInfo(
		oshost.ControllerID,
		controllerVersion,
		"Space-scoped Linux OS services host controller",
	)
}

// Execute starts the background Space membership and DevicePolicy revocation
// monitor and returns immediately so the controller serves HandleDirective.
func (c *Controller) Execute(_ context.Context) error {
	// Launch the revocation monitor once for the lifetime of this controller.
	c.mtx.Lock()
	if c.closed || c.monitorDone != nil {
		c.mtx.Unlock()
		return nil
	}
	done := make(chan struct{})
	c.monitorDone = done
	c.mtx.Unlock()
	go func() {
		defer close(done)
		c.runRevocationMonitor(c.lifecycleCtx)
	}()
	return nil
}

// HandleDirective resolves HandleMountedStream for this Space's OS services protocol.
func (c *Controller) HandleDirective(_ context.Context, di directive.Instance) ([]directive.Resolver, error) {
	// Answer only mounted stream directives matching this Space's protocol ID.
	dir, ok := di.GetDirective().(link.HandleMountedStream)
	if !ok || dir.HandleMountedStreamProtocolID() != c.protocolID {
		return nil, nil
	}
	return directive.Resolvers(directive.NewValueResolver([]link.MountedStreamHandler{c})), nil
}

// HandleMountedStream rejects unreliable streams and dispatches reliable OS
// service calls asynchronously so link dispatch stays non-blocking.
func (c *Controller) HandleMountedStream(ctx context.Context, ms link.MountedStream) error {
	// StarPC requires a reliable ordered stream.
	if ms.GetOpenOpts().Unreliable {
		return errors.New("os-host RPC requires a reliable stream")
	}
	go c.serveStream(ctx, ms)
	return nil
}

// Close stops the revocation monitor, cancels and closes every active stream,
// and releases the LookupSpaceOSServices watch on rootBus.
func (c *Controller) Close() error {
	// Return idempotently after waiting for the monitor if Close already ran.
	c.mtx.Lock()
	if c.closed {
		done := c.monitorDone
		c.mtx.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}

	// Mark closed and take ownership of all active streams and directive refs.
	c.closed = true
	ref := c.spaceRef
	c.spaceRef = nil
	c.spaceRes = nil
	done := c.monitorDone
	streams := c.drainActiveLocked()
	c.mtx.Unlock()

	// Cancel lifecycle, close streams, release lookup ref, and wait for monitor exit.
	c.lifecycleCancel()
	for _, st := range streams {
		st.cancel()
		st.closeConn()
	}
	if ref != nil {
		ref.Release()
	}
	if done != nil {
		<-done
	}
	return nil
}

// serveStream enforces Bifrost admission, local DevicePolicy, live Space
// membership, and strict 3-service whitelisting for one incoming RPC stream.
func (c *Controller) serveStream(linkCtx context.Context, ms link.MountedStream) {
	// Bind stream lifetime to both the controller lifecycle and the peer link.
	streamCtx, cancel := context.WithCancel(c.lifecycleCtx)
	defer cancel()
	stopLink := context.AfterFunc(linkCtx, cancel)
	defer stopLink()

	// Enforce Bifrost SpaceReaders stream admission and close on exit or cancel.
	conn, err := c.admit(streamCtx, c.sessionBus, ms)
	var closeOnce sync.Once
	closeConn := func() {
		closeOnce.Do(func() {
			if conn != nil {
				_ = conn.Close()
			}
		})
	}
	stopClose := context.AfterFunc(streamCtx, closeConn)
	defer func() {
		stopClose()
		closeConn()
	}()
	if err != nil {
		if streamCtx.Err() == nil {
			c.le.WithError(err).WithField("remote-peer", ms.GetPeerID().String()).Warn("os-host stream refused")
		}
		return
	}

	// Verify local DevicePolicy permits os-host and consents to this Space.
	if !c.policyPermits() {
		c.le.WithField("remote-peer", ms.GetPeerID().String()).Warn("os-host stream refused by local DevicePolicy")
		return
	}

	// Resolve the long-lived served SpaceResource for this Space and local session peer.
	localPeer := ms.GetLink().GetLocalPeer().String()
	spaceRes, err := c.resolveSpaceResource(streamCtx, localPeer)
	if err != nil || spaceRes == nil {
		if streamCtx.Err() == nil {
			c.le.WithError(err).Warn("os-host served SpaceResource unavailable")
		}
		return
	}

	// Tag the authenticated remote peer and fail closed unless readable in live Space state.
	remotePeer := ms.GetPeerID()
	if remotePeer == "" {
		return
	}
	callerCtx := objecttype.WithCaller(streamCtx, objecttype.Caller{PeerID: remotePeer.String()})
	if err := spaceRes.CheckSpaceCaller(callerCtx); err != nil {
		c.le.WithError(err).WithField("remote-peer", remotePeer.String()).Warn("os-host remote caller denied by Space membership")
		return
	}

	// Register the active stream for live revocation, then re-verify to close TOCTOU races.
	entry := &activeOSStream{
		remotePeer: remotePeer,
		cancel:     cancel,
		closeConn:  closeConn,
	}
	if !c.trackActiveStream(entry, spaceRes) {
		return
	}
	defer c.untrackActiveStream(entry)
	if !c.policyPermits() || spaceRes.CheckSpaceCaller(callerCtx) != nil {
		return
	}

	// Hold the peer link for the duration of the RPC call or watch stream.
	_, elRef, err := c.sessionBus.AddDirective(
		streamCtx,
		link.NewEstablishLinkWithPeer(ms.GetLink().GetLocalPeer(), remotePeer),
		nil,
	)
	if err != nil {
		c.le.WithError(err).Debug("os-host link hold failed")
		return
	}
	defer elRef.Release()

	// Dispatch strictly the three whitelisted OS services on this SpaceResource.
	srpc.NewServer(spaceRes.GetOSServicesInvoker()).HandleStream(callerCtx, conn)
}

// policyPermits checks in place whether local DevicePolicy permits os-host for c.spaceID.
func (c *Controller) policyPermits() bool {
	if c.policy == nil {
		return false
	}
	return c.policy.PermitsNodeInSpace(s4wave_flowgraph.OSHostNodeTypeID, c.spaceID)
}

// resolveSpaceResource returns the cached long-lived SpaceResource for
// (c.spaceID, localPeerID), starting the LookupSpaceOSServices watch once.
func (c *Controller) resolveSpaceResource(ctx context.Context, localPeerID string) (*resource_space.SpaceResource, error) {
	// Return the cached SpaceResource in O(1) when already resolved for localPeerID.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return nil, context.Canceled
	}
	if c.spaceRes != nil && c.watchedPeerID == localPeerID {
		res := c.spaceRes
		c.mtx.Unlock()
		return res, nil
	}
	c.mtx.Unlock()

	// Only the installer may attach the initial wait. A second stream must
	// never own the last reference to a still-starting mount.
	select {
	case c.resolving <- struct{}{}:
		defer func() { <-c.resolving }()
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-c.lifecycleCtx.Done():
		return nil, context.Canceled
	}
	return c.resolveCold(ctx, localPeerID)
}

// resolveCold holds the cold lookup slot until the persistent reference is
// installed or the failed directive has been fully released.
func (c *Controller) resolveCold(ctx context.Context, localPeerID string) (*resource_space.SpaceResource, error) {
	// Another stream may have completed the lookup while this one waited.
	c.mtx.Lock()
	if c.closed || localPeerID == "" || (c.watchedPeerID != "" && c.watchedPeerID != localPeerID) {
		c.mtx.Unlock()
		return nil, errors.New("os-host local session unavailable")
	}
	res, old := c.spaceRes, c.spaceRef
	if res == nil {
		c.spaceRef = nil
		c.watchedPeerID = localPeerID
	}
	c.mtx.Unlock()
	if res != nil {
		return res, nil
	}

	// A terminal resolver error is sticky until the last reference leaves.
	if old != nil {
		old.Release()
	}
	if c.rootBus == nil {
		return nil, errors.New("os-host root bus is not configured")
	}
	dir := resource_space.NewLookupSpaceOSServices(c.spaceID, localPeerID)
	_, watch, err := bus.ExecOneOffWatchCb(c.lifecycleCtx, func(val directive.TypedAttachedValue[*resource_space.SpaceResource]) bool {
		var next *resource_space.SpaceResource
		if val != nil {
			next = val.GetValue()
		}
		c.setSpaceResource(next)
		return true
	}, c.rootBus, dir)
	if err != nil {
		return nil, err
	}

	// The persistent reference already exists, so dropping the temporary
	// wait cannot withdraw the body under a concurrent client.
	resolved, _, ref, err := bus.ExecWaitValue[*resource_space.SpaceResource](ctx, c.rootBus, dir, bus.ReturnIfIdle(true), nil, nil)
	if ref != nil {
		ref.Release()
	}
	c.mtx.Lock()
	if !c.closed && c.spaceRes != nil {
		c.spaceRef = watch
		watch = nil
	}
	res = c.spaceRes
	c.mtx.Unlock()

	// Never pin an idle or failed lookup. Only return the body the watch owns.
	if watch != nil {
		watch.Release()
	}
	if err != nil {
		return nil, err
	}
	if res == nil || res != resolved {
		return nil, errors.New("os-host served mount unavailable")
	}
	return res, nil
}

// setSpaceResource updates c.spaceRes, cancels active streams when the Space
// unmounts or changes, and wakes the revocation monitor.
func (c *Controller) setSpaceResource(next *resource_space.SpaceResource) {
	// Swap c.spaceRes and collect streams to cancel if the backing Space left.
	c.mtx.Lock()
	if c.closed {
		c.mtx.Unlock()
		return
	}
	prev := c.spaceRes
	if prev == next {
		c.mtx.Unlock()
		return
	}

	// Reset the membership fence only for a distinct mount.
	c.spaceRes = next
	c.membershipFailed = false
	var toCancel []*activeOSStream
	if prev != nil {
		toCancel = c.drainActiveLocked()
	}
	c.mtx.Unlock()

	// Cancel streams from any withdrawn SpaceResource and signal the monitor.
	for _, st := range toCancel {
		st.cancel()
		st.closeConn()
	}
	select {
	case c.spaceChanged <- struct{}{}:
	default:
	}
}

// trackActiveStream adds entry to c.active unless the controller is closed.
func (c *Controller) trackActiveStream(entry *activeOSStream, res *resource_space.SpaceResource) bool {
	// Refuse new active streams once Close has started.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if c.closed || c.spaceRes != res || c.membershipFailed {
		return false
	}
	c.active[entry] = struct{}{}
	return true
}

// untrackActiveStream removes entry from c.active.
func (c *Controller) untrackActiveStream(entry *activeOSStream) {
	c.mtx.Lock()
	delete(c.active, entry)
	c.mtx.Unlock()
}

// drainActiveLocked removes and returns every entry in c.active while c.mtx is held.
func (c *Controller) drainActiveLocked() []*activeOSStream {
	if len(c.active) == 0 {
		return nil
	}
	out := make([]*activeOSStream, 0, len(c.active))
	for st := range c.active {
		out = append(out, st)
		delete(c.active, st)
	}
	return out
}

// snapshotActive returns a slice of all currently tracked active streams.
func (c *Controller) snapshotActive() []*activeOSStream {
	// Copy active stream handles under lock so callers can inspect or cancel them outside c.mtx.
	c.mtx.Lock()
	defer c.mtx.Unlock()
	if len(c.active) == 0 {
		return nil
	}
	out := make([]*activeOSStream, 0, len(c.active))
	for st := range c.active {
		out = append(out, st)
	}
	return out
}

// cancelAllActive cancels and closes every currently tracked active stream.
func (c *Controller) cancelAllActive() {
	c.mtx.Lock()
	streams := c.drainActiveLocked()
	c.mtx.Unlock()

	// Close network resources outside the controller lock.
	for _, st := range streams {
		st.cancel()
		st.closeConn()
	}
}

// runRevocationMonitor runs the policy and Space membership watchers until ctx ends.
func (c *Controller) runRevocationMonitor(ctx context.Context) {
	// Run the policy watcher alongside the dynamic Space membership watcher.
	var wg sync.WaitGroup
	wg.Go(func() {
		c.watchPolicyRevocation(ctx)
	})

	// Re-bind the Space membership watcher whenever the active SpaceResource changes.
	var watchCancel context.CancelFunc
	var watchDone chan struct{}
	stopSpaceWatch := func() {
		// Stop and drain the previous Space watcher before starting a replacement.
		if watchCancel != nil {
			watchCancel()
			<-watchDone
			watchCancel = nil
			watchDone = nil
		}
	}
	defer func() {
		stopSpaceWatch()
		wg.Wait()
	}()

	// Track the currently resolved SpaceResource and re-watch whenever it rotates.
	for {
		c.mtx.Lock()
		res := c.spaceRes
		c.mtx.Unlock()
		stopSpaceWatch()
		if res != nil {
			wctx, wcancel := context.WithCancel(ctx)
			wdone := make(chan struct{})
			watchCancel = wcancel
			watchDone = wdone
			go func(sr *resource_space.SpaceResource) {
				defer close(wdone)
				c.watchSpaceMembershipRevocation(wctx, sr)
				if wctx.Err() == nil {
					c.failMembershipWatch(sr)
				}
			}(res)
		}
		select {
		case <-ctx.Done():
			return
		case <-c.spaceChanged:
		}
	}
}

// watchPolicyRevocation terminates all active streams immediately if local
// DevicePolicy disables os-host or removes consent for c.spaceID.
func (c *Controller) watchPolicyRevocation(ctx context.Context) {
	// Wait on monotonic PolicyStore revisions without polling.
	if c.policy == nil {
		return
	}
	rev := c.policy.Revision()
	for {
		nextRev, err := c.policy.WaitRevision(ctx, rev)
		if err != nil {
			return
		}
		rev = nextRev
		if !c.policyPermits() {
			c.le.Warn("os-host local DevicePolicy revoked; closing active remote streams")
			c.cancelAllActive()
		}
	}
}

// failMembershipWatch fences the failed mount before closing its streams.
// A late failure from a replaced mount must not affect its successor.
func (c *Controller) failMembershipWatch(res *resource_space.SpaceResource) {
	// Fence admission and detach all streams in one critical section.
	c.mtx.Lock()
	if c.closed || c.spaceRes != res {
		c.mtx.Unlock()
		return
	}
	c.membershipFailed = true
	streams := c.drainActiveLocked()
	c.mtx.Unlock()

	// Close network resources outside the controller lock.
	for _, st := range streams {
		st.cancel()
		st.closeConn()
	}
	c.le.Warn("os-host membership watch ended unexpectedly, refusing streams until remount")
}

// watchSpaceMembershipRevocation watches SharedObjectState changes and closes
// active streams whose remote peer is no longer a readable Space participant.
// Peers demoted from WRITER to READER remain readable so their read-only watch
// streams stay open while subsequent write RPCs fail closed in CheckSpaceWriter.
func (c *Controller) watchSpaceMembershipRevocation(ctx context.Context, sr *resource_space.SpaceResource) {
	// Subscribe to live SharedObjectState snapshots on the served Space.
	so := sr.GetSharedObject()
	if so == nil {
		return
	}
	ctr, rel, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return
	}
	defer rel()

	// Re-check active peers on each Space config transition with per-peer caching.
	var prev sobject.SharedObjectStateSnapshot
	for {
		state, err := ctr.WaitValueChange(ctx, prev, nil)
		if err != nil {
			return
		}
		prev = state
		c.revokeUnreadableStreams(ctx, sr, state)
	}
}

// revokeUnreadableStreams cancels every active stream whose remote peer can no
// longer read the Space in state, caching lookups per distinct peer in one pass.
func (c *Controller) revokeUnreadableStreams(
	ctx context.Context,
	sr *resource_space.SpaceResource,
	state sobject.SharedObjectStateSnapshot,
) {
	// Skip work when no remote streams are currently open.
	streams := c.snapshotActive()
	if len(streams) == 0 {
		return
	}
	localSessionPeer := strings.TrimSpace(sr.GetSessionPeerID())
	localSOPeer := ""
	if so := sr.GetSharedObject(); so != nil {
		localSOPeer = so.GetPeerID().String()
	}

	// Evaluate membership once per distinct remote peer and revoke disallowed streams.
	allowedByPeer := make(map[peer.ID]bool, len(streams))
	for _, st := range streams {
		allowed, seen := allowedByPeer[st.remotePeer]
		if !seen {
			allowed = peerCanReadState(ctx, state, st.remotePeer.String(), localSessionPeer, localSOPeer)
			allowedByPeer[st.remotePeer] = allowed
		}
		if !allowed {
			c.untrackActiveStream(st)
			st.cancel()
			st.closeConn()
		}
	}
}

// peerCanReadState reports whether remotePeer currently holds a readable role in state.
func peerCanReadState(
	ctx context.Context,
	state sobject.SharedObjectStateSnapshot,
	remotePeer string,
	localSessionPeer string,
	localSOPeer string,
) bool {
	// Fail closed if state or participant config is absent or unreadable.
	if state == nil {
		return false
	}
	lookupPeer := remotePeer
	if localSessionPeer != "" && remotePeer == localSessionPeer && localSOPeer != "" {
		lookupPeer = localSOPeer
	}
	participant, err := state.GetParticipantConfigForPeer(ctx, lookupPeer)
	if err != nil || participant == nil {
		return false
	}
	return sobject.CanReadState(participant.GetRole())
}

// _ is a type assertion.
var (
	_ controller.Controller     = (*Controller)(nil)
	_ link.MountedStreamHandler = (*Controller)(nil)
)
