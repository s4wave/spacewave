package resource_session

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/ulid"
	b58 "github.com/mr-tron/base58/base58"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_state "github.com/s4wave/spacewave/bldr/resource/state"
	"github.com/s4wave/spacewave/core/cdn"
	process_binding "github.com/s4wave/spacewave/core/plugin/process"
	provider "github.com/s4wave/spacewave/core/provider"
	provider_local "github.com/s4wave/spacewave/core/provider/local"
	provider_spacewave "github.com/s4wave/spacewave/core/provider/spacewave"
	api "github.com/s4wave/spacewave/core/provider/spacewave/api"
	"github.com/s4wave/spacewave/core/resource/session/mountedresource"
	"github.com/s4wave/spacewave/core/resource/session/status"
	resource_sobject "github.com/s4wave/spacewave/core/resource/sobject"
	resource_space "github.com/s4wave/spacewave/core/resource/space"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	"github.com/s4wave/spacewave/core/space"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/volume"
	"github.com/s4wave/spacewave/db/world"
	bifrost_crypto "github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/transport/wifiaware"
	"github.com/s4wave/spacewave/net/util/confparse"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
	s4wave_status "github.com/s4wave/spacewave/sdk/status"
	"github.com/sirupsen/logrus"
)

// SessionResource wraps a core session for resource access.
//
// The lifecycle context ctx scopes any background work owned by this
// resource. It is canceled by Close when the mount is released.
type SessionResource struct {
	// le provides diagnostics for this resource.
	le *logrus.Entry
	// b resolves the resource's native dependencies.
	b bus.Bus
	// mux dispatches calls to the mounted Session services.
	mux srpc.Invoker
	// session supplies the borrowed native Session authority.
	session session.Session
	// hostPluginID identifies the plugin serving this resource root.
	hostPluginID string
	// appPluginIDs is the immutable application declaration supplied before publication.
	appPluginIDs []string
	// bindingRegistry carries binding change notifications from the Resource root.
	bindingRegistry *process_binding.BindingRegistry
	// transferMgr tracks transfers started through this resource.
	transferMgr transferManager

	// ctx is the lifecycle context for background work owned by this
	// resource. Canceled by Close.
	ctx context.Context
	// ctxCancel ends background work when Close releases the resource.
	ctxCancel context.CancelFunc

	// localPairingMu guards localPairing.
	localPairingMu sync.Mutex
	// localPairing retains the current local pairing exchange.
	localPairing *localPairingState

	// nearbyMu guards wifiAwareDriver.
	nearbyMu sync.Mutex
	// wifiAwareDriver optionally overrides the Wi-Fi Aware driver for nearby pairing.
	wifiAwareDriver wifiaware.Driver

	// cdnMtx guards cdnRootChangedRelease. The session no longer owns the
	// CDN SharedObject itself (that moved to core/resource/cdn.Registry).
	// The session only forwards cdn-root-changed notifications to the root
	// singleton via a hook set by the enclosing mount path.
	cdnMtx sync.Mutex
	// cdnRootChangedRelease releases the provider-level subscription that
	// forwards cdn-root-changed frames to the hook. nil when the session's
	// provider does not emit the event (e.g. local-only) or when no hook
	// has been wired.
	cdnRootChangedRelease func()
	// cdnLookup maps a shared object id to the process-scoped CDN-backed
	// SharedObject when the id corresponds to a registered CDN Space.
	// Returns nil for ids that are not CDN Spaces. The synthesized
	// SharedObjectMeta surfaces BodyType so downstream dispatch in
	// MountSharedObjectBody can route to the CDN pipeline. Wired from
	// the enclosing mount path to the root CDN registry so
	// MountSharedObject can return the anonymous CDN singleton without
	// going through the per-session SO list (the CDN Space is filtered
	// out of that list intentionally).
	cdnLookup func(sharedObjectID string) (sobject.SharedObject, *sobject.SharedObjectMeta)
	// swRes is the cloud session sub-resource when backed by Spacewave Cloud.
	swRes *SpacewaveSessionResource
}

// acceptedCloudInviteAccount refreshes discovery after accepting cloud admission.
type acceptedCloudInviteAccount interface {
	// RefreshSharedObjectList reloads the account's currently discoverable shared objects.
	RefreshSharedObjectList(context.Context) error
}

// NewSessionResource creates a new SessionResource.
func NewSessionResource(le *logrus.Entry, b bus.Bus, sess session.Session) *SessionResource {
	return NewSessionResourceWithHostPluginID(le, b, sess, "")
}

// NewSessionResourceWithHostPluginID creates a new SessionResource with the
// plugin id serving the resource root.
func NewSessionResourceWithHostPluginID(
	le *logrus.Entry,
	b bus.Bus,
	sess session.Session,
	hostPluginID string,
) *SessionResource {
	return NewSessionResourceWithHostPluginIDAndRecoveryStatus(
		le,
		b,
		sess,
		hostPluginID,
		nil,
		nil,
		nil,
	)
}

// NewSessionResourceWithHostPluginIDAndRecoveryStatus creates a new
// SessionResource with recovery status, binding notifications, and CDN lookup.
// cdnLookup returns (nil, nil) for IDs outside the process CDN registry.
func NewSessionResourceWithHostPluginIDAndRecoveryStatus(
	le *logrus.Entry,
	b bus.Bus,
	sess session.Session,
	hostPluginID string,
	recoveryStatusRegistry *status.RecoveryStatusRegistry,
	bindingRegistry *process_binding.BindingRegistry,
	cdnLookup func(sharedObjectID string) (sobject.SharedObject, *sobject.SharedObjectMeta),
) *SessionResource {
	// Initialize the Session resource context and its provider-independent identity.
	ctx, ctxCancel := context.WithCancel(context.Background())
	sessResource := &SessionResource{
		le:              le,
		b:               b,
		session:         sess,
		hostPluginID:    hostPluginID,
		bindingRegistry: bindingRegistry,
		cdnLookup:       cdnLookup,
		ctx:             ctx,
		ctxCancel:       ctxCancel,
	}

	// Create the recovery-status resource and register the core Session services.
	statusRes := status.NewStatusResourceWithSession(
		b,
		sess,
		recoveryStatusRegistry.GetSessionRecoveryStatusCtr(sess),
	)
	registrations := []func(srpc.Mux) error{
		func(mux srpc.Mux) error {
			return s4wave_session.SRPCRegisterSessionResourceService(mux, sessResource)
		},
		func(mux srpc.Mux) error {
			return s4wave_status.SRPCRegisterSystemStatusService(mux, statusRes)
		},
	}

	// Register provider-specific session services.
	if acc, ok := sess.GetProviderAccount().(*provider_spacewave.ProviderAccount); ok {
		sw := NewSpacewaveSessionResource(sessResource, le, b, sess, acc)
		sessResource.swRes = sw
		registrations = append(registrations, func(mux srpc.Mux) error {
			return s4wave_session.SRPCRegisterSpacewaveSessionResourceService(mux, sw)
		})
	}

	// Assemble the resource mux with services selected for the Session provider.
	sessResource.mux = resource_server.NewResourceMux(registrations...)
	return sessResource
}

// GetMux returns the rpc mux.
func (r *SessionResource) GetMux() srpc.Invoker {
	return r.mux
}

// Close releases resources owned by this SessionResource. Callers that
// wrap a SessionResource via resource_server.AddResource should invoke
// Close from the release callback so the lifecycle context is canceled
// and any provider-level subscriptions are released.
func (r *SessionResource) Close() {
	// Release the CDN subscription and cancel the Session resource lifecycle.
	r.cdnMtx.Lock()
	release := r.cdnRootChangedRelease
	r.cdnRootChangedRelease = nil
	r.cdnMtx.Unlock()
	if release != nil {
		release()
	}
	r.ctxCancel()
}

// SetCdnRootChangedHook wires a callback that fires when the session's
// provider account delivers a cdn-root-changed WS frame. Wired by the
// enclosing mount path to the root CdnInstance.Refresh() so pushes on the
// upstream CDN root wake up the process-scoped singleton.
//
// No-op when the session's provider is not spacewave (local-only never
// receives cdn-root-changed). Safe to call once per SessionResource. A
// second call releases the second subscription so one remains.
func (r *SessionResource) SetCdnRootChangedHook(hook func(spaceID string)) {
	// Bind one Cloud account root-change callback to this SessionResource.
	if hook == nil {
		return
	}
	acc, ok := r.session.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	if !ok {
		return
	}
	release := acc.RegisterCdnRootChangedCallback(hook)
	r.cdnMtx.Lock()
	if r.cdnRootChangedRelease != nil {
		r.cdnMtx.Unlock()
		release()
		return
	}
	r.cdnRootChangedRelease = release
	r.cdnMtx.Unlock()
}

