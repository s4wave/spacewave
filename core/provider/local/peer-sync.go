package provider_local

import (
	"bytes"
	"context"

	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/provider/local/peersync"
	"github.com/s4wave/spacewave/core/sobject"
	sobject_invite "github.com/s4wave/spacewave/core/sobject/invite"
	sobject_sync "github.com/s4wave/spacewave/core/sobject/sync"
	"github.com/s4wave/spacewave/core/space"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/peer"
)

// newPeerSync builds the account's sync with its peers, which lasts until ctx
// ends.
func (a *ProviderAccount) newPeerSync(ctx context.Context) *peersync.Sync {
	return peersync.New(ctx, a.le, a.soListCtr, peersync.Options{
		BucketID:      peerSyncBucketID,
		StartObject:   a.startPeerSyncObject,
		StartServices: a.startPeerSyncServices,
	})
}

// StartPersistentP2PSync starts P2P sync for the provider-account lifetime
// while bounding startup by ctx.
func (a *ProviderAccount) StartPersistentP2PSync(ctx context.Context, sessionTransport *transport.SessionTransport) error {
	return a.peerSync.Start(ctx, sessionTransport)
}

// StopP2PSync stops P2P sync and waits until it released everything.
func (a *ProviderAccount) StopP2PSync() {
	a.peerSync.Stop()
}

// GetP2PSyncSnapshotWithWait returns whether P2P sync is running and a channel
// that closes when its lifecycle changes.
func (a *ProviderAccount) GetP2PSyncSnapshotWithWait() (bool, <-chan struct{}) {
	return a.peerSync.Running()
}

// IsP2PSyncRunning returns whether P2P sync is running.
func (a *ProviderAccount) IsP2PSyncRunning() bool {
	running, _ := a.peerSync.Running()
	return running
}

// RetainP2PPeer keeps a link to a peer across restarts of P2P sync, so a daemon
// restart reconnects an enrolled Device without repeating its one-use invite.
func (a *ProviderAccount) RetainP2PPeer(ctx context.Context, remotePeerID peer.ID) error {
	return a.peerSync.RetainPeer(ctx, remotePeerID)
}

// RetrySharedObjectSync restarts the state exchange of one object and reports
// whether the object was in sync. It leaves every other object running.
func (a *ProviderAccount) RetrySharedObjectSync(soID string) bool {
	return a.peerSync.RestartObject(soID)
}

// ReplicatesSpace reports whether the account copies the Space in entry whole
// to its replica. A Space joined by invitation stays lazy: it fetches only the
// blocks a reader asks for.
func ReplicatesSpace(entry *sobject.SharedObjectListEntry) bool {
	return entry.GetMeta().GetBodyType() == space.SpaceBodyType && entry.GetSource() != "shared"
}

// peerSyncBucketID returns the bucket of the block store an object uses.
func peerSyncBucketID(ref *sobject.SharedObjectRef) string {
	provRef := ref.GetProviderResourceRef()
	return BlockStoreBucketID(provRef.GetProviderId(), provRef.GetProviderAccountId(), ref.GetBlockStoreId())
}

// startPeerSyncServices starts what the account offers its peers on g.
func (a *ProviderAccount) startPeerSyncServices(ctx context.Context, g *peersync.Generation) error {
	if err := a.startInviteServer(ctx, g); err != nil {
		return err
	}
	return a.startAccountReplicaSync(ctx, g)
}

// startPeerSyncObject mounts a listed object and prepares the routines that keep
// it in sync on g: its state exchange, its hosting, and the copy of its blocks
// when the account replicates it.
func (a *ProviderAccount) startPeerSyncObject(
	ctx context.Context,
	g *peersync.Generation,
	entry *sobject.SharedObjectListEntry,
) (*peersync.Object, error) {
	// Mount the object, which nothing else may have done yet when auto-start
	// runs.
	ref := entry.GetRef()
	soID := ref.GetProviderResourceRef().GetId()
	so, relSO, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, err
	}
	localSO, ok := so.(*SharedObject)
	if !ok {
		relSO()
		return nil, errors.New("shared object is not local")
	}

	// Validate inbound snapshots against the local storage identity that holds
	// the Space grant. The session transport peer routes the stream but is not
	// necessarily a participant in a local Space.
	validateSnapshotAccess := func(ctx context.Context, state *sobject.SOState) error {
		snapshot := sobject.NewSOStateParticipantHandle(
			a.le,
			a.t.p.sfs,
			soID,
			state,
			localSO.localPriv,
			localSO.localPid,
		)
		_, err := snapshot.GetCheckpoint(ctx)
		return err
	}

	// Report peer admission, recovery, and connections to the object's health,
	// and each peer's advertised state to its tracker.
	soSync := sobject_sync.NewSOSync(
		a.le,
		g.Bus(),
		g.Transport(),
		soID,
		localSO.GetPeerID(),
		localSO.localPriv,
		localSO.soHost,
		sobject_sync.WithPeerState(sobject_sync.HealthObserver(localSO.run.swapHealth), localSO.tkr.recordPeerState),
		validateSnapshotAccess,
	)

	// Exchange the state in a routine of its own, which an accepted invite
	// restarts alone.
	syncRoutine := routine.NewRoutineContainer()
	syncRoutine.SetRoutine(func(runCtx context.Context) error {
		err := soSync.Execute(runCtx)
		if err != nil && runCtx.Err() == nil {
			a.le.WithError(err).WithField("so-id", soID).Warn("so sync exited with error")
		}
		return err
	})

	// Move hosting with each ownership transfer.
	hostingRoutine := routine.NewRoutineContainerWithLogger(a.le.WithField("routine", "account-so-hosting"), routine.WithRetry(providerBackoff))
	hostingRoutine.SetRoutine(func(ctx context.Context) error { return a.watchSOHosting(ctx, soID, localSO) })
	object := &peersync.Object{
		Sync:    syncRoutine,
		Workers: []*routine.RoutineContainer{hostingRoutine},
		Release: func() {
			a.copyProgress.remove(soID)
			relSO()
		},
	}

	// Copy a Space the account replicates alongside its sync.
	if ReplicatesSpace(entry) {
		copyRoutine := routine.NewRoutineContainerWithLogger(a.le.WithField("routine", "account-copy"), routine.WithRetry(providerBackoff))
		exchange := g.Exchange(peerSyncBucketID(ref))
		copyRoutine.SetRoutine(func(ctx context.Context) error {
			return a.runAccountReplicaCopy(ctx, so, &a.copyProgress, exchange)
		})
		object.Workers = append(object.Workers, copyRoutine)
	}
	return object, nil
}

