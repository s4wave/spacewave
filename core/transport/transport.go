package transport

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	bus_bridge "github.com/aperturerobotics/controllerbus/bus/bridge"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/configset"
	configset_controller "github.com/aperturerobotics/controllerbus/controller/configset/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	cbc "github.com/aperturerobotics/controllerbus/core"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	spacewave_launcher_gossip "github.com/s4wave/spacewave/core/provider/spacewave/launcher/gossip"
	"github.com/s4wave/spacewave/core/track"
	"github.com/s4wave/spacewave/core/transport/reqsig"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/discovery/rendezvous"
	"github.com/s4wave/spacewave/net/link"
	link_solicit "github.com/s4wave/spacewave/net/link/solicit"
	link_solicit_controller "github.com/s4wave/spacewave/net/link/solicit/controller"
	"github.com/s4wave/spacewave/net/peer"
	peer_controller "github.com/s4wave/spacewave/net/peer/controller"
	"github.com/s4wave/spacewave/net/protocol"
	"github.com/s4wave/spacewave/net/signaling"
	stream_api_accept "github.com/s4wave/spacewave/net/stream/api/accept"
	stream_forwarding "github.com/s4wave/spacewave/net/stream/forwarding"
	stream_listening "github.com/s4wave/spacewave/net/stream/listening"
	stream_srpc_server_lookup "github.com/s4wave/spacewave/net/stream/srpc/server/lookup"
	"github.com/s4wave/spacewave/net/transport/common/pconn"
	transport_controller "github.com/s4wave/spacewave/net/transport/controller"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/sirupsen/logrus"
)

// SessionTransport manages a session-scoped child bus with bifrost
// transport controllers bound to the session's peer identity.
type SessionTransport struct {
	// le records transport and startup activity.
	le *logrus.Entry
	// parentBus is the parent controller bus to bridge directives to.
	parentBus bus.Bus
	// bcast guards transport handles and startup lifecycle state.
	bcast broadcast.Broadcast
	// childBus is the session-scoped child bus.
	childBus bus.Bus
	// lifecycleCtx owns controllers added after transport startup.
	lifecycleCtx context.Context
	// linkControllers owns the links exposed by each active transport.
	linkControllers []*transport_controller.Controller
	// startLocalTransport optionally attaches a process-local transport.
	startLocalTransport LocalTransportFunc
	// authorizePeer admits remote peers to gated links and services. Nil
	// refuses all.
	authorizePeer transport_controller.PeerAuthorizer
	// watchPeers reports changes to the peers authorizePeer admits. Nil
	// reports none.
	watchPeers PeerAuthorizationWatch
	// authorizeLink admits to a listener's links peers that authorizePeer
	// refuses, without the service authority authorizePeer grants. Nil adds
	// none.
	authorizeLink transport_controller.PeerAuthorizer
	// authorizeSpace admits to one Space's streams peers that authorizePeer
	// refuses. Nil adds none.
	authorizeSpace SpaceAuthorizer
	// authorizeSpaceWriter admits to one Space's write-privileged streams (such
	// as remote shell) peers that authorizePeer refuses. Nil adds none.
	authorizeSpaceWriter SpaceAuthorizer
	// watchSpaceMembers reports changes to the Space members authorizeLink,
	// authorizeSpace, and authorizeSpaceWriter admit. Nil reports none.
	watchSpaceMembers PeerAuthorizationWatch
	// authorizeDEXRequest checks incoming block reads against the creator's authority.
	authorizeDEXRequest dex_solicit.RequestAuthorizer
	// streamsMtx guards streams.
	streamsMtx sync.Mutex
	// streams holds the gated streams admitted and not yet closed.
	streams map[*admittedStream]struct{}
	// sessionKey is the session's Ed25519 private key.
	sessionKey bifrost_crypto.PrivKey
	// peerID is the peer ID derived from the session key.
	peerID peer.ID
	// signalingURL is the cloud API base URL (e.g. "https://alpha.spacewave.app").
	signalingURL string
	// signingEnvPfx is the request-signing environment prefix.
	signingEnvPfx string
	// signalingGate blocks each signaling generation until the signaling
	// server will admit this peer, or nil when it admits at once.
	signalingGate SignalingGateFunc
	// clock corrects signed requests to the signaling server's clock.
	clock serverClock
	// keyUploads shares the session key bundle uploads of ticket requests.
	keyUploads reqsig.KeyUploader
	// bridgeFilter optionally excludes directives from the parent bridge.
	bridgeFilter bus_bridge.FilterFn
	// childFactories build the factories the creator adds to the child bus.
	childFactories []ChildFactoryFunc
	// tracks routes track groups from Devices to this Session's viewers. It
	// outlives each Execute so registrations stay valid across restarts.
	tracks *track.SubscriptionRegistry
	// cancel cancels the running Execute when the transport fails.
	cancel context.CancelFunc
	// phase is the lifecycle phase. bcast guards phase together with err and
	// stage below.
	phase transportPhase
	// ready closes when the child bus and local controllers become ready.
	ready chan struct{}
	// err is why the transport failed.
	err error
	// stage records the last startup stage entered.
	stage string
	// retryable keeps per-attempt failures private to the retrying caller.
	retryable bool
	// lanUpgradeLoopback enables automatic LAN UDP/QUIC upgrade over a local
	// transport using loopback addresses for tests.
	lanUpgradeLoopback bool
	// rendezvousSet supplies rotating private discovery tokens for LAN mDNS
	// discovery when non-nil.
	rendezvousSet *rendezvous.Set
	// enableLANDiscovery forces LAN mDNS discovery even when a process-local
	// transport is attached.
	enableLANDiscovery bool
	// wifiAwareDriver overrides the platform default Wi-Fi Aware driver when non-nil.
	wifiAwareDriver wifiaware.Driver
	// wifiAwarePacketOpts optionally customizes QUIC/pconn options on Wi-Fi Aware.
	wifiAwarePacketOpts *pconn.Opts
	// wifiAwareDialCooldown optionally overrides discovery dial cooldown for tests.
	wifiAwareDialCooldown time.Duration
}

