package resource_space

import (
	"context"
	"slices"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/directive"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	bldr_plugin "github.com/s4wave/spacewave/bldr/plugin"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	"github.com/s4wave/spacewave/bldr/storage"
	process_binding "github.com/s4wave/spacewave/core/plugin/process"
	plugin_space "github.com/s4wave/spacewave/core/plugin/space"
	plugin_space_runtime "github.com/s4wave/spacewave/core/plugin/space/runtime"
	provider "github.com/s4wave/spacewave/core/provider"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/provider/spacewave/mailbox"
	"github.com/s4wave/spacewave/core/provider/spacewave/organizations"
	"github.com/s4wave/spacewave/core/resource/space/hostplugin"
	"github.com/s4wave/spacewave/core/resource/space/sharingstate"
	resource_world "github.com/s4wave/spacewave/core/resource/world"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	space_world_optypes "github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	s4wave_provider_spacewave "github.com/s4wave/spacewave/sdk/provider/spacewave"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
	"github.com/sirupsen/logrus"
)

// SpaceResource wraps a Space for resource access.
type SpaceResource struct {
	le            *logrus.Entry
	b             bus.Bus
	mux           srpc.Invoker
	space         space.SpaceSharedObjectBody
	sessionPeerID string
	// sessionKeyBundle is the bundle sessionPeerID hashes, or nil.
	sessionKeyBundle *peer.PeerKeyBundle
	hostPluginID     string
	// appPluginIDs is the immutable application declaration supplied before publication.
	appPluginIDs []string
	// bindingRegistry is the Resource root's binding event source for this resource's life.
	bindingRegistry *process_binding.BindingRegistry
	// accountPlugins reads the account plugin list, or is nil without an account.
	accountPlugins AccountPluginSource

	// closeMu guards closed and closeHooks during SpaceResource teardown.
	closeMu    sync.Mutex
	closed     bool
	closeHooks []func()
}

// AccountPluginSource calls report with the manifest IDs of the plugins the
// session's account loads into every Space, then again on each change, until
// ctx ends or the list cannot be read.
type AccountPluginSource func(ctx context.Context, report func(ids []string)) error

// NewSpaceResource creates a new SpaceResource.
func NewSpaceResource(le *logrus.Entry, b bus.Bus, sp space.SpaceSharedObjectBody) *SpaceResource {
	return NewSpaceResourceWithSessionPeerID(le, b, sp, "")
}

// NewSpaceResourceWithSessionPeerID creates a new SpaceResource with the
// mounted local session peer ID.
func NewSpaceResourceWithSessionPeerID(
	le *logrus.Entry,
	b bus.Bus,
	sp space.SpaceSharedObjectBody,
	sessionPeerID string,
) *SpaceResource {
	return NewSpaceResourceWithSessionPeerIDAndHostPluginID(le, b, sp, sessionPeerID, "", nil, nil)
}

// NewSpaceResourceWithSessionPeerIDAndHostPluginID creates a SpaceResource
// with the mounted local session peer ID, host plugin ID and fixed plugin dependencies.
// accountPlugins is nil when the resource has no account.
// bindingRegistry is nil when the resource has no binding event source.
func NewSpaceResourceWithSessionPeerIDAndHostPluginID(
	le *logrus.Entry,
	b bus.Bus,
	sp space.SpaceSharedObjectBody,
	sessionPeerID string,
	hostPluginID string,
	accountPlugins AccountPluginSource,
	bindingRegistry *process_binding.BindingRegistry,
) *SpaceResource {
	// Retain the mounted resource and its dependencies before exposing RPC methods.
	spaceResource := &SpaceResource{
		le:              le,
		b:               b,
		space:           sp,
		sessionPeerID:   sessionPeerID,
		hostPluginID:    hostPluginID,
		accountPlugins:  accountPlugins,
		bindingRegistry: bindingRegistry,
	}

	// Register RPC methods on the fully configured resource.
	spaceResource.mux = resource_server.NewResourceMux(
		func(mux srpc.Mux) error {
			return s4wave_space.SRPCRegisterSpaceResourceService(mux, spaceResource)
		},
		func(mux srpc.Mux) error {
			return registerSpaceServices(spaceResource, mux)
		},
	)
	return spaceResource
}

// MountedBodySessionPeerID returns the session peer ID a SpaceResource over
// body acts as. A body whose SharedObject has no local peer is read-only, so
// it acts as no session peer.
func MountedBodySessionPeerID(body space.SpaceSharedObjectBody, sessionPeerID string) string {
	if body == nil {
		return sessionPeerID
	}
	if so := body.GetSharedObject(); so != nil && so.GetPeerID() == "" {
		return ""
	}
	return sessionPeerID
}

// resolveHostPluginID returns the configured host plugin ID, or the plugin ID
// of the host serving ctx when none is configured.
func (r *SpaceResource) resolveHostPluginID(ctx context.Context) string {
	return hostplugin.Resolve(ctx, r.hostPluginID)
}

// GetMux returns the rpc mux.
func (r *SpaceResource) GetMux() srpc.Invoker {
	return r.mux
}

// GetWorldEngine returns the Space world engine.
func (r *SpaceResource) GetWorldEngine() world.Engine {
	return r.space.GetWorldEngine()
}

// GetWorldEngineID returns the Space world engine id.
func (r *SpaceResource) GetWorldEngineID() string {
	return r.space.GetWorldEngineID()
}

