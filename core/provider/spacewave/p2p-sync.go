package provider_spacewave

import (
	"bytes"
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/controllerbus/controller"
	"github.com/aperturerobotics/controllerbus/controller/loader"
	"github.com/aperturerobotics/controllerbus/controller/resolver"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/keyed"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	provider_migration "github.com/s4wave/spacewave/core/provider/migration"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	sobject_sync "github.com/s4wave/spacewave/core/sobject/sync"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/db/block"
	dex_solicit "github.com/s4wave/spacewave/db/dex/solicit"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/protocol"
	stream_srpc_server "github.com/s4wave/spacewave/net/stream/srpc/server"
)

// p2pSyncSpaceKey identifies one Space and its current backing block store.
type p2pSyncSpaceKey struct {
	// id is the shared object and protocol context.
	id string
	// blockStoreID selects the provider's backing store.
	blockStoreID string
}

// p2pSyncState retains one mounted Session's direct synchronization resources.
// The list watcher owns desired membership. The active map records only
// in-flight routines so shutdown can drain removed keys as well as current
// keys.
type p2pSyncState struct {
	// cancel stops the Session's synchronization context.
	cancel context.CancelFunc
	// watcher reconciles Space membership for the synchronization lifetime.
	watcher *routine.RoutineContainer

	// bcast guards teardown, live routines, releases, and available read stores.
	bcast broadcast.Broadcast
	// closing prevents late routines and controller acquisitions from surviving shutdown.
	closing bool
	// active tracks in-flight routines, including removed keys.
	// nil identifies the list watcher.
	active map[*p2pSyncSpaceKey]struct{}
	// relFns retains the Session mount adapter and invitation server.
	relFns []func()
	// stores contains only currently running block exchange adapters.
	stores map[string]block.StoreOps
}

// beginRoutine admits a synchronization routine unless teardown has already begun.
func (s *p2pSyncState) beginRoutine(key *p2pSyncSpaceKey) bool {
	var admitted bool
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		// Refuse new routines once teardown has begun.
		if s.closing {
			return
		}
		if s.active == nil {
			s.active = make(map[*p2pSyncSpaceKey]struct{})
		}
		s.active[key] = struct{}{}
		admitted = true
		broadcast()
	})
	return admitted
}

// endRoutine publishes completion only after the routine releases its controllers.
func (s *p2pSyncState) endRoutine(key *p2pSyncSpaceKey) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		delete(s.active, key)
		broadcast()
	})
}

// addStore exposes a ready direct read adapter for the running Space routine.
func (s *p2pSyncState) addStore(bucketID string, store block.StoreOps) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.stores == nil {
			s.stores = make(map[string]block.StoreOps)
		}
		s.stores[bucketID] = store
		broadcast()
	})
}

// removeStore withdraws this generation without removing a newer adapter.
func (s *p2pSyncState) removeStore(bucketID string, store block.StoreOps) {
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		if s.stores[bucketID] == store {
			delete(s.stores, bucketID)
			broadcast()
		}
	})
}

// getStore returns the current direct adapter, or nil while it is unavailable.
func (s *p2pSyncState) getStore(bucketID string) block.StoreOps {
	var store block.StoreOps
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		store = s.stores[bucketID]
	})
	return store
}

// addRelease retains a controller or releases it immediately during shutdown.
func (s *p2pSyncState) addRelease(release func()) {
	var closing bool
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		closing = s.closing
		if !closing {
			s.relFns = append(s.relFns, release)
		}
	})
	if closing {
		release()
	}
}

// prepareWatcher binds the list routine to the same admission and drain fence
// as the Space routines it starts. The watcher starts after controllers mount.
func (s *p2pSyncState) prepareWatcher(watch routine.Routine) {
	s.watcher.SetRoutine(func(ctx context.Context) error {
		if !s.beginRoutine(nil) {
			return nil
		}
		defer s.endRoutine(nil)
		return watch(ctx)
	})
}

// startWatcher starts membership reconciliation after the Session mounts.
func (s *p2pSyncState) startWatcher(ctx context.Context) {
	s.watcher.SetContext(ctx, true)
}