// transportPhase is one lifecycle state of a SessionTransport.
type transportPhase uint8

const (
	// _ is the zero phase before the first Execute attempt.
	_ transportPhase = iota
	// phaseStarting means the local controllers are still coming up.
	phaseStarting
	// phaseReady means the child bus and local controllers are running.
	phaseReady
	// phaseFailed means the transport cannot run again. err says why.
	phaseFailed
)

// SessionTransportOption configures child-bus directive routing and startup.
type SessionTransportOption func(*SessionTransport)

// LocalTransportFunc starts a process-local transport on the session bus b
// under peerID. It returns the controller owning the transport's links, or nil
// when it exposes none, and a release func that detaches it.
type LocalTransportFunc func(ctx context.Context, le *logrus.Entry, b bus.Bus, peerID peer.ID) (*transport_controller.Controller, func(), error)

// WithLocalTransport attaches a process-local transport before readiness.
func WithLocalTransport(start LocalTransportFunc) SessionTransportOption {
	return func(t *SessionTransport) {
		t.startLocalTransport = start
	}
}

// ChildFactoryFunc builds a controller factory that resolves on the child bus b.
type ChildFactoryFunc func(b bus.Bus) controller.Factory

// WithChildFactories adds the factories the creator builds for the child bus,
// so a controller that imports this package can still run on it.
func WithChildFactories(factories ...ChildFactoryFunc) SessionTransportOption {
	return func(t *SessionTransport) {
		t.childFactories = append(t.childFactories, factories...)
	}
}

// WithBridgeDirectiveFilter excludes matching directives from the generic
// child-to-parent bridge while SessionTransport keeps forwarding the rest.
func WithBridgeDirectiveFilter(filter bus_bridge.FilterFn) SessionTransportOption {
	return func(t *SessionTransport) {
		t.bridgeFilter = filter
	}
}

// WithStartupRetry enables retrying startup semantics. A failed Execute
// attempt stays private to the retrying caller, and Execute returns nil once
// the transport fails so the caller stops retrying.
func WithStartupRetry() SessionTransportOption {
	return func(t *SessionTransport) {
		t.retryable = true
	}
}