// GetWorldEngineBucketID returns the Space world engine bucket id.
func (r *SpaceResource) GetWorldEngineBucketID() string {
	return r.space.GetWorldEngineBucketID()
}

// WatchSpaceState watches the SpaceState for the component.
// It sends the state once, then again each time a change to the Space settings
// object or the SharedObject state changes it.
func (r *SpaceResource) WatchSpaceState(
	req *s4wave_space.WatchSpaceStateRequest,
	strm s4wave_space.SRPCSpaceResourceService_WatchSpaceStateStream,
) error {
	// Watch the SharedObject state, which supplies the transform info.
	ctx := strm.Context()
	soStateCtr, relSoState, err := r.space.GetSharedObject().AccessSharedObjectState(ctx, nil)
	if err != nil {
		return err
	}
	defer relSoState()

	// Track the last sent state and the settings root it was read at.
	ws := world.NewEngineWorldState(r.space.GetWorldEngine(), false)
	var prev *s4wave_space.SpaceState
	var seen *world.ObjectRootRef
	var settings *space_world.SpaceSettings
	for readSettings := true; ; {
		// Read the settings root before the settings, so a change after the
		// read ends the wait below.
		if readSettings {
			roots, err := world.GetObjectRootRefsBatch(ctx, ws, []string{space_world.SpaceSettingsObjectKey})
			if err != nil {
				return errors.Wrap(err, "read Space settings root")
			}
			seen = roots[0]
			settings, err = space_world.LookupSpaceSettingsBody(ctx, ws)
			if err != nil {
				return errors.Wrap(err, "read Space settings")
			}
		}

		// Build the state and send it when it changed.
		soState := soStateCtr.GetValue()
		state := &s4wave_space.SpaceState{
			Ready:         true,
			EngineId:      r.space.GetWorldEngineID(),
			Settings:      settings,
			TransformInfo: r.buildTransformInfo(ctx, soState),
		}
		if !state.EqualVT(prev) {
			if err := strm.Send(state); err != nil {
				return err
			}
			prev = state
		}

		// Wait for the settings object or the SharedObject state to change.
		// Every Space commit changes the SharedObject state, so reread the
		// World only when the settings object changes.
		readSettings, err = waitSpaceStateChange(ctx, ws, seen, soStateCtr, soState)
		if err != nil {
			return err
		}
	}
}

// waitSpaceStateChange waits until the Space settings object differs from
// seen or the SharedObject state differs from soState. It reports whether the
// settings object changed.
func waitSpaceStateChange(
	ctx context.Context,
	ws world.WorldState,
	seen *world.ObjectRootRef,
	soStateCtr ccontainer.Watchable[sobject.SharedObjectStateSnapshot],
	soState sobject.SharedObjectStateSnapshot,
) (bool, error) {
	// Wait on the settings object and the SharedObject state at once. The
	// first change cancels the other wait.
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	settingsDone := make(chan error, 1)
	go func() {
		settingsDone <- world.WaitObjectChange(waitCtx, ws, seen)
		cancel()
	}()
	_, soErr := soStateCtr.WaitValueChange(waitCtx, soState, nil)
	cancel()
	err := <-settingsDone

	// Report the end of ctx, or a change of the settings object.
	if cerr := ctx.Err(); cerr != nil {
		return false, cerr
	}
	if err == nil {
		return true, nil
	}

	// A SharedObject state change canceled the settings wait. Any other error
	// is the wait's own, including the cancellation a closed World returns,
	// which would end every later wait at once.
	if soErr == nil && errors.Is(err, context.Canceled) {
		return false, nil
	}
	return false, err
}