// AccessStateAtom accesses a session-scoped state atom resource.
func (r *SessionResource) AccessStateAtom(
	ctx context.Context,
	req *s4wave_session.AccessSessionStateAtomRequest,
) (*s4wave_session.AccessSessionStateAtomResponse, error) {
	// Resolve the caller's resource context before allocating a state atom.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Select the requested state-atom store or the Session default.
	storeID := req.GetStoreId()
	if storeID == "" {
		storeID = resource_state.DefaultStateAtomStoreID
	}

	// Open the state-atom store owned by this Session.
	store, err := r.session.AccessStateAtomStore(ctx, storeID)
	if err != nil {
		return nil, err
	}

	// Expose the state-atom store as a caller-owned resource.
	stateResource := resource_state.NewStateAtomResource(store)
	id, err := resourceCtx.AddResource(stateResource.GetMux(), func() {})
	if err != nil {
		return nil, err
	}

	return &s4wave_session.AccessSessionStateAtomResponse{ResourceId: id}, nil
}

// GetSessionInfo returns information about this session.
// A Spacewave Cloud session reports its account username from the account
// state, which the provider caches across restarts. A local account signs
// Space operations with its volume peer, so its sessions report that peer
// as the signing peer.
func (r *SessionResource) GetSessionInfo(ctx context.Context, req *s4wave_session.GetSessionInfoRequest) (*s4wave_session.GetSessionInfoResponse, error) {
	// Build the base session identity response.
	resp := &s4wave_session.GetSessionInfoResponse{
		SessionRef:      r.session.GetSessionRef(),
		PeerId:          r.session.GetPeerId().String(),
		SigningPeerId:   r.session.GetPeerId().String(),
		CryptoInfo:      r.buildCryptoInfo(),
		NearbyTransport: r.probeNearbyTransportCapability(ctx),
	}

	// Populate provider capabilities and identity metadata through typed interfaces.
	provAcc := r.session.GetProviderAccount()
	if caps, ok := provAcc.(provider.CapabilitiesProvider); ok {
		resp.Capabilities = caps.GetProviderCapabilities()
	}
	if infoProv, ok := provAcc.(provider.SessionInfoProvider); ok {
		username, signingPeerID, err := infoProv.PopulateSessionInfo(ctx)
		if err != nil {
			return nil, err
		}
		if username != "" {
			resp.Username = username
		}
		if signingPeerID != "" {
			resp.SigningPeerId = signingPeerID
		}
	}
	return resp, nil
}

// buildCryptoInfo extracts cheap crypto identity from the session.
func (r *SessionResource) buildCryptoInfo() *s4wave_session.SessionCryptoInfo {
	// Prefer the unlocked session's public key (supports hash-based ML-DSA-65
	// peer IDs), falling back to legacy inline IDENTITY extraction when locked.
	info := &s4wave_session.SessionCryptoInfo{}
	var pubKey bifrost_crypto.PubKey
	if privKey := r.session.GetPrivKey(); privKey != nil {
		pubKey = privKey.GetPublic()
	} else {
		var err error
		pubKey, err = peer.ResolveSigningKey(nil, r.session.GetPeerId())
		if err != nil {
			return info
		}
	}

	// Record the public-key type and base58 representation in the response.
	info.KeyType = bifrost_crypto.KeyType_name[int32(pubKey.Type())]
	raw, err := pubKey.Raw()
	if err == nil {
		info.PublicKeyBase58 = b58.Encode(raw)
	}

	// Add the PEM public-key representation when serialization succeeds.
	pemData, err := confparse.MarshalPublicKeyPEM(pubKey)
	if err == nil {
		info.PublicKeyPem = string(pemData)
	}
	return info
}

// addSharedObjectResource mounts a SharedObject and transfers its release to the caller.
func (r *SessionResource) addSharedObjectResource(
	ctx context.Context,
	resourceCtx resource_server.ResourceClientContext,
	soRef *sobject.SharedObjectRef,
	meta *sobject.SharedObjectMeta,
) (*s4wave_session.MountSharedObjectResponse, error) {
	// Validate the SharedObject reference before mounting it.
	if err := soRef.Validate(); err != nil {
		return nil, err
	}

	// Mount the SharedObject and retain its release handle.
	mountedSo, mountedSoRef, err := sobject.ExMountSharedObject(ctx, r.session.GetBus(), soRef, false, nil)
	if err != nil {
		return nil, err
	}

	// Create the SharedObject resource and register its cleanup with the caller.
	soResource := resource_sobject.NewSharedObjectResourceWithHostPluginID(
		r.le,
		r.b,
		mountedSo,
		meta,
		soRef,
		r.session.GetPeerId().String(),
		r.hostPluginID,
		r.accountPluginSource(),
		r.bindingRegistry,
	)
	soResource.SetAppPluginIDs(r.appPluginIDs)
	id, err := resourceCtx.AddResource(soResource.GetMux(), mountedSoRef.Release)
	if err != nil {
		mountedSoRef.Release()
		return nil, err
	}

	return &s4wave_session.MountSharedObjectResponse{
		ResourceId:       id,
		SharedObjectMeta: meta,
		PeerId:           mountedSo.GetPeerID().String(),
		SharedObjectId:   mountedSo.GetSharedObjectID(),
		BlockStoreId:     mountedSo.GetBlockStore().GetID(),
		HashType:         mountedSo.GetBlockStore().GetHashType(),
	}, nil
}

// CreateSpace creates a new space within the ProviderAccount with the Session.
func (r *SessionResource) CreateSpace(ctx context.Context, req *s4wave_session.CreateSpaceRequest) (*s4wave_session.CreateSpaceResponse, error) {
	soRef, soMeta, err := r.createSpace(ctx, req)
	if err != nil {
		return nil, err
	}
	return r.mountSpaceResponse(ctx, soRef, soMeta)
}

// createSpace creates the Space SharedObject without mounting it.
func (r *SessionResource) createSpace(ctx context.Context, req *s4wave_session.CreateSpaceRequest) (*sobject.SharedObjectRef, *sobject.SharedObjectMeta, error) {
	// Build the requested Space metadata.
	soId := ulid.NewULID()
	soMeta, err := space.NewSharedObjectMeta(req.GetSpaceName())
	if err != nil {
		return nil, nil, err
	}

	// Resolve the shared-object provider feature.
	providerAcc := r.session.GetProviderAccount()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, providerAcc)
	if err != nil {
		return nil, nil, err
	}

	// Resolve the principal receiving ownership.
	ownerType := req.GetOwnerType()
	ownerID := req.GetOwnerId()
	if ownerType == "" && ownerID == "" {
		ownerType = sobject.OwnerTypeAccount
		ownerID = r.session.GetSessionRef().GetProviderResourceRef().GetProviderAccountId()
	}

	// Place the Space's blocks before its first write reaches them.
	placedID, err := r.placeNewSpaceBlockStore(ctx, soId, req)
	if err != nil {
		return nil, nil, err
	}

	// Create the shared object.
	soRef, err := soFeature.CreateSharedObject(ctx, soId, soMeta, ownerType, ownerID)
	if err != nil {
		if placedID != "" {
			r.releaseNewSpaceBlockStore(ctx, placedID)
		}
		return nil, nil, err
	}
	return soRef, soMeta, nil
}

