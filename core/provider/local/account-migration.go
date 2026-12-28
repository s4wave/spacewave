package provider_local

import (
	"context"
	"slices"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/provider"
	provider_migration "github.com/s4wave/spacewave/core/provider/migration"
	"github.com/s4wave/spacewave/core/session"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// MergePairingAccount moves the approved source through the destination provider.
func (a *ProviderAccount) MergePairingAccount(
	ctx context.Context,
	mounted session.Session,
	destination provider.ProviderAccount,
	ref *session.SessionRef) (func(context.Context) (*session.SessionRef, error),
	error,
) {
	return provider_migration.Merge(ctx, a, mounted, destination, ref)
}

// MigrationInfo reads the canonical registry and keeps the active Session in the census.
func (a *ProviderAccount) MigrationInfo(ctx context.Context, key crypto.PrivKey) (*provider_migration.Info, error) {
	// Read the settings, receiving reference, storage peer, and local peer.
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return nil, err
	}

	// Build the census from the local Session and storage peer.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return nil, err
	}
	storage, err := a.vol.GetPeer(ctx, true)
	if err != nil {
		return nil, err
	}
	current, err := peer.IDFromPrivateKey(key)
	if err != nil {
		return nil, err
	}
	info := &provider_migration.Info{
		Settings: ref, SessionPeers: []string{current.String()}, ParticipantPeers: []string{current.String(), storage.GetPeerID().String()},
		KeyBundles: make(map[string]*peer.PeerKeyBundle),
		Transition: settings.GetTransition().CloneVT(),
	}

	// Index verified PQ key bundles carried by the active Session and settings.
	addBundle := func(b *peer.PeerKeyBundle) {
		if b == nil {
			return
		}
		if bid, err := peer.IDFromBundle(b); err == nil {
			info.KeyBundles[bid.String()] = b.CloneVT()
		}
	}
	if bpk, ok := key.(peer.BundlePrivKey); ok {
		addBundle(bpk.GetKeyBundle())
	}

	// Add each active member's Session and storage peer to the census.
	for _, member := range settings.GetSessions() {
		if member.GetRevoked() {
			continue
		}
		info.SessionPeers = append(info.SessionPeers, member.GetPeerId())
		info.ParticipantPeers = append(info.ParticipantPeers, member.GetPeerId(), member.GetStoragePeerId())
		addBundle(member.GetPeerKeyBundle())
		addBundle(member.GetStorageKeyBundle())
	}

	// An offline predecessor can follow its original signed redirect after the
	// merging machine leaves. Keep that destination until the predecessor has
	// attached.
	for _, accepted := range settings.GetAcceptedMigrations() {
		for _, b := range accepted.GetSessionKeyBundles() {
			addBundle(b)
		}
		for _, id := range accepted.GetSessionPeerIds() {
			if settings.FindAccountSession(id) == nil && id != current.String() {
				info.PendingSessionPeers = append(info.PendingSessionPeers, id)
				info.SessionPeers = append(info.SessionPeers, id)
			}
		}
	}

	// Sort and deduplicate each peer list.
	slices.Sort(info.PendingSessionPeers)
	info.PendingSessionPeers = slices.Compact(info.PendingSessionPeers)
	slices.Sort(info.SessionPeers)
	info.SessionPeers = slices.Compact(info.SessionPeers)
	slices.Sort(info.ParticipantPeers)
	info.ParticipantPeers = slices.Compact(info.ParticipantPeers)
	return info, nil
}

// CheckMigrationSessions checks the destination's complete current permission set.
// An externally owned Space can block enrollment. The Space is never silently
// omitted.
func (a *ProviderAccount) CheckMigrationSessions(ctx context.Context, transition *provider.AccountTransition, _ crypto.PrivKey, _ crypto.PrivKey) error {
	// Validate the transition and the destination's current settings.
	if err := a.validateMigrationDestination(ctx, transition); err != nil {
		return err
	}
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	if current := settings.FindAccountMigration(transition.GetOperationId()); current != nil && !current.EqualVT(transition) {
		return errors.New("destination already accepted another migration authorization")
	}

	// Require every authorized Session peer to remain active.
	for _, id := range transition.GetSessionPeerIds() {
		if settings.FindAccountSession(id).GetRevoked() {
			return errors.New("a removed destination Session must pair with a new key before merging")
		}
	}

	// Check each mounted object grants the destination Sessions access.
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		object, release, err := a.MountSharedObject(ctx, entry.GetRef(), nil)
		if err != nil {
			return err
		}
		err = provider_migration.CheckObject(ctx, object, transition.GetSessionPeerIds())
		release()
		if err != nil {
			return errors.Wrapf(err, "destination resource %s", entry.GetRef().GetProviderResourceRef().GetId())
		}
	}
	return nil
}