// stop cancels desired membership and drains every admitted Space routine.
func (s *p2pSyncState) stop() {
	// Fence late routine admission before canceling the list watcher.
	s.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		s.closing = true
		broadcast()
	})
	s.cancel()
	s.watcher.ClearContext()

	// Removed keys can still be releasing resources after keyed cancellation.
	for {
		var waitCh <-chan struct{}
		s.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			if len(s.active) != 0 {
				waitCh = getWaitCh()
			}
		})
		if waitCh == nil {
			break
		}
		<-waitCh
	}

	// The transport remains mounted until its dependent controllers are gone.
	var releases []func()
	s.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		releases, s.relFns = s.relFns, nil
	})
	for _, release := range releases {
		release()
	}
}

// StartP2PSync starts direct synchronization on the default Session transport.
func (a *ProviderAccount) StartP2PSync(ctx context.Context, st *transport.SessionTransport) error {
	return a.startP2PSyncForSession(ctx, "", st)
}

// startP2PSyncForSession retains invitation handling and reconciles Spaces as
// they load, are created, or leave the account while this Session stays mounted.
func (a *ProviderAccount) startP2PSyncForSession(ctx context.Context, sessionID string, st *transport.SessionTransport) error {
	// Retire any preceding composition before publishing its replacement.
	childBus := st.GetChildBus()
	if childBus == nil {
		return nil
	}
	a.stopP2PSyncForSession(sessionID)
	syncCtx, cancel := context.WithCancel(ctx)
	state := &p2pSyncState{cancel: cancel, watcher: newNamedRoutineContainer(a.le, "p2p-space-list")}

	// Serve account migration recovery to the Session's peer.
	recoveryServer, err := stream_srpc_server.NewServer(childBus, a.le,
		controller.NewInfo("alpha/account-migration", Version, "account migration recovery"),
		[]stream_srpc_server.RegisterFn{func(mux srpc.Mux) error { return provider_migration.SRPCRegisterAccountMigrationService(mux, a) }},
		[]protocol.ID{provider_migration.RecoveryProtocol}, []string{st.GetPeerID().String()}, false)
	if err != nil {
		cancel()
		return err
	}
	releaseRecovery, err := childBus.AddController(syncCtx, recoveryServer, nil)
	if err != nil {
		cancel()
		return err
	}
	state.addRelease(releaseRecovery)

	// Run one synchronization routine per Space, retrying with backoff.
	objects := keyed.NewKeyed(func(key p2pSyncSpaceKey) (keyed.Routine, struct{}) {
		return func(ctx context.Context) error {
			if !state.beginRoutine(&key) {
				return nil
			}
			defer state.endRoutine(&key)
			return a.runP2PSpace(ctx, st, childBus, state, key)
		}, struct{}{}
	}, keyed.WithExitLogger[p2pSyncSpaceKey, struct{}](a.le), keyed.WithRetry[p2pSyncSpaceKey, struct{}](providerBackoff))
	state.prepareWatcher(func(ctx context.Context) error {
		// Deliver account recovery while the list watcher runs.
		recovery := routine.NewRoutineContainerWithLogger(a.le.WithField("routine", "account-recovery-delivery"), routine.WithRetry(providerBackoff))
		recovery.SetRoutine(func(ctx context.Context) error { return a.deliverAccountTransitions(ctx, st) })
		recovery.SetContext(ctx, false)
		defer func() {
			if exited, _ := recovery.SetRoutine(nil); exited != nil {
				<-exited
			}
		}()

		// Keyed owns each Space's cancellation and retry independently.
		objects.SetContext(ctx, true)
		defer objects.ClearContext()
		current := a.soListCtr.GetValue()
		for {
			var keys []p2pSyncSpaceKey
			for _, entry := range current.GetSharedObjects() {
				ref := entry.GetRef()
				if ref.GetProviderResourceRef().GetId() != "" {
					keys = append(keys, p2pSyncSpaceKey{ref.GetProviderResourceRef().GetId(), ref.GetBlockStoreId()})
				}
			}
			objects.SyncKeys(keys, false)

			// Wait against the same snapshot used for reconciliation.
			next, err := a.soListCtr.WaitValueChange(ctx, current, nil)
			if err != nil {
				return err
			}
			current = next
		}
	})
	a.p2pSyncMtx.Lock()
	if a.p2pSyncs == nil {
		a.p2pSyncs = make(map[string]*p2pSyncState)
	}
	a.p2pSyncs[sessionID] = state
	a.p2pSyncMtx.Unlock()

	// Session-scoped mounts and invitation RPCs precede per-Space synchronization.
	release, err := childBus.AddController(syncCtx, &sessionSharedObjectMountController{account: a, sessionID: sessionID}, nil)
	if err != nil {
		a.stopP2PSyncForSession(sessionID)
		return errors.Wrap(err, "register session shared object mount")
	}
	state.addRelease(release)
	if err := a.startInviteServer(syncCtx, childBus, st, state); err != nil {
		a.stopP2PSyncForSession(sessionID)
		return errors.Wrap(err, "start invite server")
	}
	state.startWatcher(syncCtx)
	return nil
}