// WithLANUpgradeLoopback enables automatic LAN UDP/QUIC link upgrade using
// loopback candidates, even without WebRTC signaling. Intended for tests.
func WithLANUpgradeLoopback() SessionTransportOption {
	return func(t *SessionTransport) {
		t.lanUpgradeLoopback = true
	}
}

// WithRendezvousSet attaches the rotating private rendezvous token set used
// for LAN mDNS discovery over the session's long-lived UDP controller.
func WithRendezvousSet(set *rendezvous.Set) SessionTransportOption {
	return func(t *SessionTransport) {
		t.rendezvousSet = set
	}
}

// WithLANDiscovery enables LAN mDNS discovery even when a process-local
// transport is attached, for integration tests exercising mDNS end to end.
func WithLANDiscovery() SessionTransportOption {
	return func(t *SessionTransport) {
		t.enableLANDiscovery = true
	}
}

// WithWiFiAwareDriver attaches a specific Wi-Fi Aware driver (such as
// wifiaware.SimDriver in tests) to the SessionTransport without blocking Ready().
func WithWiFiAwareDriver(driver wifiaware.Driver) SessionTransportOption {
	return func(t *SessionTransport) {
		t.wifiAwareDriver = driver
	}
}

// WithWiFiAwarePacketOpts sets custom pconn/QUIC options for the Wi-Fi Aware
// transport controller.
func WithWiFiAwarePacketOpts(opts *pconn.Opts) SessionTransportOption {
	return func(t *SessionTransport) {
		t.wifiAwarePacketOpts = opts
	}
}

// SignalingGateFunc blocks until the signaling server will admit the session
// peer, or returns ctx's error once ctx ends.
type SignalingGateFunc func(ctx context.Context) error

// WithSignalingGate makes each signaling generation wait on gate before it
// requests a ticket, so a peer the server admits only after some other
// connection, such as the creator's own device connection, asks once it is
// admitted rather than collecting refusals until then.
func WithSignalingGate(gate SignalingGateFunc) SessionTransportOption {
	return func(t *SessionTransport) {
		t.signalingGate = gate
	}
}

// NewSessionTransport constructs a new session-scoped transport.
//
// The child bus is created in Execute. The sessionKey is the session's
// Ed25519 private key used as the transport peer identity.
// A nil parentBus runs independently without parent routing or discovery.
//
// signalingURL is the cloud API base URL for the SignalingDO endpoint.
// If empty, WebRTC and signaling controllers are not started.
func NewSessionTransport(
	le *logrus.Entry,
	parentBus bus.Bus,
	sessionKey bifrost_crypto.PrivKey,
	signalingURL string,
	signingEnvPfx string,
	opts ...SessionTransportOption,
) (*SessionTransport, error) {
	// Derive the session peer and apply its transport configuration options.
	pid, err := peer.IDFromPrivateKey(sessionKey)
	if err != nil {
		return nil, err
	}
	t := &SessionTransport{
		le:            le.WithField("transport-peer", pid.String()[:8]),
		parentBus:     parentBus,
		sessionKey:    sessionKey,
		peerID:        pid,
		signalingURL:  signalingURL,
		signingEnvPfx: signingEnvPfx,
		tracks:        track.NewSubscriptionRegistry(pid),
		ready:         make(chan struct{}),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(t)
		}
	}
	return t, nil
}

// GetPeerID returns the transport's peer ID.
func (t *SessionTransport) GetPeerID() peer.ID {
	return t.peerID
}

// GetPrivKey returns the session key that identifies the transport peer.
func (t *SessionTransport) GetPrivKey() bifrost_crypto.PrivKey {
	return t.sessionKey
}

// RegisterTrackSubscription admits track groups for a viewer before its
// subscription is sent on the Device's control stream. The caller releases it.
func (t *SessionTransport) RegisterTrackSubscription(
	ctx context.Context,
	control link.MountedStream,
	readGroup func(context.Context, *track.GroupReader),
) (*track.Subscription, func(), error) {
	return t.tracks.Register(ctx, control, readGroup)
}