// AcceptMigrationSessions durably authorizes each returning Session peer before
// source retirement. Its storage identity is bound only after possession is proven.
func (a *ProviderAccount) AcceptMigrationSessions(ctx context.Context, transition *provider.AccountTransition, sourceKey, destinationKey crypto.PrivKey) error {
	// Validate the transition and lock replica authorization against mutations.
	if err := a.CheckMigrationSessions(ctx, transition, sourceKey, destinationKey); err != nil {
		return err
	}
	release, err := a.replicaAuth.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	bundles := make(map[string]*peer.PeerKeyBundle, len(transition.GetSessionKeyBundles()))
	for _, b := range transition.GetSessionKeyBundles() {
		if b == nil {
			continue
		}
		bid, err := peer.IDFromBundle(b)
		if err != nil {
			return err
		}
		bundles[bid.String()] = b
	}
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		object, releaseObject, err := a.MountSharedObject(ctx, entry.GetRef(), nil)
		if err != nil {
			return err
		}
		_, err = provider_migration.AuthorizeObjectWithBundles(ctx, object, transition.GetSessionPeerIds(), bundles, "", "")
		releaseObject()
		if err != nil {
			return err
		}
	}

	// Commit the accepted migration into the account settings.
	return a.commitMigrationSettings(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_AcceptAccountMigration{AcceptAccountMigration: transition},
	})
}

// CommitAccountTransition publishes the signed redirect while retaining source data.
func (a *ProviderAccount) CommitAccountTransition(ctx context.Context, transition *provider.AccountTransition, _, _ crypto.PrivKey) error {
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	if !transition.GetSource().EqualVT(ref.GetProviderResourceRef()) {
		return errors.New("account transition belongs to another source")
	}
	return a.commitMigrationSettings(ctx, &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_CommitAccountTransition{CommitAccountTransition: transition},
	})
}

func (a *ProviderAccount) commitMigrationSettings(ctx context.Context, op *account_settings.AccountSettingsOp) error {
	// Mount the settings object and commit the operation.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}

	// Mount the settings object and commit the operation.
	object, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()
	return commitAccountSettingsOp(ctx, object, op)
}

// SpaceBus returns the bus this account's Spaces resolve their operation
// types on.
func (a *ProviderAccount) SpaceBus() bus.Bus {
	return a.t.p.b
}

func (a *ProviderAccount) validateMigrationDestination(ctx context.Context, transition *provider.AccountTransition) error {
	// Validate the transition and require this account as the destination.
	if err := transition.Validate(); err != nil {
		return err
	}
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	if !transition.GetDestination().EqualVT(ref.GetProviderResourceRef()) || transition.GetDestinationEndpoint() != "" {
		return errors.New("migration belongs to another destination account")
	}
	return nil
}

