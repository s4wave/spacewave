package provider_local

import (
	"context"
	stderrors "errors"
	"slices"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/routine"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/provider/local/peersync"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/peer"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
)

// publishAccountCatalogEntry commits catalog changes through canonical settings.
// The automatically created settings object is published by account enrollment.
func (a *ProviderAccount) publishAccountCatalogEntry(ctx context.Context, entry *sobject.SharedObjectListEntry, deleted bool) error {
	// The settings object never lists itself.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	if ref.EqualVT(entry.GetRef()) {
		if deleted {
			return errors.New("cannot delete canonical account settings")
		}
		return nil
	}

	// Commit the entry through the mounted settings object.
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()
	return commitAccountSettingsOp(ctx, so, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_UpsertCatalogEntry{
			UpsertCatalogEntry: &account_settings.AccountCatalogEntry{Entry: entry.CloneVT(), Deleted: deleted},
		},
	})
}

// runAccountReplicaSync reacts to settings and local inventory changes. Network
// failures use the owning routine's backoff. Unchanged accounts produce no
// traffic.
func (a *ProviderAccount) runAccountReplicaSync(ctx context.Context, g *peersync.Generation) error {
	// Deliver account transitions as the settings change.
	delivery := routine.NewStateRoutineContainerWithLoggerVT[*account_settings.AccountSettings](
		a.le.WithField("routine", "account-transition-delivery"),
		routine.WithRetry(providerBackoff),
	)
	delivery.SetStateRoutine(func(ctx context.Context, settings *account_settings.AccountSettings) error {
		return a.deliverAccountTransitions(ctx, g.Transport(), settings)
	})
	delivery.SetContext(ctx, false)
	defer func() {
		if exited, _, _ := delivery.SetStateRoutine(nil); exited != nil {
			<-exited
		}
	}()

	// Watch the settings object.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()
	states, releaseStates, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		return err
	}
	defer releaseStates()

	// Reconcile the replica on each settings change.
	var snapshot sobject.SharedObjectStateSnapshot
	for {
		// Catalog mutations wake this same owner through the settings state.
		snapshot, err = states.WaitValueChange(ctx, snapshot, nil)
		if err != nil {
			return err
		}
		if snapshot != nil {
			settings, err := account_settings.ReadSnapshot(ctx, snapshot)
			if err != nil {
				return err
			}
			if err := a.reconcileAccountReplica(ctx, g, ref.GetProviderResourceRef().GetId(), settings, a.soListCtr.GetValue()); err != nil {
				return err
			}
			delivery.SetState(settings)
		}
	}
}

// reconcileAccountReplica follows approved membership and discovers new objects
// through their native owner service. Inventory metadata never supplies trust.
func (a *ProviderAccount) reconcileAccountReplica(
	ctx context.Context,
	g *peersync.Generation,
	settingsID string,
	settings *account_settings.AccountSettings,
	list *sobject.SharedObjectList,
) error {
	// Only an active Session of the account follows its membership and keeps
	// links for it.
	localPeer := g.PeerID().String()
	self := settings.FindAccountSession(localPeer)
	if self == nil || self.GetRevoked() {
		return a.peerSync.HoldAccountPeers(ctx, nil)
	}
	members, revoked, err := a.linkAccountSessions(ctx, localPeer, settings)
	if err != nil {
		return err
	}

	// Take the revoked Sessions out of the account's objects.
	for _, member := range revoked {
		if err := a.revokeAccountReplicaAccess(ctx, settings, member); err != nil {
			return err
		}
	}

	// Apply the catalog to the local list, then fetch the objects it lacks.
	missing, err := a.reconcileAccountCatalog(ctx, settingsID, settings, list)
	if err != nil {
		return err
	}

	// Install each missing object. One that no peer serves does not hold
	// back the rest, and is reported at the end so the next pass retries
	// the object.
	installed := false
	var failed []error
	for _, entry := range missing {
		if err := a.fetchAccountReplicaObject(ctx, g, settingsID, entry, members); err != nil {
			failed = append(failed, errors.Wrapf(err, "install shared object %s", entry.GetRef().GetProviderResourceRef().GetId()))
			continue
		}
		installed = true
	}
	if installed {
		for _, member := range settings.GetSessions() {
			if member.GetRevoked() {
				if err := a.revokeAccountReplicaAccess(ctx, settings, member); err != nil {
					return stderrors.Join(append(failed, err)...)
				}
			}
		}
	}
	return stderrors.Join(failed...)
}