// GetChildBus returns the active session bus, or nil outside Execute.
func (t *SessionTransport) GetChildBus() bus.Bus {
	var childBus bus.Bus
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		childBus = t.childBus
	})
	return childBus
}

// WithChildBus runs fn on one transport generation's bus.
// The callback context ends with ctx or that transport generation.
// The callback must honor cancellation and keep bus use inside the call.
// Returns a context error without calling fn when the generation has stopped.
func (t *SessionTransport) WithChildBus(ctx context.Context, fn func(context.Context, bus.Bus) error) error {
	// Capture the bus and its owning lifetime in the same transport snapshot.
	var b bus.Bus
	var owner context.Context
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		b, owner = t.childBus, t.lifecycleCtx
	})
	if owner == nil || b == nil {
		return context.Canceled
	}

	// Keep work on the captured generation until either owner cancels it.
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(owner, cancel)
	defer stop()
	if err := owner.Err(); err != nil {
		return err
	}
	if err := runCtx.Err(); err != nil {
		return err
	}
	return fn(runCtx, b)
}

// GetLinkedPeerIDsSnapshotWithWait returns linked peer IDs and their change channels.
// Each controller retains its link state. Callers wait on all returned
// channels.
func (t *SessionTransport) GetLinkedPeerIDsSnapshotWithWait(peerIDs []peer.ID) (map[peer.ID]struct{}, []<-chan struct{}) {
	// Snapshot controller membership together with its notification channel.
	var controllers []*transport_controller.Controller
	var waitChs []<-chan struct{}
	t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		controllers = slices.Clone(t.linkControllers)
		waitChs = []<-chan struct{}{getWaitCh()}
	})

	// Read current links directly from each transport owner.
	peers := make(map[peer.ID]struct{})
	for _, controller := range controllers {
		linked, waitCh := controller.GetLinkedPeerIDsSnapshotWithWait(peerIDs)
		maps.Copy(peers, linked)
		waitChs = append(waitChs, waitCh)
	}
	return peers, waitChs
}

// GetLinkSnapshotsWithWait returns current links and all channels that can change them.
func (t *SessionTransport) GetLinkSnapshotsWithWait() ([]transport_controller.LinkSnapshot, []<-chan struct{}) {
	// Snapshot controller membership together with its notification channel.
	var controllers []*transport_controller.Controller
	var waitChs []<-chan struct{}
	t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		controllers = slices.Clone(t.linkControllers)
		waitChs = []<-chan struct{}{getWaitCh()}
	})

	// Preserve individual links when more than one transport reaches the same peer.
	var links []transport_controller.LinkSnapshot
	for _, controller := range controllers {
		current, waitCh := controller.GetLinkSnapshotsWithWait()
		links = append(links, current...)
		waitChs = append(waitChs, waitCh)
	}
	return links, waitChs
}

// PeerPathWithWait returns the highest-ranked live link path class currently
// held to remote across all active transport controllers, whether any link
// exists, and wait channels that close when controllers or their links change.
func (t *SessionTransport) PeerPathWithWait(remote peer.ID) (link.Path, bool, []<-chan struct{}) {
	// Snapshot controller membership together with its notification channel.
	var controllers []*transport_controller.Controller
	var waitChs []<-chan struct{}
	t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		controllers = slices.Clone(t.linkControllers)
		waitChs = []<-chan struct{}{getWaitCh()}
	})

	// Pick the highest-ranked live link path for remote across controllers.
	var (
		best  link.Path
		found bool
	)
	for _, ctrl := range controllers {
		path, ok, waitCh := ctrl.GetPeerBestPathWithWait(remote)
		waitChs = append(waitChs, waitCh)
		if ok && (!found || link.PathRank(path) > link.PathRank(best)) {
			best = path
			found = true
		}
	}
	return best, found, waitChs
}

// PeerPath returns the highest-ranked live link path class currently held to
// remote across all active transport controllers, and whether any link exists.
func (t *SessionTransport) PeerPath(remote peer.ID) (link.Path, bool) {
	// Snapshot the active transport controllers under the broadcast lock.
	var controllers []*transport_controller.Controller
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		controllers = slices.Clone(t.linkControllers)
	})

	// Pick the highest-ranked live link path for remote across controllers.
	var (
		best  link.Path
		found bool
	)
	for _, ctrl := range controllers {
		for _, lnk := range ctrl.GetPeerLinks(remote) {
			path := link.GetPath(lnk)
			if !found || link.PathRank(path) > link.PathRank(best) {
				best = path
				found = true
			}
		}
	}
	return best, found
}