// mountSpaceResponse publishes the mounted Space, its World and its SharedObject.
func (r *SessionResource) mountSpaceResponse(
	ctx context.Context,
	soRef *sobject.SharedObjectRef,
	soMeta *sobject.SharedObjectMeta,
) (*s4wave_session.CreateSpaceResponse, error) {
	// Resolve the provider feature and caller context needed to mount the Space.
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, r.session.GetProviderAccount())
	if err != nil {
		return nil, err
	}
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Mount the Space source and body, retaining both cleanup handles.
	mountedSource, releaseMountedSource, err := soFeature.MountSharedObject(ctx, soRef, nil)
	if err != nil {
		return nil, err
	}
	mountedSpace, spaceBodyRef, err := sobject.ExMountSharedObjectBody[space.SpaceSharedObjectBody](
		ctx,
		r.b,
		soRef,
		space.SpaceBodyType,
		mountedSource,
		false,
		nil,
	)
	if err != nil {
		releaseMountedSource()
		return nil, err
	}
	releaseMountedSpace := func() {
		spaceBodyRef.Release()
		releaseMountedSource()
	}

	// Register the mounted Space body and transfer cleanup to its resource.
	spaceResource := resource_space.NewSpaceResourceWithSessionPeerIDAndHostPluginID(
		r.le,
		r.b,
		mountedSpace.GetSharedObjectBody(),
		r.session.GetPeerId().String(),
		r.hostPluginID,
		r.accountPluginSource(),
		r.bindingRegistry,
	)
	spaceResource.SetAppPluginIDs(r.appPluginIDs)
	releaseOpPlugins := spaceResource.StartOpPluginLoader(ctx)
	releaseSpaceResource := func() {
		releaseOpPlugins()
		releaseMountedSpace()
	}
	spaceBodyID, err := mountedresource.Add(
		resourceCtx,
		spaceResource.GetMux(),
		spaceResource,
		releaseSpaceResource,
	)
	if err != nil {
		releaseSpaceResource()
		return nil, err
	}

	// Expose the mounted Space World to the caller.
	spaceWorld, err := spaceResource.AccessWorld(ctx, &s4wave_space.AccessWorldRequest{})
	if err != nil {
		resourceCtx.ReleaseResource(spaceBodyID)
		return nil, err
	}
	spaceWorldID := spaceWorld.GetResourceId()

	// Register the mounted SharedObject alongside its Space resources.
	mountedSharedObject, err := r.addSharedObjectResource(ctx, resourceCtx, soRef, soMeta)
	if err != nil {
		resourceCtx.ReleaseResource(spaceWorldID)
		resourceCtx.ReleaseResource(spaceBodyID)
		return nil, err
	}

	return &s4wave_session.CreateSpaceResponse{
		SharedObjectRef:            soRef,
		SharedObjectMeta:           soMeta,
		MountedSharedObject:        mountedSharedObject,
		SharedObjectBodyResourceId: spaceBodyID,
		SpaceWorldResourceId:       spaceWorldID,
	}, nil
}

// OpenFriendDM creates or mounts the one native friend DM for an accepted edge.
func (r *SessionResource) OpenFriendDM(
	ctx context.Context,
	targetAccountID string,
) (*s4wave_session.CreateSpaceResponse, error) {
	// Open the provider's friend-DM Space and mount it for the caller.
	providerAcc, ok := r.session.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	if !ok {
		return nil, errors.New("friend dm requires a spacewave provider account")
	}
	result, err := providerAcc.OpenFriendDM(ctx, targetAccountID)
	if err != nil {
		return nil, err
	}
	return r.mountSpaceResponse(
		ctx,
		result.SharedObjectRef,
		result.SharedObjectMeta,
	)
}

// WatchResourcesList returns the list of resources the session has access to.
func (r *SessionResource) WatchResourcesList(
	req *s4wave_session.WatchResourcesListRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchResourcesListStream,
) error {
	// Tie the resource-list watch to the caller's stream lifetime.
	ctx, ctxCancel := context.WithCancel(strm.Context())
	defer ctxCancel()

	// Resolve the Session provider's SharedObject interface.
	providerAcc := r.session.GetProviderAccount()
	soProvider, err := sobject.GetSharedObjectProviderAccountFeature(ctx, providerAcc)
	if err != nil {
		return err
	}

	// Open the watchable SharedObject list and retain its release callback.
	soListWatchable, relSoList, err := soProvider.AccessSharedObjectList(ctx, ctxCancel)
	if err != nil {
		return err
	}
	defer relSoList()

	// Send each list that differs from the last one sent, starting with an
	// empty list while the SharedObject list is uninitialized.
	var currentList []*space.SpaceSoListEntry
	objectTypes := make(map[string]string)
	var prev *s4wave_session.WatchResourcesListResponse
	send := func() error {
		resp := resourcesListResponse(currentList, objectTypes)
		if resp.EqualVT(prev) {
			return nil
		}
		prev = resp
		return strm.Send(resp)
	}
	if soListWatchable.GetValue() == nil {
		if err := send(); err != nil {
			return err
		}
	}

	// Prepare channels and generation state for resource-list projections.
	listCh := make(chan *sobject.SharedObjectList)
	listErrCh := make(chan error, 1)
	projectionCh := make(chan resourcesListProjectionEvent)
	workers := make(map[string]resourcesListProjectionWorker)
	var workerGeneration uint64

	// goroutinesBcast guards the running projection goroutine count so the
	// handler joins every worker before returning.
	var goroutinesBcast broadcast.Broadcast
	runningGoroutines := 0
	startGoroutine := func(run func()) {
		goroutinesBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			runningGoroutines++
			broadcast()
		})
		go func() {
			defer func() {
				goroutinesBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
					runningGoroutines--
					broadcast()
				})
			}()
			run()
		}()
	}
	awaitGoroutinesIdle := func() {
		for {
			var waitCh <-chan struct{}
			idle := false
			goroutinesBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
				if runningGoroutines != 0 {
					waitCh = getWaitCh()
					return
				}
				idle = true
			})
			if idle {
				return
			}
			<-waitCh
		}
	}

	// Forward each SharedObject list revision to the projection loop.
	startGoroutine(func() {
		var current *sobject.SharedObjectList
		for {
			next, err := soListWatchable.WaitValueChange(ctx, current, nil)
			if err != nil {
				select {
				case listErrCh <- err:
				case <-ctx.Done():
				}
				return
			}
			current = next
			select {
			case listCh <- next:
			case <-ctx.Done():
				return
			}
		}
	})
	defer func() {
		ctxCancel()
		for _, worker := range workers {
			worker.cancel()
		}
		awaitGoroutinesIdle()
	}()

	// Project each list revision and stream its current index ObjectTypes.
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case err := <-listErrCh:
			return err
		case soList := <-listCh:
			// Filter the list to its Spaces.
			list, err := space.FilterSharedObjectList(soList.GetSharedObjects(), func(ent *sobject.SharedObjectListEntry, err error) error {
				return nil
			})
			if err != nil {
				return err
			}
			currentList = filterOutCdnSpace(list)
			currentList = r.filterPinnedSpaces(ctx, currentList)

			// Start a projection for each added or changed Space and stop the
			// projections of the others, so a metadata change remounts nothing.
			if req.GetIncludeIndexObjectTypes() {
				refs := make(map[string]*sobject.SharedObjectRef, len(currentList))
				for _, entry := range currentList {
					ref := entry.GetEntry().GetRef()
					if id := ref.GetProviderResourceRef().GetId(); id != "" {
						refs[id] = ref
					}
				}
				for id, worker := range workers {
					if worker.ref.EqualVT(refs[id]) {
						continue
					}
					worker.cancel()
					delete(workers, id)
					if refs[id] == nil {
						delete(objectTypes, id)
					}
				}
				for id, ref := range refs {
					if _, ok := workers[id]; ok {
						continue
					}
					workerGeneration++
					workerGen := workerGeneration
					workerCtx, workerCancel := context.WithCancel(ctx)
					workers[id] = resourcesListProjectionWorker{
						ref:        ref,
						cancel:     workerCancel,
						generation: workerGen,
					}
					startGoroutine(func() {
						r.watchSpaceIndexObjectType(workerCtx, ref.CloneVT(), id, workerGen, projectionCh)
					})
				}
			}
			if err := send(); err != nil {
				return err
			}
		case projection := <-projectionCh:
			// Publish each current generation without waiting for other Spaces.
			if !projection.apply(workers, objectTypes) {
				continue
			}
			if err := send(); err != nil {
				return err
			}
		}
	}
}

// filterOutCdnSpace removes any SpaceSoListEntry whose block_store_id matches
// the well-known CDN Space. The anonymous CDN Space is reachable by ID via
// MountSharedObject(cdn.SpaceID()) and must never surface as an ordinary Space
// in enumerators like WatchResourcesList or GetTransferInventory.
func filterOutCdnSpace(list []*space.SpaceSoListEntry) []*space.SpaceSoListEntry {
	cdnID := cdn.SpaceID()
	out := list[:0]
	for _, ent := range list {
		if ent.GetEntry().GetRef().GetBlockStoreId() == cdnID {
			continue
		}
		out = append(out, ent)
	}
	return out
}

// resourcesListProjectionWorker retains one generation's cancellation boundary.
type resourcesListProjectionWorker struct {
	// ref is the SharedObject the worker projects.
	ref *sobject.SharedObjectRef
	// cancel stops this worker when the resource list replaces it.
	cancel context.CancelFunc
	// generation identifies output admitted from this worker.
	generation uint64
}