// startInviteServer registers the SO invite SRPC server on the child bus.
// The server handles incoming alpha/so-invite streams from invitees.
func (a *ProviderAccount) startInviteServer(ctx context.Context, g *peersync.Generation) error {
	// Build lookup function: scan all mounted SOs for matching token_hash.
	lookupFn := func(ctx context.Context, tokenHash []byte) (*sobject_invite.InviteLookupResult, error) {
		soList := a.soListCtr.GetValue()
		for _, entry := range soList.GetSharedObjects() {
			so, relSO, err := a.MountSharedObject(ctx, entry.GetRef(), nil)
			if err != nil {
				continue
			}

			localSO, ok := so.(*SharedObject)
			if !ok {
				relSO()
				continue
			}

			soState, err := localSO.soHost.GetHostState(ctx)
			if err != nil {
				relSO()
				continue
			}

			for _, inv := range soState.GetInvites() {
				if bytes.Equal(inv.GetTokenHash(), tokenHash) {
					relSO()
					return a.inviteLookupResult(ctx, localSO, inv)
				}
			}
			relSO()
		}
		return nil, nil
	}

	// Build queue function: hold a redemption for the owner's approval.
	queueFn := func(ctx context.Context, result *sobject_invite.InviteLookupResult, joinResp, storageJoinResp *sobject.SOJoinResponse) error {
		// Mount the invite's shared object.
		so, relSO, err := a.mountListedSharedObject(ctx, result.SharedObjectID)
		if err != nil {
			return err
		}
		if so == nil {
			return errors.New("shared object is not held")
		}
		defer relSO()

		// Persist the request on the shared object.
		return so.QueueJoinRequest(ctx, joinResp, storageJoinResp)
	}

	// Build withdraw function: drop a requester's held redemption.
	withdrawFn := func(ctx context.Context, sharedObjectID string, peerID peer.ID) error {
		// Mount the shared object. An object this account does not hold
		// has no requests.
		so, relSO, err := a.mountListedSharedObject(ctx, sharedObjectID)
		if err != nil || so == nil {
			return err
		}
		defer relSO()

		// Remove the request, if one is still pending.
		return so.WithdrawJoinRequest(ctx, peerID.String())
	}

	// Build held config function: read the config of a Space this account holds.
	heldConfigFn := func(ctx context.Context, sharedObjectID string) (*sobject.SharedObjectConfig, error) {
		// Mount the shared object, or report nothing when it is not held.
		so, relSO, err := a.mountListedSharedObject(ctx, sharedObjectID)
		if err != nil || so == nil {
			return nil, err
		}
		defer relSO()

		// Read its current config from the host state.
		soState, err := so.soHost.GetHostState(ctx)
		if err != nil {
			return nil, err
		}
		return soState.GetConfig(), nil
	}

	// Construct the invite controller with the handlers.
	ctrl, err := sobject_invite.NewInviteController(
		a.le,
		g.Bus(),
		sobject_invite.Handlers{
			Lookup:     lookupFn,
			Enroll:     a.enrollInvitee,
			Leave:      a.acceptSharedObjectLeave,
			Queue:      queueFn,
			Withdraw:   withdrawFn,
			HeldConfig: heldConfigFn,
		},
		[]string{g.PeerID().String()},
	)
	if err != nil {
		return err
	}

	// Run the controller on the child bus until sync stops.
	return g.AddController(ctx, ctrl)
}

// mountListedSharedObject mounts a shared object in the account's list by ID.
// Returns nil when the account does not hold the shared object.
func (a *ProviderAccount) mountListedSharedObject(ctx context.Context, sharedObjectID string) (*SharedObject, func(), error) {
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		ref := entry.GetRef()
		if ref.GetProviderResourceRef().GetId() != sharedObjectID {
			continue
		}
		so, relSO, err := a.MountSharedObject(ctx, ref, nil)
		if err != nil {
			return nil, nil, err
		}
		localSO, ok := so.(*SharedObject)
		if !ok {
			relSO()
			return nil, nil, errors.New("shared object is not local")
		}
		return localSO, relSO, nil
	}
	return nil, nil, nil
}