// WatchSpaceSharingState watches the sharing snapshot for the space.
//
// All change sources (SO state, mailbox metadata, join requests) are folded
// into one local broadcast so the watch loop reads every input snapshot under
// the same HoldLock that obtains the wait channel. The shared broadcast
// prevents the missed-wakeup race that a dual-channel select must prevent with
// per-source buffered signals, and coalesces near-simultaneous source changes
// into a single emission instead of one emission per source.
func (r *SpaceResource) WatchSpaceSharingState(
	req *s4wave_space.WatchSpaceSharingStateRequest,
	strm s4wave_space.SRPCSpaceResourceService_WatchSpaceSharingStateStream,
) error {
	// Only a shared object that hosts invitations has sharing state.
	ctx := strm.Context()
	inviteHost, ok := r.space.GetSharedObject().(sobject.InviteHost)
	if !ok {
		return nil
	}

	// Watch the shared object state.
	soHost := inviteHost.GetSOHost()
	soStateCtr, relSoStateCtr, err := soHost.GetSOStateCtr(ctx, nil)
	if err != nil {
		return err
	}
	defer relSoStateCtr()

	// A peer has left in its own view when the head ownership transfer
	// carries that peer's leave.
	readDeparting := func(ctx context.Context, state *sobject.SOState) ([]string, error) {
		return sobject.ReadSODepartingPeers(ctx, soHost, state.GetConfig().GetConfigChainHash())
	}
	soState, err := soStateCtr.WaitValue(ctx, nil)
	if err != nil {
		return err
	}
	departing, err := readDeparting(ctx, soState)
	if err != nil {
		return err
	}

	// Prime the mailbox cache and participant labels from the account.
	swAcc, releaseMailboxAcc, err := r.accessMailboxProviderAccount(ctx)
	if err != nil {
		return err
	}
	if releaseMailboxAcc != nil {
		defer releaseMailboxAcc()
	}
	soID := r.space.GetSharedObjectRef().GetProviderResourceRef().GetId()
	var invites *mailbox.Mailbox
	var mailboxEntries []*sharingstate.MailboxEntry
	if swAcc != nil {
		invites = swAcc.Mailbox()
		mailboxEntries = loadSharingMailbox(ctx, r.le, invites, soID)
	}

	// Label the participants, the viewer's own peers among them.
	presentationState := loadSharingParticipantPresentationState(ctx, r.le, swAcc, soID)
	presentationState.SelfPeerID = r.sessionPeerID

	// Fold the first snapshot of every source into one state.
	state := sharingstate.NewState(soState, departing, mailboxEntries, presentationState)

	// Bridge later source changes into the state.
	bridgeCtx, cancelBridges := context.WithCancel(ctx)
	defer cancelBridges()
	go state.BridgeSOState(bridgeCtx, soStateCtr, readDeparting)
	if invites != nil {
		go bridgeSharingMailbox(bridgeCtx, state, invites, soID)
	}
	if jrh, ok := inviteHost.(sobject.JoinRequestHost); ok {
		go state.BridgeJoinRequests(bridgeCtx, jrh.GetJoinRequestsCtr())
	}
	if ha, ok := inviteHost.(sobject.SharedObjectHealthAccessor); ok {
		healthCtr, relHealth, err := ha.AccessSharedObjectHealth(ctx, nil)
		if err != nil {
			return err
		}
		defer relHealth()
		state.SetHealth(healthCtr.GetValue())
		go state.BridgeHealth(bridgeCtx, healthCtr)
	}

	// Send each changed snapshot to the stream.
	peerID := r.space.GetSharedObject().GetPeerID().String()
	choices := sequencerChoices(r.space.GetSharedObject())
	_, controlHost := r.space.GetSharedObject().(sobject.ControlHost)
	return state.RunWatchLoop(ctx, peerID, func(state *sharingstate.SharingState) error {
		return strm.Send(sharingStateToProto(state, choices, controlHost))
	})
}

// sequencerChoices returns the sequencers an owner can appoint through so.
func sequencerChoices(so sobject.SharedObject) []s4wave_space.SpaceSequencer {
	// Only an owner-capable shared object offers a choice.
	if _, ok := so.(sobject.SequencerHost); !ok {
		return nil
	}

	// Merge is always offered, with each sequencer the shared object supports.
	choices := []s4wave_space.SpaceSequencer{s4wave_space.SpaceSequencer_SpaceSequencer_MERGE}
	if _, ok := so.(sobject.ProviderSequencer); ok {
		choices = append(choices, s4wave_space.SpaceSequencer_SpaceSequencer_PROVIDER)
	}
	if _, ok := so.(sobject.MainDevice); ok {
		choices = append(choices, s4wave_space.SpaceSequencer_SpaceSequencer_THIS_DEVICE)
	}
	return choices
}