// watchSpaceIndexObjectType publishes durable type changes for one worker generation.
func (r *SessionResource) watchSpaceIndexObjectType(
	ctx context.Context,
	ref *sobject.SharedObjectRef,
	id string,
	generation uint64,
	events chan<- resourcesListProjectionEvent,
) {
	// Send one generation-scoped projection result unless the watch is canceled.
	sendProjection := func(objectType string) bool {
		select {
		case events <- resourcesListProjectionEvent{
			id:         id,
			generation: generation,
			objectType: objectType,
		}:
			return true
		case <-ctx.Done():
			return false
		}
	}

	// Mount the Space body with a live watch for its index projection.
	mountedSpace, mountedSpaceRef, err := space.ExMountSpaceSoBody(ctx, r.b, ref, true, nil)
	if err != nil {
		if !errors.Is(err, context.Canceled) {
			r.le.WithError(err).WithField("space-id", id).Warn("failed to project Space index ObjectType")
			sendProjection("")
		}
		return
	}

	// A pending readback does not prove the type is absent: the blocking
	// mount below reports the durable type as a later live update.
	if mountedSpace == nil {
		if !sendProjection("") {
			return
		}
		mountedSpace, mountedSpaceRef, err = space.ExMountSpaceSoBody(ctx, r.b, ref, false, nil)
		if err != nil {
			if !errors.Is(err, context.Canceled) {
				r.le.WithError(err).WithField("space-id", id).Warn("failed to project Space index ObjectType")
			}
			return
		}
	}
	defer mountedSpaceRef.Release()

	// Send the index ObjectType of the mounted Space World each time it
	// changes. The view reruns only when a commit touches what it read.
	ws := world.NewEngineWorldState(mountedSpace.GetSharedObjectBody().GetWorldEngine(), false)
	var previous string
	first := true
	err = world.WatchView(ctx, ws, func(ctx context.Context, ws world.WorldState) error {
		// Read the index ObjectType and send it only when it changed.
		objectType, err := space_world.LookupSpaceIndexObjectType(ctx, ws)
		if err != nil {
			return err
		}
		if !first && objectType == previous {
			return nil
		}
		if !sendProjection(objectType) {
			return context.Canceled
		}
		first, previous = false, objectType
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		r.le.WithError(err).WithField("space-id", id).Warn("failed to watch Space index ObjectType")
		if first {
			sendProjection("")
		}
	}
}

// resourcesListResponse lists the Spaces with their index ObjectTypes.
// It copies each entry, so a later response does not change an earlier one.
func resourcesListResponse(
	list []*space.SpaceSoListEntry,
	objectTypes map[string]string,
) *s4wave_session.WatchResourcesListResponse {
	spaces := make([]*space.SpaceSoListEntry, len(list))
	for i, entry := range list {
		spaces[i] = entry.CloneVT()
		spaces[i].IndexObjectType = objectTypes[entry.GetEntry().GetRef().GetProviderResourceRef().GetId()]
	}
	return &s4wave_session.WatchResourcesListResponse{SpacesList: spaces}
}

// MountSharedObject mounts a shared object within the session by ID.
func (r *SessionResource) MountSharedObject(
	ctx context.Context,
	req *s4wave_session.MountSharedObjectRequest,
) (response *s4wave_session.MountSharedObjectResponse, mountErr error) {
	// Refuse a pinned non-host caller mounting another Space before the health
	// defer so the refusal returns as an RPC error rather than a health payload.
	if err := r.checkPinnedSpaceID(ctx, req.GetSharedObjectId()); err != nil {
		return nil, err
	}

	// Carry domain health through the RPC response without interpreting its text.
	defer func() {
		if mountErr != nil && ctx.Err() == nil {
			response = &s4wave_session.MountSharedObjectResponse{
				Health: sobject.BuildSharedObjectHealthFromError(sobject.SharedObjectHealthLayer_SHARED_OBJECT_HEALTH_LAYER_SHARED_OBJECT, mountErr),
			}
			mountErr = nil
		}
	}()

	// Build the SharedObject's resource reference in the Session's account.
	sessionProviderResourceRef := r.session.GetSessionRef().GetProviderResourceRef()
	if err := sessionProviderResourceRef.Validate(); err != nil {
		return nil, err
	}
	soProviderResourceRef := sessionProviderResourceRef.CloneVT()
	soProviderResourceRef.Id = req.GetSharedObjectId()
	if err := soProviderResourceRef.Validate(); err != nil {
		return nil, err
	}

	// Find the caller's resource client.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// CDN-backed SharedObjects are owned by the process-scoped CDN
	// registry and intentionally do not appear in the per-session SO
	// list. Route mounts for those ids directly to the anonymous
	// singleton so the normal SharedObject/SharedObjectBody pipeline
	// can dispatch on body_type downstream.
	if r.cdnLookup != nil {
		if cdnSO, meta := r.cdnLookup(req.GetSharedObjectId()); cdnSO != nil {
			return r.mountCdnSharedObject(resourceCtx, soProviderResourceRef, cdnSO, meta)
		}
	}

	// Find the shared object in the session list of shared objects.
	providerAcc := r.session.GetProviderAccount()
	soProvider, err := sobject.GetSharedObjectProviderAccountFeature(ctx, providerAcc)
	if err != nil {
		return nil, err
	}

	// Look up the SharedObject's list entry.
	soListCtr, relSoListCtr, err := soProvider.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer relSoListCtr()
	soListEntry, err := lookupMountSharedObjectListEntry(
		ctx,
		soProvider,
		soListCtr,
		req.GetSharedObjectId(),
	)
	if err != nil {
		return nil, err
	}
	if soListEntry == nil {
		return nil, sobject.ErrSharedObjectNotFound
	}

	// Serve the SharedObject resource.
	soRef := &sobject.SharedObjectRef{
		ProviderResourceRef: soProviderResourceRef,
		BlockStoreId:        soListEntry.GetRef().GetBlockStoreId(),
	}
	if err := soRef.Validate(); err != nil {
		return nil, err
	}
	return r.addSharedObjectResource(ctx, resourceCtx, soRef, soListEntry.GetMeta())
}

// mountCdnSharedObject publishes the process-scoped CDN SharedObject as a
// SharedObjectResource on the caller's resource client. The CDN singleton
// is owned by the root CDN registry and lives for the lifetime of the
// process, so the release callback is a no-op.
func (r *SessionResource) mountCdnSharedObject(
	resourceCtx resource_server.ResourceClientContext,
	soProviderResourceRef *provider.ProviderResourceRef,
	cdnSO sobject.SharedObject,
	meta *sobject.SharedObjectMeta,
) (*s4wave_session.MountSharedObjectResponse, error) {
	// Build and validate the CDN SharedObject reference for this Session.
	bs := cdnSO.GetBlockStore()
	soRef := &sobject.SharedObjectRef{
		ProviderResourceRef: soProviderResourceRef,
		BlockStoreId:        bs.GetID(),
	}
	if err := soRef.Validate(); err != nil {
		return nil, err
	}

	// Publish the process-owned CDN SharedObject through the caller's resource mux.
	soResource := resource_sobject.NewSharedObjectResourceWithHostPluginID(
		r.le,
		r.b,
		cdnSO,
		meta,
		soRef,
		r.session.GetPeerId().String(),
		r.hostPluginID,
		r.accountPluginSource(),
		r.bindingRegistry,
	)
	soResource.SetAppPluginIDs(r.appPluginIDs)
	id, err := resourceCtx.AddResource(soResource.GetMux(), func() {})
	if err != nil {
		return nil, err
	}

	return &s4wave_session.MountSharedObjectResponse{
		ResourceId:       id,
		SharedObjectMeta: meta,
		PeerId:           cdnSO.GetPeerID().String(),
		SharedObjectId:   cdnSO.GetSharedObjectID(),
		BlockStoreId:     bs.GetID(),
		HashType:         bs.GetHashType(),
	}, nil
}

// DeleteSpace deletes a space within the ProviderAccount.
func (r *SessionResource) DeleteSpace(ctx context.Context, req *s4wave_session.DeleteSpaceRequest) (*s4wave_session.DeleteSpaceResponse, error) {
	// Require a Space identifier before deleting provider state.
	soID := req.GetSharedObjectId()
	if soID == "" {
		return nil, errors.New("shared_object_id is required")
	}

	// Resolve the Session provider before deleting its SharedObject.
	providerAcc := r.session.GetProviderAccount()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, providerAcc)
	if err != nil {
		return nil, err
	}

	// Delete the requested SharedObject through its provider feature.
	if err := soFeature.DeleteSharedObject(ctx, soID); err != nil {
		return nil, err
	}

	return &s4wave_session.DeleteSpaceResponse{}, nil
}