// reconcileAccountCatalog republishes local objects the catalog lacks,
// removes local objects of a deleted generation, applies catalog metadata,
// and returns the live catalog entries not held locally.
//
// A generation a tombstone deleted stays deleted: the reconcile removes a
// local object whose generation is in its id's deleted set and never
// republishes one. Empty is a generation like any other, for objects made
// before generations. A local object of another live generation than the
// catalog's is kept untouched. The catalog's object is not installed over
// it. Every removal and metadata change decides under the account lock that
// the object is still of the generation it planned against, so a create
// that lands after list was read is never touched.
func (a *ProviderAccount) reconcileAccountCatalog(
	ctx context.Context,
	settingsID string,
	settings *account_settings.AccountSettings,
	list *sobject.SharedObjectList) ([]*sobject.SharedObjectListEntry,
	error,
) {
	// Recover locally created objects whose catalog publication was
	// interrupted: an object the catalog lacks, or one created under the id
	// of an earlier object whose tombstone is the record, unless the local
	// generation itself was deleted.
	local := make(map[string]*sobject.SharedObjectListEntry, len(list.GetSharedObjects()))
	for _, entry := range list.GetSharedObjects() {
		id := entry.GetRef().GetProviderResourceRef().GetId()
		local[id] = entry
		catalog := settings.FindCatalogEntry(id)
		unpublished := catalog == nil || (catalog.GetDeleted() && !catalog.DeletesGeneration(entry.GetGeneration()))
		if unpublished && id != settingsID {
			if err := a.publishAccountCatalogEntry(ctx, entry, false); err != nil {
				return nil, err
			}
		}
	}

	// Reconcile deletions and presentation changes, collecting new objects.
	var missing []*sobject.SharedObjectListEntry
	for _, catalog := range settings.GetCatalog() {
		entry := catalog.GetEntry()
		id := entry.GetRef().GetProviderResourceRef().GetId()
		if entry.GetRef().GetProviderResourceRef().GetProviderAccountId() != a.GetAccountID() ||
			entry.GetRef().GetProviderResourceRef().GetProviderId() != a.GetProviderID() {
			return nil, errors.New("catalog object belongs to another account")
		}
		current := local[id]
		if current != nil && id != settingsID {
			// Remove a local object of a deleted generation.
			if catalog.DeletesGeneration(current.GetGeneration()) {
				if err := a.deleteListedGeneration(ctx, id, current.GetGeneration()); err != nil {
					return nil, err
				}
				continue
			}

			// Keep a local object of another live generation. A
			// tombstone record's generation is not compared: the
			// generation identifies only the tombstone that
			// replaced the record.
			if !catalog.GetDeleted() && current.GetGeneration() != entry.GetGeneration() {
				a.le.WithField("sobject-id", id).Warn("keeping local shared object of another generation than the account catalog's")
				continue
			}
		}
		if catalog.GetDeleted() {
			continue
		}
		if current != nil {
			if !current.GetMeta().EqualVT(entry.GetMeta()) {
				if err := a.replayCatalogMeta(ctx, id, entry); err != nil {
					return nil, err
				}
			}
			continue
		}
		missing = append(missing, entry)
	}
	return missing, nil
}

// replayCatalogMeta applies the catalog entry's metadata to the local object
// of the entry's generation, without publishing it back.
func (a *ProviderAccount) replayCatalogMeta(ctx context.Context, id string, entry *sobject.SharedObjectListEntry) error {
	return a.onListedGeneration(ctx, id, entry.GetGeneration(), func() error {
		return a.editListedSharedObjectLocked(ctx, id, func(listed *sobject.SharedObjectListEntry) bool {
			if listed.GetMeta().EqualVT(entry.GetMeta()) {
				return false
			}
			listed.Meta = entry.GetMeta().CloneVT()
			return true
		})
	})
}