// ImportMigrationObject copies the accepted data before publishing its verified
// checkpoint. Source blocks and grants remain available after failure or retry.
func (a *ProviderAccount) ImportMigrationObject(
	ctx context.Context,
	source provider_migration.Account,
	object sobject.SharedObject,
	entry *sobject.SharedObjectListEntry,
	state *sobject.SOState,
) error {
	// Create the destination block store for the migrated object.
	id := entry.GetRef().GetProviderResourceRef().GetId()
	blockID := SobjectBlockStoreID(id)
	if _, err := a.CreateBlockStore(ctx, blockID); err != nil && !errors.Is(err, bstore.ErrBlockStoreExists) {
		return err
	}

	// Mount the destination block store for the copy.
	ref := sobject.NewSharedObjectRef(a.GetProviderID(), a.GetAccountID(), id, blockID)
	blocksRef := &bstore.BlockStoreRef{ProviderResourceRef: ref.GetProviderResourceRef().CloneVT()}
	blocksRef.ProviderResourceRef.Id = blockID
	blocks, release, err := a.MountBlockStore(ctx, blocksRef, nil)
	if err != nil {
		return err
	}
	defer release()

	// Copy the World and payloads of a Space, which keeps its state.
	var hold func(context.Context) error
	if entry.GetMeta().GetBodyType() == "space" {
		roots, err := provider_migration.Roots(ctx, a.le, source.SpaceBus(), a.t.p.sfs, object, entry.GetRef(), state)
		if err != nil {
			return err
		}
		copied, err := provider_migration.CopyRoots(ctx, object.GetBlockStore(), roots, blocks, nil)
		if err != nil {
			return err
		}
		if copied != nil {
			defer copied.Release()
		}
		if err := a.migrationStep(ctx, migrationCopied); err != nil {
			return err
		}

		// Hold the copied World and payloads under the import root before
		// the object is listed, until the Space's Adapter holds each.
		//
		// Invariants, which the Volume's collector relies on to free
		// nothing the migrated Space needs:
		//
		//  1. The copy's stage holds every copied block from its first put
		//     until the import root holds its root: the stage is released
		//     only by the deferred release, after the hold is written and
		//     the stage is checked.
		//  2. The hold is written after the object's first host state and
		//     before its listing, so a crash or error between them leaves an
		//     unlisted id with state and held roots, which a retry adopts,
		//     and never a listed Space nothing holds. A create of the id
		//     after the import returned releases those roots with the
		//     abandoned state, so its new lifetime starts with an empty
		//     bucket. The create fails while the import runs. A delete releases
		//     the bucket's roots only after it unlists the id, and one that
		//     runs between the hold and the listing fails the listing, so no
		//     listed Space loses the hold. The stage's roots live outside the
		//     bucket, so that release cannot drop them either.
		//  3. The stage is checked after the hold: a process that stalled
		//     past the stage's lease and the grace period may have lost the
		//     copied graph, and the import then fails before listing, so a
		//     retry copies again.
		//  4. The import adds holds and releases none. The Adapter's trim
		//     releases the World only when it moves the replay base onto it,
		//     and a payload only when the replay payloads root holds it
		//     (space_world.HoldImport), read under the root lock at the
		//     move. A trim of an earlier install, even one gathered before
		//     the hold or landing after the import returns, keeps them. So
		//     every failure after the listing, such as the catalog write's,
		//     leaves the listed id holding them, and a retry finds them held.
		hold = func(ctx context.Context) error {
			if err := space_world.HoldImport(ctx, blocks, roots...); err != nil {
				return err
			}
			if copied != nil {
				if err := copied.CheckHeld(ctx, roots...); err != nil {
					return err
				}
			}
			return a.migrationStep(ctx, migrationHeld)
		}
	}

	// Mount the enrolled object with the source's config lineage.
	var lineage []*sobject.SOConfigChange
	if host, ok := object.(sobject.InviteHost); ok {
		lineage, err = host.GetSOHost().ReadConfigLineage(ctx, state.GetConfig().GetConfigChainHash())
		if err != nil {
			return err
		}
	}
	generation, err := a.mountEnrolledSO(ctx, id, entry.GetMeta(), entry.GetSource(), nil, state, lineage, hold)
	if err != nil {
		return err
	}

	// Publish the catalog entry at the new generation.
	next := entry.CloneVT()
	next.Ref = ref
	next.Generation = generation
	return a.publishAccountCatalogEntry(ctx, next, false)
}

// migrationStep identifies a point of a migration import a test can act at.
type migrationStep int

const (
	// migrationCopied follows the copy, while its stage alone holds the
	// copied World.
	migrationCopied migrationStep = iota
	// migrationHeld follows the import root's hold, before the listing.
	migrationHeld
)

// migrationStep runs the account's test hook at step, if one is set.
func (a *ProviderAccount) migrationStep(ctx context.Context, step migrationStep) error {
	if a.migrationHook == nil {
		return nil
	}
	return a.migrationHook(ctx, step)
}

var (
	_ pairing.AccountMerger      = (*ProviderAccount)(nil)
	_ provider_migration.Account = (*ProviderAccount)(nil)
)