// LeaveSpace removes the caller from a Space through its provider: the calling
// device and local storage identities of a local Space, or the account of a
// cloud Space.
func (r *SessionResource) LeaveSpace(ctx context.Context, req *s4wave_session.LeaveSpaceRequest) (*s4wave_session.LeaveSpaceResponse, error) {
	// Only a mounted, unlocked Session can produce the departure proofs.
	if req.GetSharedObjectId() == "" {
		return nil, errors.New("shared_object_id is required")
	}
	key := r.session.GetPrivKey()
	if key == nil {
		return nil, errors.New("session is locked")
	}

	// The provider owns both the remote acknowledgment and retained local access state.
	leaver, ok := r.session.GetProviderAccount().(provider.SpaceLeaveProvider)
	if !ok {
		return nil, errors.New("provider does not support voluntary departure")
	}
	if err := leaver.LeaveSpace(ctx, key, req.GetSharedObjectId(), req.GetSuccessorPeerId()); err != nil {
		return nil, err
	}
	return &s4wave_session.LeaveSpaceResponse{}, nil
}

// RenameSpace updates the display name metadata for a space.
func (r *SessionResource) RenameSpace(ctx context.Context, req *s4wave_session.RenameSpaceRequest) (*s4wave_session.RenameSpaceResponse, error) {
	// Require a Space identifier before preparing its new metadata.
	soID := req.GetSharedObjectId()
	if soID == "" {
		return nil, errors.New("shared_object_id is required")
	}

	// Normalize and validate the requested display name.
	displayName := space.FixupSpaceName(req.GetDisplayName())
	soMeta, err := space.NewSharedObjectMeta(displayName)
	if err != nil {
		return nil, err
	}
	encodedMeta, err := soMeta.MarshalVT()
	if err != nil {
		return nil, errors.Wrap(err, "marshal shared object metadata")
	}

	// Update the Space metadata through the provider that owns it.
	renamer, ok := r.session.GetProviderAccount().(provider.SpaceRenameProvider)
	if !ok {
		return nil, errors.New("rename space is not supported for this provider")
	}
	if err := renamer.RenameSharedObject(ctx, soID, displayName, encodedMeta); err != nil {
		return nil, err
	}

	return &s4wave_session.RenameSpaceResponse{}, nil
}

// WatchLockState streams the current lock state and updates on changes.
func (r *SessionResource) WatchLockState(
	req *s4wave_session.WatchLockStateRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchLockStateStream,
) error {
	return r.session.WatchLockState(strm.Context(), func(mode session.SessionLockMode, locked bool) {
		_ = strm.Send(&s4wave_session.WatchLockStateResponse{
			Mode:   mode,
			Locked: locked,
		})
	})
}

// SetLockMode changes the session lock mode.
func (r *SessionResource) SetLockMode(ctx context.Context, req *s4wave_session.SetLockModeRequest) (*s4wave_session.SetLockModeResponse, error) {
	if err := r.session.SetLockMode(ctx, req.GetMode(), req.GetPin()); err != nil {
		return nil, err
	}
	return &s4wave_session.SetLockModeResponse{}, nil
}

// SetDirectP2PEnabled updates the durable Session transport policy.
func (r *SessionResource) SetDirectP2PEnabled(
	ctx context.Context,
	req *s4wave_session.SetDirectP2PEnabledRequest,
) (*s4wave_session.SetDirectP2PEnabledResponse, error) {
	configurable, ok := r.session.(provider.DirectP2PPolicyProvider)
	if !ok {
		return nil, errors.New("direct P2P policy is not supported for this provider")
	}
	if err := configurable.SetDirectP2PEnabled(ctx, req.GetEnabled()); err != nil {
		return nil, err
	}
	return &s4wave_session.SetDirectP2PEnabledResponse{}, nil
}

// UnlockSession unlocks a PIN-locked session.
func (r *SessionResource) UnlockSession(ctx context.Context, req *s4wave_session.UnlockSessionRequest) (*s4wave_session.UnlockSessionResponse, error) {
	if err := r.session.UnlockSession(ctx, req.GetPin()); err != nil {
		return nil, err
	}
	return &s4wave_session.UnlockSessionResponse{}, nil
}

// LockSession locks a running session.
func (r *SessionResource) LockSession(ctx context.Context, req *s4wave_session.LockSessionRequest) (*s4wave_session.LockSessionResponse, error) {
	if err := r.session.LockSession(ctx); err != nil {
		return nil, err
	}
	return &s4wave_session.LockSessionResponse{}, nil
}

// DeleteAccount deletes the entire account associated with this session.
// Cleans all session keys, deletes the volume backing store, and removes all
// sessions from the list.
func (r *SessionResource) DeleteAccount(ctx context.Context, req *s4wave_session.DeleteAccountRequest) (*s4wave_session.DeleteAccountResponse, error) {
	// Resolve the provider identity used to scope account cleanup.
	sessRef := r.session.GetSessionRef()
	provRef := sessRef.GetProviderResourceRef()
	providerID := provRef.GetProviderId()
	providerAccountID := provRef.GetProviderAccountId()

	// Look up the provider account to get the volume.
	providerAcc := r.session.GetProviderAccount()

	// Determine the volume and session object store ID through the provider interface.
	storeProv, ok := providerAcc.(provider.AccountSessionStoreProvider)
	if !ok {
		return nil, errors.New("unsupported provider account type for delete")
	}
	vol := storeProv.GetVolume()
	objectStoreID := storeProv.AccountSessionObjectStoreID()

	// Look up all sessions for this provider account.
	sessionCtrl, sessionCtrlRef, err := session.ExLookupSessionController(ctx, r.b, "", false, nil)
	if err != nil {
		return nil, errors.Wrap(err, "lookup session controller")
	}
	defer sessionCtrlRef.Release()

	// Read the provider account's sessions before removing their data.
	allSessions, err := sessionCtrl.ListSessions(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "list sessions")
	}

	// Filter sessions belonging to this provider account.
	var accountSessions []*session.SessionListEntry
	for _, entry := range allSessions {
		ref := entry.GetSessionRef().GetProviderResourceRef()
		if ref.GetProviderId() == providerID && ref.GetProviderAccountId() == providerAccountID {
			accountSessions = append(accountSessions, entry)
		}
	}

	// Build an ObjectStore handle for session keys.
	objStoreHandle, _, osRef, err := volume.ExBuildObjectStoreAPI(ctx, r.b, false, objectStoreID, vol.GetID(), nil)
	if err != nil {
		return nil, errors.Wrap(err, "build object store for session cleanup")
	}
	osReleased := false
	defer func() {
		if !osReleased {
			osRef.Release()
		}
	}()

	// Use the opened ObjectStore to inspect linked-session records.
	objStore := objStoreHandle.GetObjectStore()

	// Collect linked-cloud account IDs before deleting keys.
	var linkedCloudAccountIDs []string
	if providerID == "local" {
		var attemptLinkedCloudAccountIDs []string
		err := kvtx.RunTransaction(ctx, false,
			func(ctx context.Context) (kvtx.Tx, error) {
				return objStore.NewTransaction(ctx, false)
			},
			func(ctx context.Context, tx kvtx.Tx) error {
				attemptLinkedCloudAccountIDs = nil
				for _, entry := range accountSessions {
					sid := entry.GetSessionRef().GetProviderResourceRef().GetId()
					key := provider_local.LinkedCloudKey(sid)
					data, found, err := tx.Get(ctx, key)
					if err != nil {
						return err
					}
					if found && len(data) > 0 {
						attemptLinkedCloudAccountIDs = append(
							attemptLinkedCloudAccountIDs,
							string(data),
						)
					}
				}
				return nil
			},
		)
		if err == nil {
			linkedCloudAccountIDs = attemptLinkedCloudAccountIDs
		}
	}

	// Clean all session keys in the ObjectStore.
	for _, entry := range accountSessions {
		sid := entry.GetSessionRef().GetProviderResourceRef().GetId()
		prefix := []byte(sid + "/")
		if err := kvtx.RunTransaction(ctx, true,
			func(ctx context.Context) (kvtx.Tx, error) {
				return objStore.NewTransaction(ctx, true)
			},
			func(ctx context.Context, tx kvtx.Tx) error {
				return tx.ScanPrefixKeys(ctx, prefix, func(key []byte) error {
					return tx.Delete(ctx, key)
				})
			},
		); err != nil {
			return nil, errors.Wrap(err, "scan and delete session keys")
		}
	}

	// Release the ObjectStore handle before session teardown.
	osRef.Release()
	osReleased = true

	// Remove all session list entries for this account first. Removing the
	// entries triggers background goroutine shutdown and releases the
	// sessions' IDB connections. The shutdown and connection release are
	// required before vol.Delete() can proceed (IndexedDB deleteDatabase
	// blocks while connections remain open).
	for _, entry := range accountSessions {
		if err := sessionCtrl.DeleteSession(ctx, entry.GetSessionRef()); err != nil {
			r.le.WithError(err).Warn("failed to delete session from list")
		}
	}

	// Delete the volume backing store (close + remove file/database).
	if err := vol.Delete(); err != nil {
		r.le.WithError(err).Warn("failed to delete volume backing store")
	}

	// Best-effort unlink: clean cloud-side linked-local keys.
	for _, cloudAccountID := range linkedCloudAccountIDs {
		// Find the cloud session matching this cloud account ID.
		for _, entry := range allSessions {
			ref := entry.GetSessionRef().GetProviderResourceRef()
			if ref.GetProviderId() != "spacewave" || ref.GetProviderAccountId() != cloudAccountID {
				continue
			}

			// Look up the spacewave provider via the bus.
			swProv, swProvRef, aerr := provider.ExLookupProvider(ctx, r.b, "spacewave", false, nil)
			if aerr != nil {
				r.le.WithError(aerr).Warn("failed to lookup spacewave provider for unlink")
				break
			}
			swAcc, relSw, aerr := swProv.AccessProviderAccount(ctx, cloudAccountID, nil)
			if aerr != nil {
				swProvRef.Release()
				r.le.WithError(aerr).Warn("failed to access cloud account for unlink")
				break
			}
			if swPA, ok := swAcc.(*provider_spacewave.ProviderAccount); ok {
				sid := ref.GetId()
				if uerr := swPA.DeleteLinkedLocalSession(ctx, sid); uerr != nil {
					r.le.WithError(uerr).Warn("failed to unlink cloud-side linked-local key")
				}
			}
			relSw()
			swProvRef.Release()
			break
		}
	}

	return &s4wave_session.DeleteAccountResponse{}, nil
}