// Ready returns a channel that closes when the child bus and local
// controllers become ready. Signaling connects in the background and does not
// delay readiness.
func (t *SessionTransport) Ready() <-chan struct{} {
	return t.ready
}

// Err returns why the transport failed, or nil while it can still run.
func (t *SessionTransport) Err() error {
	var err error
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		err = t.err
	})
	return err
}

// GetStartupStage returns the last startup stage entered by Execute.
func (t *SessionTransport) GetStartupStage() string {
	var stage string
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		stage = t.stage
	})
	return stage
}

// setStartupStage records the startup stage Execute entered.
func (t *SessionTransport) setStartupStage(stage string) {
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if t.stage == stage {
			return
		}
		t.stage = stage
		broadcast()
	})
}

// AwaitReady blocks until the child bus and local controllers are running,
// the transport fails, or ctx is canceled.
func (t *SessionTransport) AwaitReady(ctx context.Context) error {
	for {
		var (
			phase  transportPhase
			err    error
			stage  string
			waitCh <-chan struct{}
		)
		t.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			phase, err, stage = t.phase, t.err, t.stage
			waitCh = getWaitCh()
		})
		switch phase {
		case phaseReady:
			return nil
		case phaseFailed:
			return errors.Wrapf(err, "session transport failed at %s", stage)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
		}
	}
}

// fail ends the transport with err and cancels the running Execute. Only the
// first failure is kept.
func (t *SessionTransport) fail(err error) {
	var cancel context.CancelFunc
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Record the first transport failure and notify lifecycle waiters.
		if t.phase == phaseFailed {
			return
		}
		t.phase = phaseFailed
		t.err = err
		cancel = t.cancel
		broadcast()
	})
	if cancel != nil {
		cancel()
	}
}

// failStartup fails a transport that has not become ready.
func (t *SessionTransport) failStartup(err error) {
	var ready bool
	t.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ready = t.phase == phaseReady
	})
	if !ready {
		t.fail(err)
	}
}

// publishReady marks startup complete unless the transport already failed.
func (t *SessionTransport) publishReady() {
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if t.phase != phaseStarting {
			return
		}
		t.phase = phaseReady
		close(t.ready)
		broadcast()
	})
}