// StopP2PSync drains the default Session's direct synchronization resources.
func (a *ProviderAccount) StopP2PSync() {
	a.stopP2PSyncForSession("")
}

// stopP2PSyncForSession withdraws direct reads before draining their controllers.
func (a *ProviderAccount) stopP2PSyncForSession(sessionID string) {
	// Take the Session's composition out of the account.
	a.p2pSyncMtx.Lock()
	state := a.p2pSyncs[sessionID]
	delete(a.p2pSyncs, sessionID)
	a.p2pSyncMtx.Unlock()

	// Drain it outside the lock.
	if state != nil {
		state.stop()
	}
}

// runP2PSpace retains block exchange and signed state synchronization for one
// Space. st is the Session transport whose links bound each peer renewal.
func (a *ProviderAccount) runP2PSpace(ctx context.Context, st *transport.SessionTransport, childBus bus.Bus, state *p2pSyncState, key p2pSyncSpaceKey) error {
	// Publish the direct read adapter only while its controller remains attached.
	bucketID := BlockStoreBucketID(a.accountID, key.blockStoreID)
	ctrl, _, dexRef, err := loader.WaitExecControllerRunningTyped[*dex_solicit.Controller](ctx, childBus, resolver.NewLoadControllerWithConfig(&dex_solicit.Config{
		BucketId: bucketID, ProtocolContext: []byte(key.id),
	}), nil)
	if err != nil {
		return err
	}
	defer dexRef.Release()
	store := dex_solicit.NewStore(ctrl)
	state.addStore(bucketID, store)
	defer state.removeStore(bucketID, store)

	// Retain the Space's tracker and report each peer's health on it.
	ref := sobject.NewSharedObjectRef(a.p.GetProviderInfo().GetProviderId(), a.accountID, key.id, key.blockStoreID)
	if err := ref.Validate(); err != nil {
		return err
	}
	tkrRef, tkr, _ := a.sobjects.AddKeyRef(key.id)
	defer tkrRef.Release()
	tkr.ref.SetResult(ref, nil)
	health := sobject_sync.HealthObserver(func(fn func(*sobject.SharedObjectHealth) *sobject.SharedObjectHealth) {
		tkr.healthCtr.SwapValue(fn)
	})

	// Synchronize against each run's peer host, which needs no mount.
	var prev *sobjectPeerHost
	for {
		peerHost, err := tkr.peerHostCtr.WaitValueWithValidator(ctx, func(next *sobjectPeerHost) (bool, error) {
			return next != nil && next != prev, nil
		}, nil)
		if err != nil {
			return err
		}
		prev = peerHost
		err = a.syncPeerHost(ctx, st, childBus, key.id, peerHost, health)
		if ctx.Err() != nil {
			return context.Canceled
		}
		if peerHost.ctx.Err() == nil {
			return err
		}
	}
}