// mountInviteHost mounts a space shared object by ID and returns the
// InviteHost interface. Caller must defer releaseFn.
func (r *SessionResource) mountInviteHost(
	ctx context.Context,
	spaceID string,
) (sobject.InviteHost, func(), error) {
	// Look up the Space's list entry.
	providerAcc := r.session.GetProviderAccount()
	soFeature, err := sobject.GetSharedObjectProviderAccountFeature(ctx, providerAcc)
	if err != nil {
		return nil, nil, err
	}
	soListCtr, relSoListCtr, err := soFeature.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return nil, nil, err
	}
	defer relSoListCtr()
	soListEntry, err := lookupSharedObjectListEntry(ctx, soFeature, soListCtr, spaceID)
	if err != nil {
		return nil, nil, err
	}

	// Use the listed block store, or derive the provider's block store ID for an unlisted Space.
	var blockStoreID string
	if soListEntry != nil {
		blockStoreID = soListEntry.GetRef().GetBlockStoreId()
	} else if bstoreDeriver, ok := providerAcc.(interface{ SharedObjectBlockStoreID(string) string }); ok {
		blockStoreID = bstoreDeriver.SharedObjectBlockStoreID(spaceID)
	} else {
		return nil, nil, errors.Wrap(
			sobject.ErrSharedObjectNotFound,
			"lookup shared object list entry",
		)
	}

	// Mount the SharedObject in the Session's account.
	sessRef := r.session.GetSessionRef().GetProviderResourceRef()
	soRef := &sobject.SharedObjectRef{
		ProviderResourceRef: &provider.ProviderResourceRef{
			ProviderId:        sessRef.GetProviderId(),
			ProviderAccountId: sessRef.GetProviderAccountId(),
			Id:                spaceID,
		},
		BlockStoreId: blockStoreID,
	}
	mountedSo, mountedSoRef, err := sobject.ExMountSharedObject(ctx, r.session.GetBus(), soRef, false, nil)
	if err != nil {
		return nil, nil, errors.Wrap(err, "mount shared object")
	}

	// Require the invite host interface.
	ih, ok := mountedSo.(sobject.InviteHost)
	if !ok {
		mountedSoRef.Release()
		return nil, nil, errors.New("shared object does not support invites")
	}
	return ih, mountedSoRef.Release, nil
}

// lookupSharedObjectListEntry resolves a shared object list entry and forces a
// fresh cloud snapshot before returning not found.
func lookupSharedObjectListEntry(
	ctx context.Context,
	soFeature sobject.SharedObjectProvider,
	soListCtr ccontainer.Watchable[*sobject.SharedObjectList],
	sharedObjectID string,
) (*sobject.SharedObjectListEntry, error) {
	// Read the current SharedObject list and look for the requested ID.
	soList, err := soListCtr.WaitValue(ctx, nil)
	if err != nil {
		return nil, err
	}
	soIdx := slices.IndexFunc(soList.GetSharedObjects(), func(so *sobject.SharedObjectListEntry) bool {
		return so.GetRef().GetProviderResourceRef().GetId() == sharedObjectID
	})
	if soIdx != -1 {
		return soList.GetSharedObjects()[soIdx], nil
	}

	// Refresh the provider list after the current snapshot misses the ID.
	if err := soFeature.RefreshSharedObjectList(ctx); err != nil {
		return nil, err
	}

	// Recheck the watchable list after the provider refresh completes.
	soList = soListCtr.GetValue()
	soIdx = slices.IndexFunc(soList.GetSharedObjects(), func(so *sobject.SharedObjectListEntry) bool {
		return so.GetRef().GetProviderResourceRef().GetId() == sharedObjectID
	})
	if soIdx == -1 {
		return nil, nil
	}
	return soList.GetSharedObjects()[soIdx], nil
}

// CreateSpaceInvite creates an invite for a space shared object.
func (r *SessionResource) CreateSpaceInvite(
	ctx context.Context,
	req *s4wave_session.CreateSpaceInviteRequest,
) (*s4wave_session.CreateSpaceInviteResponse, error) {
	// Validate the request.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}

	// Mount the Space's invite host.
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, errors.Wrap(err, "mount invite host")
	}
	defer rel()

	// Add the invite with the requested terms.
	msg, err := r.createInvite(ctx, ih, &sobject.SOInvite{
		Role:             req.GetRole(),
		TargetPeerId:     req.GetTargetPeerId(),
		MaxUses:          req.GetMaxUses(),
		ExpiresAt:        req.GetExpiresAt(),
		ApprovalRequired: req.GetApprovalRequired(),
		ParticipantOf:    req.GetParticipantOf(),
	})
	if err != nil {
		return nil, err
	}

	// Only a cloud Space gets a short code.
	resp := &s4wave_session.CreateSpaceInviteResponse{InviteMessage: msg}
	swAcc, ok := r.session.GetProviderAccount().(*provider_spacewave.ProviderAccount)
	if !ok {
		return resp, nil
	}

	// Register a short code that resolves to the invite message.
	msgData, err := msg.MarshalVT()
	if err != nil {
		return nil, err
	}
	code := generateShortCode()

	// Resolve the current signer before the cloud request.
	cli, err := swAcc.GetSessionClient()
	if err != nil {
		return nil, err
	}

	// Publish the invite code through the current cloud signer.
	err = cli.RegisterInviteCode(ctx, spaceID, &api.RegisterInviteCodeRequest{
		Code:          code,
		InviteId:      msg.GetInviteId(),
		InviteMessage: base64.StdEncoding.EncodeToString(msgData),
		ExpiresAt:     req.GetExpiresAt().GetSeconds() * 1000,
	})
	if err != nil {
		r.le.WithError(err).Warn("failed to register invite short code")
		return resp, nil
	}
	resp.ShortCode = code
	return resp, nil
}

// generateShortCode returns a random 8-character alphanumeric code.
func generateShortCode() string {
	// Generate an invite code from random bytes and the safe alphabet.
	const alphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 8)
	_, _ = rand.Read(buf)
	for i := range buf {
		buf[i] = alphabet[int(buf[i])%len(alphabet)]
	}
	return string(buf)
}

// ListSpaceInvites lists invites on a space shared object.
func (r *SessionResource) ListSpaceInvites(
	ctx context.Context,
	req *s4wave_session.ListSpaceInvitesRequest,
) (*s4wave_session.ListSpaceInvitesResponse, error) {
	// Require a Space identifier before listing its invites.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}

	// Mount the Space invite host and retain its release handle.
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Read the invite state from the mounted Space host.
	state, err := ih.GetSOHost().GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object state")
	}

	return &s4wave_session.ListSpaceInvitesResponse{Invites: state.GetInvites()}, nil
}