// SetSpaceSequencer chooses, as the local owner, who orders the Space's edits.
func (r *SpaceResource) SetSpaceSequencer(
	ctx context.Context,
	req *s4wave_space.SetSpaceSequencerRequest,
) (*s4wave_space.SetSpaceSequencerResponse, error) {
	// Only a shared object whose owner can choose has a sequencer setting.
	so := r.space.GetSharedObject()
	host, ok := so.(sobject.SequencerHost)
	if !ok {
		return nil, errors.New("this Space has no sequencer setting")
	}

	// Resolve the chosen sequencer's peer ID.
	var peerID string
	switch choice := req.GetSequencer(); choice {
	case s4wave_space.SpaceSequencer_SpaceSequencer_MERGE:
	case s4wave_space.SpaceSequencer_SpaceSequencer_PROVIDER:
		ps, ok := so.(sobject.ProviderSequencer)
		if !ok {
			return nil, errors.New("this Space's provider cannot order edits")
		}
		var err error
		peerID, err = ps.GetProviderSequencer(ctx)
		if err != nil {
			return nil, err
		}
	case s4wave_space.SpaceSequencer_SpaceSequencer_THIS_DEVICE:
		if _, ok := so.(sobject.MainDevice); !ok {
			return nil, errors.New("this device cannot order this Space's edits")
		}
		peerID = so.GetPeerID().String()
	default:
		return nil, errors.Errorf("unsupported sequencer %v", choice)
	}

	// Appoint it, or agree to appoint it under group control.
	changed, err := host.SetSequencer(ctx, peerID)
	if errors.Is(err, sobject.ErrAwaitingGroup) {
		return &s4wave_space.SetSpaceSequencerResponse{AwaitingGroup: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &s4wave_space.SetSpaceSequencerResponse{Changed: changed}, nil
}

// SetSpaceBackfill chooses whether this device copies the whole World into its
// local store in the background.
func (r *SpaceResource) SetSpaceBackfill(
	ctx context.Context,
	req *s4wave_space.SetSpaceBackfillRequest,
) (*s4wave_space.SetSpaceBackfillResponse, error) {
	err := r.accessBackfill(ctx, func(ctx context.Context, engine space_world.BackfillEngine) error {
		return engine.SetBackfill(ctx, req.GetBackfill())
	})
	if err != nil {
		return nil, err
	}
	return &s4wave_space.SetSpaceBackfillResponse{}, nil
}

// WatchSpaceBackfill streams this device's backfill choice.
func (r *SpaceResource) WatchSpaceBackfill(
	req *s4wave_space.WatchSpaceBackfillRequest,
	strm s4wave_space.SRPCSpaceResourceService_WatchSpaceBackfillStream,
) error {
	// Send the choice, then each change. A replaced engine sends its
	// successor's choice.
	return r.accessBackfill(strm.Context(), func(ctx context.Context, engine space_world.BackfillEngine) error {
		choice := engine.GetBackfill()
		backfill := choice.GetValue()
		for {
			if err := strm.Send(&s4wave_space.SpaceBackfillState{Backfill: backfill}); err != nil {
				return err
			}
			var err error
			backfill, err = choice.WaitValueChange(ctx, backfill, nil)
			if err != nil {
				return err
			}
		}
	})
}

// accessBackfill calls cb with the engine serving this Space's World. Only a
// shared object World keeps a backfill choice.
func (r *SpaceResource) accessBackfill(
	ctx context.Context,
	cb func(ctx context.Context, engine space_world.BackfillEngine) error,
) error {
	return world.AccessEngine(ctx, r.space.GetWorldEngine(), func(ctx context.Context, eng world.Engine) error {
		engine, ok := eng.(space_world.BackfillEngine)
		if !ok {
			return errors.New("this Space's World cannot be backfilled")
		}
		return cb(ctx, engine)
	})
}

// SetSpaceControl chooses who controls the Space. An owner hands control to
// the group at once. Under group control the viewer agrees to the change and
// the group decides it.
func (r *SpaceResource) SetSpaceControl(
	ctx context.Context,
	req *s4wave_space.SetSpaceControlRequest,
) (*s4wave_space.SetSpaceControlResponse, error) {
	// Only a shared object whose peer can change its control has the setting.
	host, ok := r.space.GetSharedObject().(sobject.ControlHost)
	if !ok {
		return nil, errors.New("this Space has no control setting")
	}

	// Resolve the choice.
	var control sobject.SOControl
	switch choice := req.GetControl(); choice {
	case s4wave_space.SpaceControl_SpaceControl_OWNER:
		control = sobject.SOControl_SO_CONTROL_OWNER
	case s4wave_space.SpaceControl_SpaceControl_GROUP:
		control = sobject.SOControl_SO_CONTROL_GROUP
	default:
		return nil, errors.Errorf("unsupported control %v", choice)
	}

	// Change it, or agree to change it under group control.
	err := host.SetControl(ctx, control)
	if errors.Is(err, sobject.ErrAwaitingGroup) {
		return &s4wave_space.SetSpaceControlResponse{AwaitingGroup: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &s4wave_space.SetSpaceControlResponse{}, nil
}

// SetSpaceRoster drops, as the local owner, exactly the listed writers from
// the trimming roster, or agrees to under group control.
func (r *SpaceResource) SetSpaceRoster(
	ctx context.Context,
	req *s4wave_space.SetSpaceRosterRequest,
) (*s4wave_space.SetSpaceRosterResponse, error) {
	// Only a shared object whose owner signs roster changes has a roster.
	host, ok := r.space.GetSharedObject().(sobject.RosterHost)
	if !ok {
		return nil, errors.New("this Space has no trimming roster")
	}

	// Drop the writers, or agree to drop them under group control.
	changed, err := host.SetRosterDropped(ctx, req.GetDroppedPeerIds())
	if errors.Is(err, sobject.ErrAwaitingGroup) {
		return &s4wave_space.SetSpaceRosterResponse{AwaitingGroup: true}, nil
	}
	if err != nil {
		return nil, err
	}
	return &s4wave_space.SetSpaceRosterResponse{Changed: changed}, nil
}

// ApproveSpaceChange agrees, as a voter, to a change another voter asked the
// group for.
func (r *SpaceResource) ApproveSpaceChange(
	ctx context.Context,
	req *s4wave_space.ApproveSpaceChangeRequest,
) (*s4wave_space.ApproveSpaceChangeResponse, error) {
	host, ok := r.space.GetSharedObject().(sobject.ControlHost)
	if !ok {
		return nil, errors.New("this Space has no group to agree with")
	}
	if err := host.ApproveConfigChange(ctx, req.GetHash()); err != nil {
		return nil, err
	}
	return &s4wave_space.ApproveSpaceChangeResponse{}, nil
}

// buildTransformInfo extracts redacted transform info from the shared object
// state snapshot. Returns nil when there is no snapshot yet.
func (r *SpaceResource) buildTransformInfo(ctx context.Context, snap sobject.SharedObjectStateSnapshot) *s4wave_space.TransformInfo {
	if snap == nil {
		return nil
	}
	info, err := snap.GetTransformInfo(ctx)
	if err != nil || info == nil {
		return nil
	}
	return r.transformInfoToProto(info)
}

// transformInfoToProto converts a sobject.TransformInfo to the proto message.
func (r *SpaceResource) transformInfoToProto(info *sobject.TransformInfo) *s4wave_space.TransformInfo {
	return &s4wave_space.TransformInfo{
		Steps:      info.Steps,
		GrantCount: info.GrantCount,
	}
}

// accessMailboxProviderAccount returns the provider account backing mailbox cache state.
func (r *SpaceResource) accessMailboxProviderAccount(
	ctx context.Context,
) (*provider_spacewave.ProviderAccount, func(), error) {
	// Inspect the SharedObject provider before accessing its account.
	ref := r.space.GetSharedObjectRef().GetProviderResourceRef()
	if ref.GetProviderId() != "spacewave" {
		return nil, nil, nil
	}

	// Access the provider account for a Spacewave-backed SharedObject.
	provAcc, relProvAcc, err := provider.ExAccessProviderAccount(
		ctx,
		r.b,
		ref.GetProviderId(),
		ref.GetProviderAccountId(),
		false,
		nil,
	)
	if err != nil {
		return nil, nil, err
	}

	// Keep the Spacewave provider account and release unsupported providers.
	swAcc, ok := provAcc.(*provider_spacewave.ProviderAccount)
	if !ok {
		relProvAcc.Release()
		return nil, nil, nil
	}
	return swAcc, relProvAcc.Release, nil
}

// AccessWorld accesses the World associated with the space.
func (r *SpaceResource) AccessWorld(
	ctx context.Context,
	req *s4wave_space.AccessWorldRequest,
) (*s4wave_space.AccessWorldResponse, error) {
	// Resolve the caller resource context before publishing an Engine capability.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Attach the plugin write guard for any stamped caller outside the host set.
	var opts []resource_world.WorldStateResourceOption
	if caller := bldr_plugin.PluginCallerFromContext(ctx); caller != nil && !caller.GetHostSet() {
		opts = append(opts, resource_world.WithWriteGuard(space_world_optypes.NewPluginWriteGuard(caller.GetPluginId())))
	}

	// Create an Engine resource with this Space session authority.
	worldResource, err := r.NewWorldEngineResource(opts...)
	if err != nil {
		return nil, err
	}

	// Attach the Engine resource to the caller and close it if attachment fails.
	id, err := resourceCtx.AddResourceValue(worldResource.GetMux(), worldResource, worldResource.Close)
	if err != nil {
		worldResource.Close()
		return nil, err
	}

	return &s4wave_space.AccessWorldResponse{ResourceId: id}, nil
}

// NewWorldEngineResource carries this mounted Space's session authority into an
// Engine capability. The receiving Resource connection owns the capability.
// opts add to the session's options, such as a plugin's write guard.
func (r *SpaceResource) NewWorldEngineResource(opts ...resource_world.WorldStateResourceOption) (*resource_world.EngineResource, error) {
	// Decode the mounted session peer ID for the new World engine capability.
	sessionPeerID := peer.ID("")
	if r.sessionPeerID != "" {
		var err error
		sessionPeerID, err = peer.IDB58Decode(r.sessionPeerID)
		if err != nil {
			return nil, err
		}
	}

	// Build the Space lookup operation and engine metadata for the capability.
	lookupOp := space_world_optypes.BuildSpaceLookupOp(r.b, r.le, r.space.GetWorldEngineID())
	engineInfo := &s4wave_world.EngineInfo{
		EngineId: r.space.GetWorldEngineID(),
		BucketId: r.space.GetWorldEngineBucketID(),
	}
	sessionOpts := append([]resource_world.WorldStateResourceOption{
		resource_world.WithSessionPeerID(sessionPeerID),
		resource_world.WithSpaceID(r.GetSpaceID()),
		resource_world.WithCallerParticipantLookup(func(ctx context.Context, caller peer.ID) (*sobject.SOParticipantConfig, error) {
			// Resolve caller identity from the mounted SharedObject's accepted
			// config. The mounting session acts through the SharedObject's
			// own peer, which a local Space keeps apart from the session peer.
			sharedObject := r.space.GetSharedObject()
			if sharedObject == nil {
				return nil, nil
			}
			if caller == sessionPeerID {
				caller = sharedObject.GetPeerID()
			}
			state, err := sharedObject.GetSharedObjectState(ctx)
			if err != nil {
				return nil, err
			}
			return state.GetParticipantConfigForPeer(ctx, caller.String())
		}),
	}, opts...)
	return resource_world.NewMount(r.le, r.b, lookupOp, sessionOpts...).NewEngineResource(r.space.GetWorldEngine(), engineInfo), nil
}

// MountSpaceContents mounts the shared plugin runtime of the space and returns a
// sub-resource for monitoring plugin status. Mounts of the same Space share one
// runtime, which stops after the last mount is released.
func (r *SpaceResource) MountSpaceContents(
	ctx context.Context,
	req *s4wave_space.MountSpaceContentsRequest,
) (*s4wave_space.MountSpaceContentsResponse, error) {
	// Find the caller's resource client.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		r.le.WithError(err).Info("failed to mount space contents: missing client context")
		return nil, err
	}

	// Acquire the shared runtime.
	conf, runtime, runtimeRef, err := r.AcquireContentsRuntime(ctx)
	if err != nil {
		r.le.WithError(err).Info("failed to mount space contents: could not start runtime")
		return nil, err
	}

	// Serve the contents resource, which holds the runtime until released.
	contentsResource := NewSpaceContentsResource(
		r.le.WithField("space-id", r.space.GetSharedObjectRef().GetProviderResourceRef().GetId()),
		r.b,
		r.space.GetWorldEngine(),
		conf.GetSpaceId(),
		conf.GetEngineId(),
		runtime,
		runtimeRef,
	)
	id, err := resourceCtx.AddResource(contentsResource.GetMux(), contentsResource.Release)
	if err != nil {
		contentsResource.Release()
		r.le.WithError(err).Info("failed to mount space contents: could not add resource")
		return nil, err
	}
	r.le.
		WithField("space-id", r.space.GetSharedObjectRef().GetProviderResourceRef().GetId()).
		WithField("resource-id", id).
		Debug("mounted space contents")
	return &s4wave_space.MountSpaceContentsResponse{ResourceId: id}, nil
}

// AcquireContentsRuntime acquires the shared plugin runtime of the Space.
//
// Every holder acquiring it through a SpaceResource with the same settings
// shares one runtime, which stops after the last reference is released.
// AcquireContentsRuntime returns before the runtime's startup completes,
// because startup may need document-owned plugin-host locks while applying
// forwarded block-store config.
func (r *SpaceResource) AcquireContentsRuntime(ctx context.Context) (
	*plugin_space.Config,
	*plugin_space_runtime.Controller,
	directive.Reference,
	error,
) {
	// Start or join the runtime keyed by the shared config.
	conf := r.contentsRuntimeConfig(ctx)
	runtime, runtimeRef, err := plugin_space_runtime.StartControllerWithConfig(
		ctx,
		r.b,
		&plugin_space_runtime.Config{Space: conf, AppPluginIds: r.appPluginIDs},
	)
	if err != nil {
		return nil, nil, nil, err
	}

	// Report process binding changes to the Resource root's watches.
	if r.bindingRegistry != nil {
		runtime.SetBindingRegistry(r.bindingRegistry)
	}
	if r.accountPlugins == nil {
		return conf, runtime, runtimeRef, nil
	}

	// Follow the account plugin list while this holder keeps the runtime.
	followCtx, followCancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		err := r.accountPlugins(followCtx, runtime.SetAccountPluginIDs)
		if err != nil && followCtx.Err() == nil {
			r.le.WithError(err).Warn("stopped following account plugins")
		}
	}()
	return conf, runtime, &runtimeHold{ref: runtimeRef, cancel: followCancel}, nil
}

// runtimeHold is a contents runtime reference that also follows the account
// plugin list.
type runtimeHold struct {
	ref    directive.Reference
	cancel context.CancelFunc
}

// Release stops following the account plugin list and releases the runtime.
func (h *runtimeHold) Release() {
	h.cancel()
	h.ref.Release()
}

// contentsRuntimeConfig builds the plugin/space config shared by every contents
// mount of the Space.
func (r *SpaceResource) contentsRuntimeConfig(ctx context.Context) *plugin_space.Config {
	// The Space resource runs inside a plugin host. Cloud block store
	// forwarding registers under that host's plugin service prefix. Without a
	// host plugin ID, skip forwarding rather than registering under a guessed
	// prefix.
	hostPluginID := r.resolveHostPluginID(ctx)
	worldBucketID := r.space.GetWorldEngineBucketID()
	if hostPluginID == "" {
		worldBucketID = ""
	}
	return &plugin_space.Config{
		SpaceId:       space.SpaceEngineId(r.space.GetSharedObjectRef()),
		VolumeId:      bldr_plugin.PluginVolumeID,
		ObjectStoreId: "platform-account",
		EngineId:      r.space.GetWorldEngineID(),
		SessionPeerId: r.sessionPeerID,
		WorldBucketId: worldBucketID,
		HostPluginId:  hostPluginID,
		HostStorageId: storage.GetHostStorageID(ctx),
	}
}

// loadSharingMailbox reads the pending mailbox entries of soID. When the read
// fails it returns the entries the mailbox already holds.
func loadSharingMailbox(ctx context.Context, le *logrus.Entry, invites *mailbox.Mailbox, soID string) []*sharingstate.MailboxEntry {
	entries, err := invites.Pending(ctx, soID)
	if err != nil {
		le.WithError(err).Warn("failed to read the Space's mailbox")
		entries = invites.Snapshot(soID)
	}
	return sharingMailboxEntriesFromProto(entries)
}

// bridgeSharingMailbox copies the pending mailbox entries of soID into state on
// every mailbox change until ctx ends.
func bridgeSharingMailbox(
	ctx context.Context,
	state *sharingstate.State,
	invites *mailbox.Mailbox,
	soID string,
) {
	for {
		// Take the wait channel before reading the entries.
		waitCh := invites.Changed()

		// Copy the current entries into the sharing state.
		state.SetMailboxEntries(sharingMailboxEntriesFromProto(invites.Snapshot(soID)))

		// Wait for the next mailbox change.
		select {
		case <-ctx.Done():
			return
		case <-waitCh:
		}
	}
}

// sharingStateToProto converts the sharing state to its wire form, with the
// sequencers an owner can appoint and whether the shared object's control can
// change.
func sharingStateToProto(
	state *sharingstate.SharingState,
	choices []s4wave_space.SpaceSequencer,
	controlHost bool,
) *s4wave_space.SpaceSharingState {
	// No sharing state projects to none.
	if state == nil {
		return nil
	}

	// Under group control a voter asks for changes. Otherwise an owner
	// makes them.
	group := state.Control == sobject.SOControl_SO_CONTROL_GROUP
	canVote := state.ViewerWeight != 0
	control := s4wave_space.SpaceControl_SpaceControl_OWNER
	canSetControl := state.CanManage
	var quorum uint64
	if group {
		canSetControl = canVote
		control = s4wave_space.SpaceControl_SpaceControl_GROUP
		quorum = state.TotalWeight*2/3 + 1
	}
	changes := make([]*s4wave_space.SpaceGroupChange, 0, len(state.Agreements))
	for _, a := range state.Agreements {
		changes = append(changes, sharingGroupChange(state, a, choices))
	}

	return &s4wave_space.SpaceSharingState{
		Participants:     state.Participants,
		Invites:          state.Invites,
		MailboxEntries:   sharingMailboxEntriesToProto(state.MailboxEntries),
		JoinRequests:     state.JoinRequests,
		ViewerRole:       state.ViewerRole,
		CanManage:        state.CanManage,
		ParticipantInfo:  sharingParticipantInfoToProto(state.ParticipantInfo),
		ConfigChainHash:  state.ConfigChainHash,
		ConfigChainSeqno: state.ConfigChainSeqno,
		ViewerPeerId:     state.ViewerPeerID,
		DeparturePending: state.DeparturePending,
		Sequencer:        sharingSequencer(state, state.SequencerPeerID, choices),
		SequencerPeerId:  state.SequencerPeerID,
		SequencerChoices: choices,
		Control:          control,
		CanVote:          canVote,
		CanSetControl:    controlHost && canSetControl,
		TotalWeight:      state.TotalWeight,
		QuorumWeight:     quorum,
		GroupChanges:     changes,
	}
}

// sharingGroupChange describes an agreed change by what it does to the held
// config: the peers it admits or removes, the rights of those that stay, the
// control, the sequencer and the recovery envelope.
func sharingGroupChange(
	state *sharingstate.SharingState,
	a *sobject.ControlAgreement,
	choices []s4wave_space.SpaceSequencer,
) *s4wave_space.SpaceGroupChange {
	// Compare the participants before and after.
	next := a.Change.GetConfig()
	hasPeer := func(ps []*sobject.SOParticipantConfig, peerID string) bool {
		return slices.ContainsFunc(ps, func(p *sobject.SOParticipantConfig) bool { return p.GetPeerId() == peerID })
	}
	var added, removed []string
	for _, p := range next.GetParticipants() {
		if !hasPeer(state.Participants, p.GetPeerId()) {
			added = append(added, p.GetPeerId())
		}
	}
	for _, p := range state.Participants {
		if !hasPeer(next.GetParticipants(), p.GetPeerId()) {
			removed = append(removed, p.GetPeerId())
		}
	}

	// Compare the rights of the peers that stay. Weights count only while the
	// group votes.
	changesRights := false
	for _, p := range next.GetParticipants() {
		for _, held := range state.Participants {
			if held.GetPeerId() == p.GetPeerId() && (held.GetRole() != p.GetRole() ||
				next.IsGroupControl() && held.GetVotingWeight() != p.GetVotingWeight()) {
				changesRights = true
			}
		}
	}

	// Describe the control and the sequencer after the change.
	control := s4wave_space.SpaceControl_SpaceControl_OWNER
	if next.IsGroupControl() {
		control = s4wave_space.SpaceControl_SpaceControl_GROUP
	}
	return &s4wave_space.SpaceGroupChange{
		Hash:             a.Hash,
		ChangeType:       a.Change.GetChangeType(),
		AddedPeerIds:     added,
		RemovedPeerIds:   removed,
		Control:          control,
		Sequencer:        sharingSequencer(state, next.GetSequencer().GetPeerId(), choices),
		Weight:           a.Weight,
		ViewerAgreed:     slices.Contains(a.Voters, state.ViewerPeerID),
		ChangesRights:    changesRights,
		ReplacesRecovery: !next.GetQuorumRecovery().EqualVT(state.Recovery),
	}
}

// sharingSequencer classifies the sequencer peerID for the viewer. A
// sequencer that is not a participant is the provider's when the provider can
// sequence, and otherwise a device that has left.
func sharingSequencer(
	state *sharingstate.SharingState,
	peerID string,
	choices []s4wave_space.SpaceSequencer,
) s4wave_space.SpaceSequencer {
	switch {
	case peerID == "":
		return s4wave_space.SpaceSequencer_SpaceSequencer_MERGE
	case peerID == state.ViewerPeerID:
		return s4wave_space.SpaceSequencer_SpaceSequencer_THIS_DEVICE
	case slices.ContainsFunc(state.Participants, func(p *sobject.SOParticipantConfig) bool {
		return p.GetPeerId() == peerID
	}):
		return s4wave_space.SpaceSequencer_SpaceSequencer_OTHER_DEVICE
	case slices.Contains(choices, s4wave_space.SpaceSequencer_SpaceSequencer_PROVIDER):
		return s4wave_space.SpaceSequencer_SpaceSequencer_PROVIDER
	default:
		return s4wave_space.SpaceSequencer_SpaceSequencer_OTHER_DEVICE
	}
}

// sharingMailboxEntriesFromProto converts provider mailbox entries to sharing
// state entries.
func sharingMailboxEntriesFromProto(
	entries []*api.MailboxEntry,
) []*sharingstate.MailboxEntry {
	if len(entries) == 0 {
		return nil
	}
	out := make([]*sharingstate.MailboxEntry, 0, len(entries))
	for _, entry := range entries {
		out = append(out, &sharingstate.MailboxEntry{
			ID:        entry.GetId(),
			InviteID:  entry.GetInviteId(),
			PeerID:    entry.GetPeerId(),
			Status:    entry.GetStatus(),
			CreatedAt: entry.GetCreatedAt(),
			AccountID: entry.GetAccountId(),
			EntityID:  entry.GetEntityId(),
		})
	}
	return out
}

// sharingMailboxEntriesToProto converts sharing state mailbox entries to their
// provider wire form.
func sharingMailboxEntriesToProto(
	entries []*sharingstate.MailboxEntry,
) []*s4wave_provider_spacewave.MailboxEntryInfo {
	if len(entries) == 0 {
		return nil
	}
	out := make([]*s4wave_provider_spacewave.MailboxEntryInfo, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			out = append(out, nil)
			continue
		}
		out = append(out, &s4wave_provider_spacewave.MailboxEntryInfo{
			Id:        entry.ID,
			InviteId:  entry.InviteID,
			PeerId:    entry.PeerID,
			Status:    entry.Status,
			CreatedAt: entry.CreatedAt,
			AccountId: entry.AccountID,
			EntityId:  entry.EntityID,
		})
	}
	return out
}

// sharingParticipantInfoToProto converts sharing participants to their wire
// form.
func sharingParticipantInfoToProto(
	info []*sharingstate.ParticipantInfo,
) []*s4wave_space.SpaceParticipantInfo {
	if len(info) == 0 {
		return nil
	}
	out := make([]*s4wave_space.SpaceParticipantInfo, 0, len(info))
	for _, row := range info {
		if row == nil {
			out = append(out, nil)
			continue
		}
		out = append(out, &s4wave_space.SpaceParticipantInfo{
			AccountId:       row.AccountID,
			EntityId:        row.EntityID,
			PeerIds:         row.PeerIDs,
			Role:            row.Role,
			IsSelf:          row.IsSelf,
			AccountDisputed: row.AccountDisputed,
		})
	}
	return out
}

// loadSharingParticipantPresentationState loads the account and organization
// identity used to present Space participants. It returns a partial state when
// metadata is unavailable.
func loadSharingParticipantPresentationState(
	ctx context.Context,
	le *logrus.Entry,
	swAcc *provider_spacewave.ProviderAccount,
	soID string,
) *sharingstate.ParticipantPresentation {
	// Start with an empty participant-presentation state for unsupported providers.
	state := &sharingstate.ParticipantPresentation{}
	if swAcc == nil {
		return state
	}

	// Copy the current account and entity identities into the presentation state.
	if accountState := swAcc.AccountStateSnapshot(); accountState != nil {
		state.SelfAccountID = accountState.GetAccountId()
		state.SelfEntityID = accountState.GetEntityId()
	}

	// Return the account identity when no SharedObject can supply organization data.
	if soID == "" {
		return state
	}

	// Label the members of the organization that owns the SharedObject.
	state.AccountLabels = loadOrganizationLabels(ctx, le, swAcc, swAcc.Organizations(), soID)
	return state
}

// loadOrganizationLabels returns the entity name of each member of the
// organization that owns a SharedObject, by account ID. It returns nil when no
// organization owns it or its members cannot be read.
func loadOrganizationLabels(
	ctx context.Context,
	le *logrus.Entry,
	swAcc *provider_spacewave.ProviderAccount,
	orgs *organizations.Organizations,
	soID string,
) map[string]string {
	// Resolve the organization from the loaded list or the SharedObject metadata.
	orgID, ok := orgs.OwnerOf(soID)
	if !ok {
		meta, err := swAcc.GetSharedObjectMetadata(ctx, soID)
		if err != nil {
			le.WithError(err).WithField("so-id", soID).Warn("failed to load space metadata for participant presentation")
			return nil
		}
		if meta.GetOwnerType() != sobject.OwnerTypeOrganization || meta.GetOwnerId() == "" {
			return nil
		}
		orgID = meta.GetOwnerId()
	}

	// Read its members.
	org, err := orgs.Snapshot(ctx, orgID)
	if err != nil {
		le.WithError(err).WithField("org-id", orgID).Warn("failed to load organization snapshot for participant presentation")
		return nil
	}

	// Label the members with complete identities.
	labels := make(map[string]string, len(org.Info.GetMembers()))
	for _, member := range org.Info.GetMembers() {
		if member.GetSubjectId() != "" && member.GetEntityId() != "" {
			labels[member.GetSubjectId()] = member.GetEntityId()
		}
	}
	return labels
}

// SetAppPluginIDs supplies application composition before the resource is published.
func (r *SpaceResource) SetAppPluginIDs(ids []string) {
	r.appPluginIDs = slices.Clone(ids)
}

// SetSessionKeyBundle supplies the key bundle the mounted Session's peer ID
// hashes, or nil when it has none, before the resource is published.
func (r *SpaceResource) SetSessionKeyBundle(bundle *peer.PeerKeyBundle) {
	r.sessionKeyBundle = bundle
}

// _ is a type assertion
var _ s4wave_space.SRPCSpaceResourceServiceServer = (*SpaceResource)(nil)