// Execute creates the child bus with bifrost transport controllers and
// blocks until ctx is canceled or the transport fails.
func (t *SessionTransport) Execute(ctx context.Context) (err error) {
	// Register cancellation and enter startup unless the transport failed.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var failed error
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if t.phase == phaseFailed {
			failed = t.err
			return
		}
		t.cancel = cancel
		if t.phase != phaseReady {
			t.phase = phaseStarting
			t.stage = ""
		}
		broadcast()
	})
	if failed != nil {
		return t.exitFailed(failed)
	}

	// Report a failure instead of the cancellation it caused.
	defer func() {
		if failed := t.Err(); failed != nil {
			err = t.exitFailed(failed)
			return
		}
		if !t.retryable && err != nil {
			t.failStartup(err)
		}
	}()

	// Create the child bus with transport logging and controller infrastructure.
	le := t.le

	// Create the child bus and its controller infrastructure.
	t.setStartupStage("child-bus")
	b, sr, err := cbc.NewCoreBus(ctx, le)
	if err != nil {
		return err
	}
	defer func() {
		cancel()
		closeErr := b.Close()
		if err == nil {
			err = closeErr
		}
	}()
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		t.childBus = b
		t.lifecycleCtx = ctx
		broadcast()
	})
	defer func() {
		t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			t.childBus = nil
			t.lifecycleCtx = nil
			t.linkControllers = nil
			broadcast()
		})
	}()

	// Prepare the child bus to bridge allowed directives to its parent.
	t.setStartupStage("bridge")

	// Bridge directives from child to parent.
	bridge := bus_bridge.NewBusBridge(t.parentBus, func(di directive.Instance) (bool, error) {
		if t.bridgeFilter != nil {
			process, err := t.bridgeFilter(di)
			if err != nil || !process {
				return process, err
			}
		}
		// The child bus loads and runs its own controllers, finding factories
		// it lacks through the bridged LoadFactoryByConfig. Forwarding a load
		// would run a second instance on the parent bus.
		switch dir := di.GetDirective().(type) {
		case resolver.LoadFactoryByConfig:
			// Lookup servers must use the Session factory that enforces admission.
			if dir.LoadFactoryByConfig().GetConfigID() == stream_srpc_server_lookup.ConfigID {
				return false, nil
			}
		case link.HandleMountedStream:
			// Solicit streams on session links belong to this bus's solicit
			// controller. A parent bus controller would answer them with
			// none of the session's solicitations.
			if isSolicitStreamProtocol(dir.HandleMountedStreamProtocolID()) {
				return false, nil
			}
		case peer.GetPeer, link.EstablishLinkWithPeer, link_solicit.SolicitProtocol,
			signaling.SignalPeer, signaling.HandleSignalPeer, configset.ApplyConfigSet,
			resolver.LoadControllerWithConfig, loader.ExecController:
			return false, nil
		}
		return true, nil
	})
	if _, err := b.AddController(ctx, bridge, nil); err != nil {
		return err
	}

	// Install the session peer identity on the child bus.
	t.setStartupStage("peer-controller")

	// Register peer controller with the session's private key.
	sessionPeer, err := peer.NewPeer(t.sessionKey)
	if err != nil {
		return err
	}
	peerCtrl := peer_controller.NewController(le, sessionPeer)
	if _, err := b.AddController(ctx, peerCtrl, nil); err != nil {
		return err
	}

	// Admit frame groups only for this Session's live viewer subscriptions.
	releaseTracks, err := b.AddHandler(t.tracks)
	if err != nil {
		return err
	}
	defer releaseTracks()

	// Make transport and stream routing controllers available on the child bus.
	t.setStartupStage("factories")

	// Register bifrost transport factories on the child bus.
	for _, factory := range sessionTransportFactories(b) {
		sr.AddFactory(factory)
	}
	sr.AddFactory(link_solicit_controller.NewFactory())
	sr.AddFactory(dex_solicit.NewFactoryWithRequestAuthorizer(b, t.authorizeDEXRequest))
	sr.AddFactory(stream_api_accept.NewFactory(b))
	sr.AddFactory(stream_forwarding.NewFactory(b))
	sr.AddFactory(stream_listening.NewFactory(b))
	sr.AddFactory(&lookupServerFactory{session: t})
	for _, newFactory := range t.childFactories {
		sr.AddFactory(newFactory(b))
	}

	// Run the ConfigSets applied on the session bus, such as the Flowgraph
	// nodes placed on the session's Device.
	t.setStartupStage("configset-controller")
	configSetCtrl, err := configset_controller.NewController(le, b)
	if err != nil {
		return err
	}
	releaseConfigSet, err := b.AddController(ctx, configSetCtrl, nil)
	if err != nil {
		return err
	}
	defer releaseConfigSet()

	// Start bilateral stream matching on the session bus.
	t.setStartupStage("solicit-controller")

	// Start solicit controller for bilateral stream matching.
	_, _, solicitRef, err := loader.WaitExecControllerRunning(
		ctx, b,
		resolver.NewLoadControllerWithConfig(&link_solicit_controller.Config{}),
		nil,
	)
	if err != nil {
		return err
	}
	defer solicitRef.Release()

	// Start distribution configuration gossip for linked peers.
	t.setStartupStage("dist-config-gossip")

	// Gossip the launcher's signed DistConfig with linked peers.
	gossipCtrl := spacewave_launcher_gossip.NewController(le, b)
	releaseGossip, err := b.AddController(ctx, gossipCtrl, nil)
	if err != nil {
		return err
	}
	defer releaseGossip()

	// Attach process-local packet routes before announcing transport readiness.
	var localCtrl *transport_controller.Controller
	if t.startLocalTransport != nil {
		t.setStartupStage("local-transport")
		var releaseLocal func()
		localCtrl, releaseLocal, err = t.startLocalTransport(ctx, le, b, t.peerID)
		if err != nil {
			return err
		}
		defer releaseLocal()
		if localCtrl != nil {
			t.addLinkController(localCtrl)
		}
	}

	// Start WebRTC transport controllers and expose their active links.
	t.setStartupStage("webrtc-controllers")
	rtcCtrl, releaseRTC, err := t.startWebRTCControllers(ctx, le, b)
	if err != nil {
		return err
	}
	if releaseRTC != nil {
		defer releaseRTC()
	}
	if rtcCtrl != nil {
		t.addLinkController(rtcCtrl)
	}

	// Start the long-lived LAN UDP/QUIC controller when either automatic
	// WebRTC/local upgrade or rotating-HMAC mDNS discovery is active. A bind
	// failure degrades cleanly without blocking SessionTransport readiness.
	upgradeBaseCtrl := rtcCtrl
	if upgradeBaseCtrl == nil && t.lanUpgradeLoopback {
		upgradeBaseCtrl = localCtrl
	}
	lanDiscovery := t.rendezvousSet != nil && (t.startLocalTransport == nil || t.enableLANDiscovery)
	if upgradeBaseCtrl != nil || lanDiscovery {
		if releaseLAN, lanErr := t.startLANUpgrade(ctx, le, b, upgradeBaseCtrl, lanDiscovery); lanErr != nil {
			le.WithError(lanErr).Warn("lan quic upgrade disabled")
		} else if releaseLAN != nil {
			defer releaseLAN()
		}
	}

	// Attach Wi-Fi Aware in the background when explicitly configured or when
	// rotating-HMAC discovery is active without a process-local test transport.
	// Unsupported platforms return ErrUnsupported without delaying Ready().
	if t.wifiAwareDriver != nil || (t.rendezvousSet != nil && t.startLocalTransport == nil) {
		releaseWiFiAware := t.startWiFiAwareAsync(ctx, le, b)
		defer releaseWiFiAware()
	}

	// Publish the running session bus for transport lookups.
	releaseLookup, err := t.publishSessionTransport()
	if err != nil {
		return err
	}
	defer releaseLookup()

	// Re-authorize gated links and streams whenever the admitted peers change.
	watchErr := make(chan error, 2)
	for _, watch := range []PeerAuthorizationWatch{t.watchPeers, t.watchSpaceMembers} {
		if watch != nil {
			go func() {
				watchErr <- watch(ctx, func() { t.Reauthorize(ctx) })
			}()
		}
	}

	// Announce transport readiness and run until its context ends. A failed
	// watch stops the transport, since revocations would no longer apply.
	t.setStartupStage("ready")
	t.publishReady()
	le.Debug("session transport started")
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-watchErr:
			if err != nil && ctx.Err() == nil {
				return errors.Wrap(err, "watch authorized peers")
			}
		}
	}
}

// addLinkController exposes a transport's links in the Session's snapshots.
func (t *SessionTransport) addLinkController(ctrl *transport_controller.Controller) {
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		t.linkControllers = append(t.linkControllers, ctrl)
		broadcast()
	})
}

// removeLinkController withdraws a stopped transport from the snapshots.
func (t *SessionTransport) removeLinkController(ctrl *transport_controller.Controller) {
	t.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		t.linkControllers = slices.DeleteFunc(t.linkControllers, func(c *transport_controller.Controller) bool {
			return c == ctrl
		})
		broadcast()
	})
}

// exitFailed returns the Execute result for a failed transport: nil for a
// retrying caller, which then stops, and the failure otherwise.
func (t *SessionTransport) exitFailed(err error) error {
	if t.retryable {
		return nil
	}
	return err
}

// isSolicitStreamProtocol reports whether pid is a link solicit control or
// solicited stream protocol.
func isSolicitStreamProtocol(pid protocol.ID) bool {
	return pid == link_solicit_controller.ControlProtocolID ||
		strings.HasPrefix(string(pid), link_solicit_controller.SolicitStreamPrefix)
}