// ListSpaceParticipants lists participants on a space shared object.
func (r *SessionResource) ListSpaceParticipants(
	ctx context.Context,
	req *s4wave_session.ListSpaceParticipantsRequest,
) (*s4wave_session.ListSpaceParticipantsResponse, error) {
	// Require a Space identifier before listing participants.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}

	// Mount the Space invite host and retain its release handle.
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Read participant state from the mounted Space host.
	state, err := ih.GetSOHost().GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object state")
	}

	return &s4wave_session.ListSpaceParticipantsResponse{
		Participants: state.GetConfig().GetParticipants(),
	}, nil
}

// RemoveSpaceParticipants removes participant grants in one configuration change.
func (r *SessionResource) RemoveSpaceParticipants(
	ctx context.Context,
	req *s4wave_session.RemoveSpaceParticipantsRequest,
) (*s4wave_session.RemoveSpaceParticipantsResponse, error) {
	// Check the request.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}
	peerIDs := req.GetPeerIds()
	if len(peerIDs) == 0 || slices.Contains(peerIDs, "") {
		return nil, errors.New("peer_ids are required")
	}

	// Mount the Space's shared object.
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Describe the cuts the request selects. A dry run stops here.
	admitThrough := req.GetAdmitThrough()
	removing := make(map[string]struct{}, len(peerIDs))
	for _, peerID := range peerIDs {
		removing[peerID] = struct{}{}
	}
	for peerID := range admitThrough {
		if _, ok := removing[peerID]; !ok {
			return nil, errors.Errorf("admit_through names %s, which the request does not remove", peerID)
		}
	}
	var cuts []*s4wave_session.SpaceParticipantCut
	if len(admitThrough) != 0 {
		state, err := ih.GetSOHost().GetHostState(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "get shared object state")
		}
		planned, err := sobject.PlanParticipantCuts(spaceID, state, admitThrough)
		if err != nil {
			return nil, errors.Wrap(err, "plan participant cuts")
		}
		for _, cut := range planned {
			cuts = append(cuts, &s4wave_session.SpaceParticipantCut{
				PeerId:          cut.PeerID,
				AdmitThrough:    cut.AdmitThrough,
				HeadNonce:       cut.HeadNonce,
				CheckpointNonce: cut.CheckpointNonce,
				CutOperations:   uint32(min(cut.CutOperations, math.MaxUint32)), // #nosec G115 -- bounded above.
			})
		}
	}
	if req.GetDryRun() {
		return &s4wave_session.RemoveSpaceParticipantsResponse{Cuts: cuts}, nil
	}

	// Remove the participants, or agree to remove them under group control.
	removed, err := sobject.RemoveSOParticipantsThrough(ctx, ih.GetSOHost(), peerIDs, admitThrough, ih.GetPrivKey(), nil)
	if errors.Is(err, sobject.ErrAwaitingGroup) {
		return &s4wave_session.RemoveSpaceParticipantsResponse{AwaitingGroup: true, Cuts: cuts}, nil
	}
	if err != nil {
		return nil, errors.Wrap(err, "remove participants")
	}
	return &s4wave_session.RemoveSpaceParticipantsResponse{RemovedPeerIds: removed, Cuts: cuts}, nil
}

// CheckSpaceLegacyGrants reports how the session's grant in each key epoch of
// a Space opens, and warns once per Space whose grant opens only through the
// blake3legacy fallback. It inspects the local grants and changes no key or
// membership of the Space. A Space not yet mounted is mounted to read its
// state, which may fetch and cache that state; the grant check itself,
// sobject.CheckLocalGrants, only reads and decrypts.
func (r *SessionResource) CheckSpaceLegacyGrants(
	ctx context.Context,
	req *s4wave_session.CheckSpaceLegacyGrantsRequest,
) (*s4wave_session.CheckSpaceLegacyGrantsResponse, error) {
	// Mount the Space's shared object and read its held state.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer rel()
	state, err := ih.GetSOHost().GetHostState(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "get shared object state")
	}

	// Find the session's role in the Space.
	priv := ih.GetPrivKey()
	self, err := peer.IDFromPrivateKey(priv)
	if err != nil {
		return nil, err
	}
	resp := &s4wave_session.CheckSpaceLegacyGrantsResponse{
		CurrentEpoch: state.CurrentKeyEpoch().GetEpoch(),
	}
	for _, p := range state.GetConfig().GetParticipants() {
		if p.GetPeerId() == self.String() && sobject.IsOwner(p.GetRole()) {
			resp.Owner = true
		}
	}

	// Open the session's grant in each epoch through the Space's keyring.
	keyring := ih.GetSOHost().GetGrantKeyring()
	for _, check := range sobject.CheckLocalGrants(keyring, spaceID, state, priv, self.String()) {
		out := &s4wave_session.SpaceKeyEpochGrantCheck{
			Epoch:  check.Epoch,
			Held:   check.Held,
			Kem:    check.Kem,
			Legacy: check.Legacy,
		}
		if check.Err != nil {
			out.Error = check.Err.Error()
		}
		resp.Epochs = append(resp.Epochs, out)
	}

	// Warn once per Space whose grant opened only through the fallback, asking
	// for a rotation only when the current epoch is legacy: a rotation leaves
	// the earlier epochs as they were.
	if keyring.TakeLegacyReport() {
		currentLegacy := false
		for _, check := range resp.GetEpochs() {
			currentLegacy = currentLegacy || (check.GetLegacy() && check.GetEpoch() == resp.GetCurrentEpoch())
		}
		le := r.le.WithField("sobject-id", spaceID).WithField("owner", resp.GetOwner())
		if currentLegacy {
			le.Warn("space grant opens through the blake3legacy fallback; the space owner should rotate the space key")
		} else {
			le.Warn("earlier key epochs of the space open only through the blake3legacy fallback; reading that history needs the fallback")
		}
	}
	return resp, nil
}

// RotateSpaceKey issues the next key epoch of a Space the session owns, with
// a current grant for every reader of its unchanged participants. A peer that
// does not own the Space is refused.
func (r *SessionResource) RotateSpaceKey(
	ctx context.Context,
	req *s4wave_session.RotateSpaceKeyRequest,
) (*s4wave_session.RotateSpaceKeyResponse, error) {
	// Mount the Space's shared object.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Rotate through the provider that hosts the Space.
	rotator, ok := ih.(sobject.KeyEpochRotator)
	if !ok {
		return nil, errors.New("this space's provider cannot rotate its key")
	}
	epoch, err := rotator.RotateKeyEpoch(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "rotate space key")
	}

	// Report the epoch and the readers it grants.
	resp := &s4wave_session.RotateSpaceKeyResponse{Epoch: epoch.GetEpoch()}
	for _, grant := range epoch.GetGrants() {
		resp.GrantedPeerIds = append(resp.GrantedPeerIds, grant.GetPeerId())
	}
	return resp, nil
}

// RevokeSpaceInvite revokes an invite on a space shared object.
func (r *SessionResource) RevokeSpaceInvite(
	ctx context.Context,
	req *s4wave_session.RevokeSpaceInviteRequest,
) (*s4wave_session.RevokeSpaceInviteResponse, error) {
	// Require both Space and invite identifiers before revocation.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}
	inviteID := req.GetInviteId()
	if inviteID == "" {
		return nil, errors.New("invite_id is required")
	}

	// Mount the Space invite host and retain its release handle.
	ih, rel, err := r.mountInviteHost(ctx, spaceID)
	if err != nil {
		return nil, err
	}
	defer rel()

	// Revoke the requested invite through the Space host.
	if err := ih.RevokeInvite(ctx, ih.GetPrivKey(), inviteID); err != nil {
		return nil, errors.Wrap(err, "revoke invite")
	}

	return &s4wave_session.RevokeSpaceInviteResponse{}, nil
}

// ResolveSpaceJoinRequest grants or refuses a pending join request. A grant
// admits the requester at the role of the invite it redeemed. The requester
// receives its grant when it redeems the invite again.
func (r *SessionResource) ResolveSpaceJoinRequest(
	ctx context.Context,
	req *s4wave_session.ResolveSpaceJoinRequestRequest,
) (*s4wave_session.ResolveSpaceJoinRequestResponse, error) {
	// Validate the request.
	spaceID := req.GetSpaceId()
	if spaceID == "" {
		return nil, errors.New("space_id is required")
	}
	peerID := req.GetPeerId()
	if peerID == "" {
		return nil, errors.New("peer_id is required")
	}

	// Resolve the request through the provider that holds it.
	resolver, ok := r.session.GetProviderAccount().(provider.JoinRequestResolver)
	if !ok {
		return nil, errors.New("unsupported provider type for join requests")
	}
	if err := resolver.ResolveJoinRequest(ctx, spaceID, peerID, req.GetGrant()); err != nil {
		return nil, err
	}
	return &s4wave_session.ResolveSpaceJoinRequestResponse{}, nil
}