// fetchAccountReplicaObject tries each approved account peer with a bounded
// request, allowing a third replica to serve while the original client is offline.
func (a *ProviderAccount) fetchAccountReplicaObject(
	ctx context.Context,
	g *peersync.Generation,
	settingsID string,
	entry *sobject.SharedObjectListEntry,
	members []*account_settings.AccountSession,
) error {
	// Use the transport's live links before waiting on an offline original.
	// Requests remain sequential because issuing owner grants can mutate a
	// SharedObject's configuration lineage on the serving replica.
	peers := make([]peer.ID, 0, len(members))
	for _, member := range members {
		remote, err := peer.ParsePeerID(member.GetPeerId())
		if err != nil {
			return err
		}
		peers = append(peers, remote)
	}
	online := onlinePeers(g.Transport(), peers)
	slices.SortStableFunc(members, func(a, b *account_settings.AccountSession) int {
		if online[a.GetPeerId()] == online[b.GetPeerId()] {
			return 0
		}
		if online[a.GetPeerId()] {
			return -1
		}
		return 1
	})

	// Request each approved replica through the generation bus.
	var lastErr error
	for _, member := range members {
		remote, err := peer.ParsePeerID(member.GetPeerId())
		if err != nil {
			return err
		}
		requestCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		open := stream_srpc.NewOpenStreamFunc(g.Bus(), accountReplicaProtocol, g.PeerID(), remote, 0)
		object, err := NewSRPCAccountReplicaServiceClient(srpc.NewClient(open)).FetchObject(requestCtx, &AccountReplicaObjectRequest{
			SettingsId: settingsID, ObjectId: entry.GetRef().GetProviderResourceRef().GetId(),
		})
		cancel()
		if err != nil {
			lastErr = err
			continue
		}
		if !object.GetEntry().GetRef().EqualVT(entry.GetRef()) {
			return errors.New("account peer returned a different object")
		}
		return a.installPairingObject(ctx, &pairing.AccountOffer{AccountId: a.GetAccountID(), SettingsId: settingsID, StoragePeerId: member.GetStoragePeerId()}, object)
	}
	if lastErr == nil {
		lastErr = errors.New("no other active account Session can provide the object")
	}
	return errors.Wrap(lastErr, "fetch account object "+entry.GetRef().GetProviderResourceRef().GetId())
}

// linkAccountSessions keeps a link to each other active Session of the account,
// and to the Sessions of an account that moved here: its offline Devices already
// have approved keys, and the link brings them the redirect before they know this
// account's Sessions. It returns the active and the revoked other Sessions.
func (a *ProviderAccount) linkAccountSessions(
	ctx context.Context,
	localPeer string,
	settings *account_settings.AccountSettings,
) (members, revoked []*account_settings.AccountSession, err error) {
	// Sort the other Sessions.
	var ids []string
	for _, member := range settings.GetSessions() {
		switch {
		case member.GetPeerId() == localPeer:
		case member.GetRevoked():
			revoked = append(revoked, member)
		default:
			members = append(members, member)
			ids = append(ids, member.GetPeerId())
		}
	}

	// Add the Sessions of the accounts that moved here.
	for _, migration := range settings.GetAcceptedMigrations() {
		for _, id := range migration.GetSessionPeerIds() {
			if id != localPeer && !settings.FindAccountSession(id).GetRevoked() {
				ids = append(ids, id)
			}
		}
	}

	// Drop the links to the revoked ones, then link the others. A Space that
	// lists a revoked peer as a participant still holds its own link.
	for _, member := range revoked {
		remote, err := peer.ParsePeerID(member.GetPeerId())
		if err != nil {
			return nil, nil, err
		}
		a.peerSync.DropPeer(remote)
	}
	peers := make([]peer.ID, 0, len(ids))
	for _, id := range ids {
		remote, err := peer.ParsePeerID(id)
		if err != nil {
			return nil, nil, err
		}
		peers = append(peers, remote)
	}
	return members, revoked, a.peerSync.HoldAccountPeers(ctx, peers)
}

// onlinePeers reports which of peers st links to now.
func onlinePeers(st *transport.SessionTransport, peers []peer.ID) map[string]bool {
	linked, _ := st.GetLinkedPeerIDsSnapshotWithWait(peers)
	online := make(map[string]bool, len(linked))
	for id := range linked {
		online[id.String()] = true
	}
	return online
}