// syncPeerHost runs signed state synchronization for one Space against one
// tracker run's peer host, until that run or ctx ends.
func (a *ProviderAccount) syncPeerHost(
	ctx context.Context,
	st *transport.SessionTransport,
	childBus bus.Bus,
	soID string,
	peerHost *sobjectPeerHost,
	health sobject_sync.HealthObserver,
) error {
	// Bound the synchronization by the run that published the peer host.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(peerHost.ctx, cancel)()

	// Admit an inbound snapshot only if this participant can read it.
	validateSnapshotAccess := func(ctx context.Context, state *sobject.SOState) error {
		snapshot := sobject.NewSOStateParticipantHandle(a.le, a.p.sfs, soID, state, peerHost.privKey, peerHost.peerID)
		_, err := snapshot.GetCheckpoint(ctx)
		return err
	}
	syncer := sobject_sync.NewSOSync(
		a.le, childBus, st, soID, peerHost.peerID, peerHost.privKey, peerHost.host,
		health, validateSnapshotAccess,
	)
	return syncer.Execute(ctx)
}

// getSessionDEXStore reads the live adapter without retaining a stopped composition.
func (a *ProviderAccount) getSessionDEXStore(sessionID, bucketID string) block.StoreOps {
	// Find the Session's composition, if one is running.
	a.p2pSyncMtx.Lock()
	state := a.p2pSyncs[sessionID]
	a.p2pSyncMtx.Unlock()
	if state == nil {
		return nil
	}
	return state.getStore(bucketID)
}

// startInviteServer registers the SO invite SRPC server on the child bus.
func (a *ProviderAccount) startInviteServer(
	ctx context.Context,
	childBus bus.Bus,
	st *transport.SessionTransport,
	state *p2pSyncState,
) error {
	// Invitation lookup follows the current account inventory.
	localPeerID := st.GetPeerID().String()
	lookupFn := func(ctx context.Context, tokenHash []byte) (*sobject_invite.InviteLookupResult, error) {
		soList := a.soListCtr.GetValue()
		if soList == nil {
			return nil, nil
		}
		for _, entry := range soList.GetSharedObjects() {
			ref := entry.GetRef()
			if ref == nil {
				continue
			}
			soID := ref.GetProviderResourceRef().GetId()

			// Read invitation state while the Space is retained.
			swSO, relSO, err := a.mountSpaceSO(ctx, soID)
			if err != nil {
				continue
			}
			soState, err := swSO.host.getHostState(ctx)
			if err != nil {
				relSO()
				continue
			}

			// Return only the invite matching the signed capability hash.
			for _, inv := range soState.GetInvites() {
				if bytes.Equal(inv.GetTokenHash(), tokenHash) {
					result := &sobject_invite.InviteLookupResult{
						Host:           swSO.GetSOHost(),
						InviteMutator:  swSO,
						Invite:         inv,
						SharedObjectID: soID,
						OwnerPrivKey:   swSO.privKey,
					}
					relSO()
					return result, nil
				}
			}
			relSO()
		}
		return nil, nil
	}

	// Enrollment reacquires the Space for the duration of participant mutation.
	// The cloud proves a member's account, so an invitee's claim is ignored.
	enrollFn := func(
		ctx context.Context,
		result *sobject_invite.InviteLookupResult,
		inviteePeerID peer.ID,
		inviteePubKey crypto.PubKey,
		inviteeBundle *peer.PeerKeyBundle,
		_ *sobject.SOAccountClaim,
	) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error) {
		// Mount the target Space and enroll the invitee through its cloud writer.
		swSO, relSO, err := a.mountSpaceSO(ctx, result.SharedObjectID)
		if err != nil {
			return nil, 0, 0, err
		}
		defer relSO()
		return swSO.AddParticipantWithBundle(
			ctx,
			inviteePeerID.String(),
			inviteePubKey,
			inviteeBundle,
			result.Invite.GetRole(),
			"",
			"",
		)
	}

	// Retain invitation RPC handling until every dependent Space routine drains.
	ctrl, err := sobject_invite.NewInviteController(
		a.le,
		childBus,
		sobject_invite.Handlers{Lookup: lookupFn, Enroll: enrollFn},
		[]string{localPeerID},
	)
	if err != nil {
		return err
	}

	// The Session composition releases this registration during shutdown.
	relCtrl, err := childBus.AddController(ctx, ctrl, nil)
	if err != nil {
		return err
	}
	state.addRelease(relCtrl)
	return nil
}