// WithdrawSpaceJoinRequest withdraws this session's pending request to join
// through the invite. Withdrawing a request that no longer waits succeeds.
func (r *SessionResource) WithdrawSpaceJoinRequest(
	ctx context.Context,
	req *s4wave_session.WithdrawSpaceJoinRequestRequest,
) (*s4wave_session.WithdrawSpaceJoinRequestResponse, error) {
	// Validate the request.
	inviteMsg := req.GetInviteMessage()
	if inviteMsg.GetSharedObjectId() == "" {
		return nil, errors.New("invite_message with shared_object_id is required")
	}

	// Withdraw through the provider that holds the request.
	switch acc := r.session.GetProviderAccount().(type) {
	case *provider_local.ProviderAccount:
		// The owner's host holds a local request.
		sessionKey := r.session.GetPrivKey()
		if sessionKey == nil {
			return nil, errors.New("session is locked")
		}
		if err := acc.WithdrawJoinRequest(ctx, sessionKey, inviteMsg); err != nil {
			return nil, err
		}
	case *provider_spacewave.ProviderAccount:
		// The Space's mailbox holds a cloud request.
		cli, err := acc.GetSessionClient()
		if err != nil {
			return nil, err
		}
		soID := inviteMsg.GetSharedObjectId()
		if _, err := cli.WithdrawMailboxEntries(ctx, soID); err != nil {
			return nil, err
		}
		acc.TrackMailboxRequest(soID, inviteMsg.GetInviteId(), r.session.GetPeerId().String(), "withdrawn")
	default:
		return nil, errors.New("unsupported provider type for join request withdrawal")
	}
	return &s4wave_session.WithdrawSpaceJoinRequestResponse{}, nil
}

// createInvite adds an invite with terms to the Space ih hosts and returns
// its message, ready to redeem through the session provider.
func (r *SessionResource) createInvite(
	ctx context.Context,
	ih sobject.InviteHost,
	terms *sobject.SOInvite,
) (*sobject.SOInviteMessage, error) {
	// Sign the invite into the Space's host state.
	msg, err := ih.CreateSOInviteOp(ctx, ih.GetPrivKey(), ih.GetProviderID(), terms)
	if err != nil {
		return nil, errors.Wrap(err, "create invite")
	}

	// Local invitations use the session transport while retaining the Space
	// signer. Cloud redemptions reach the owner through the Space's mailbox.
	if acc, ok := r.session.GetProviderAccount().(*provider_local.ProviderAccount); ok {
		if err := acc.PrepareDirectInvite(ctx, r.session.GetPrivKey(), ih.GetPrivKey(), msg); err != nil {
			return nil, err
		}
	}
	return msg, nil
}

// JoinSpaceViaInvite joins a space using an out-of-band invite message.
func (r *SessionResource) JoinSpaceViaInvite(
	ctx context.Context,
	req *s4wave_session.JoinSpaceViaInviteRequest,
) (*s4wave_session.JoinSpaceViaInviteResponse, error) {
	// Validate the request.
	inviteMsg := req.GetInviteMessage()
	if inviteMsg == nil {
		return nil, errors.New("invite_message is required")
	}

	// Joining signs with the unlocked session key.
	sessionKey := r.session.GetPrivKey()
	if sessionKey == nil {
		return nil, errors.New("session is locked")
	}

	// Join through the session's provider.
	switch acc := r.session.GetProviderAccount().(type) {
	case *provider_local.ProviderAccount:
		result, err := acc.JoinViaInvite(ctx, sessionKey, inviteMsg, req.GetOwnerUdpAddr())
		if err != nil {
			if errors.Is(err, provider_local.ErrDirectInviteOwnerMustBeOnline) {
				return &s4wave_session.JoinSpaceViaInviteResponse{
					SharedObjectId: inviteMsg.GetSharedObjectId(),
					Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_OWNER_MUST_BE_ONLINE,
				}, nil
			}
			return nil, err
		}
		joinResult := s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_ACCEPTED
		if result.Pending {
			joinResult = s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_PENDING_OWNER_APPROVAL
		}
		return &s4wave_session.JoinSpaceViaInviteResponse{
			SharedObjectId: result.SharedObjectID,
			Result:         joinResult,
		}, nil
	case *provider_spacewave.ProviderAccount:
		const inviteAcceptFastPathTimeout = time.Second

		// Build the cloud join response and decode any targeted invitation.
		// The cloud proves the account from the session, so it claims none.
		joinResp, err := sobject_invite.BuildJoinResponse(inviteMsg.GetInviteId(), "", sessionKey)
		if err != nil {
			return nil, errors.Wrap(err, "build cloud join response")
		}
		var targetedEnvelope *api.TargetedInvitationEnvelope
		if data := req.GetTargetedInvitationEnvelope(); len(data) > 0 {
			targetedEnvelope = &api.TargetedInvitationEnvelope{}
			if err := targetedEnvelope.UnmarshalVT(data); err != nil {
				return nil, errors.Wrap(err, "unmarshal targeted invitation envelope")
			}
		}
		cli, err := acc.GetSessionClient()
		if err != nil {
			return nil, err
		}
		acc.TrackMailboxRequest(
			inviteMsg.GetSharedObjectId(),
			inviteMsg.GetInviteId(),
			r.session.GetPeerId().String(),
			"pending",
		)
		submitResp, err := cli.SubmitMailboxEntry(ctx, inviteMsg.GetSharedObjectId(), &api.SubmitMailboxEntryRequest{
			InviteId:         inviteMsg.GetInviteId(),
			Token:            inviteMsg.GetToken(),
			JoinResponse:     joinResp,
			TargetedEnvelope: targetedEnvelope,
		})
		if err != nil {
			return nil, err
		}
		status := submitResp.GetStatus()
		if status != "" {
			acc.TrackMailboxRequest(
				inviteMsg.GetSharedObjectId(),
				inviteMsg.GetInviteId(),
				r.session.GetPeerId().String(),
				status,
			)
		}
		if status == "accepted" {
			return acceptedCloudInviteJoinResponse(ctx, acc, inviteMsg.GetSharedObjectId())
		}
		waitCtx, waitCancel := context.WithTimeout(ctx, inviteAcceptFastPathTimeout)
		defer waitCancel()
		status, err = acc.WaitMailboxRequestDecision(
			waitCtx,
			inviteMsg.GetSharedObjectId(),
			inviteMsg.GetInviteId(),
			r.session.GetPeerId().String(),
		)
		if err == nil {
			if status == "accepted" {
				return acceptedCloudInviteJoinResponse(ctx, acc, inviteMsg.GetSharedObjectId())
			}
			if status == "rejected" {
				return &s4wave_session.JoinSpaceViaInviteResponse{
					SharedObjectId: inviteMsg.GetSharedObjectId(),
					Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_REJECTED,
				}, nil
			}
		} else if !errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return &s4wave_session.JoinSpaceViaInviteResponse{
			SharedObjectId: inviteMsg.GetSharedObjectId(),
			Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_PENDING_OWNER_APPROVAL,
		}, nil
	default:
		return nil, errors.New("unsupported provider type for invite join")
	}
}

func acceptedCloudInviteJoinResponse(
	ctx context.Context,
	acc acceptedCloudInviteAccount,
	soID string,
) (*s4wave_session.JoinSpaceViaInviteResponse, error) {
	if err := acc.RefreshSharedObjectList(ctx); err != nil {
		return nil, errors.Wrap(err, "refresh shared object list after accepted invite")
	}
	return &s4wave_session.JoinSpaceViaInviteResponse{
		SharedObjectId: soID,
		Result:         s4wave_session.JoinSpaceViaInviteResult_JoinSpaceViaInviteResult_ACCEPTED,
	}, nil
}

// SetAppPluginIDs supplies application composition before the resource is published.
func (r *SessionResource) SetAppPluginIDs(ids []string) {
	r.appPluginIDs = slices.Clone(ids)
}

// _ is a type assertion
var _ s4wave_session.SRPCSessionResourceServiceServer = (*SessionResource)(nil)
