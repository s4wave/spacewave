package provider_local

import (
	"context"
	"encoding/hex"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/pairing"
	provider_migration "github.com/s4wave/spacewave/core/provider/migration"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/transport"
	"github.com/s4wave/spacewave/net/link"
	stream_srpc "github.com/s4wave/spacewave/net/stream/srpc"
)

// DeliverAccountTransition accepts only history descending from this account's
// held authority. The new destination peer is authenticated by that history.
// Its transport identity alone grants no access and receives no account data.
func (a *ProviderAccount) DeliverAccountTransition(ctx context.Context, checkpoint *pairing.SharedObject) (*provider_migration.AccountTransitionReceipt, error) {
	// Require the delivered checkpoint to reference
	// this account's settings object.
	stream, err := link.MustGetMountedStreamContext(ctx)
	if err != nil {
		return nil, err
	}
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return nil, err
	}

	// Accept a retained source redirect only for a peer the destination already authorized.
	if sourceID := checkpoint.GetEntry().GetRef().GetProviderResourceRef().GetId(); sourceID != ref.GetProviderResourceRef().GetId() {
		settings, err := a.readAccountSettings(ctx)
		if err != nil {
			return nil, err
		}
		remote := stream.GetPeerID().String()
		for _, accepted := range settings.GetAcceptedMigrations() {
			if accepted.GetDestination().EqualVT(ref.GetProviderResourceRef()) && accepted.GetSource().GetId() == sourceID && accepted.AuthorizesPeer(remote) {
				// This Session already attached to the
				// destination. The retained source redirect
				// no longer needs to be delivered to it.
				return &provider_migration.AccountTransitionReceipt{}, nil
			}
		}
		return nil, errors.New("account redirect belongs to another settings object")
	}

	// Reject a checkpoint whose history is too large to verify.
	if err := validateTransitionBounds(checkpoint); err != nil {
		return nil, err
	}

	// Mount the settings object and hash the delivered history.
	object, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, err
	}
	defer release()
	local := object.(*SharedObject)
	current, err := local.soHost.GetHostState(ctx)
	if err != nil {
		return nil, err
	}

	// Index the delivered history by config hash.
	entries := make(map[string]*sobject.SOConfigChange, len(checkpoint.GetConfigLineage()))
	for _, entry := range checkpoint.GetConfigLineage() {
		hash, err := sobject.HashSOConfigChange(entry)
		if err != nil {
			return nil, err
		}
		entries[hex.EncodeToString(hash)] = entry
	}

	// Import the checkpoint, validating its signed redirect against the stream.
	readEntry := func(_ context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		return entries[hex.EncodeToString(hash)], nil
	}
	suffix, err := sobject.ReadConfigSuffix(ctx, current.GetConfig().GetConfigChainHash(), checkpoint.GetState().GetConfig().GetConfigChainHash(), readEntry)
	if err != nil {
		return nil, err
	}

	// Resolve operation configs from the delivered history, which import has
	// not yet retained, and then from local history.
	readConfig := func(ctx context.Context, hash []byte) (*sobject.SOConfigChange, error) {
		if entry := entries[hex.EncodeToString(hash)]; entry != nil {
			return entry, nil
		}
		return local.soHost.ReadConfigEntry(ctx, hash)
	}

	// Contention with local writes delays the delivery instead of failing it.
	validate := func(ctx context.Context, state *sobject.SOState) error {
		// Decode the imported settings snapshot.
		snapshot := sobject.NewSOStateParticipantHandle(a.le, a.t.p.sfs, local.GetSharedObjectID(), state, local.GetPrivKey(), local.GetPeerID())
		snapshot = snapshot.WithConfigHistory(readConfig)
		settings, err := account_settings.ReadSnapshot(ctx, snapshot)
		if err != nil {
			return err
		}
		transition := settings.GetTransition()
		if err := transition.Validate(); err != nil {
			return err
		}

		// The signed redirect lists Session transport identities.
		// A migrated Session can deliver it without sharing its old
		// local storage key.
		remote := stream.GetPeerID().String()
		if !transition.GetSource().EqualVT(ref.GetProviderResourceRef()) || !transition.AuthorizesPeer(remote) {
			return errors.New("signed account redirect does not authorize this destination peer")
		}
		return nil
	}
	err = sobject.RetryStarvedImport(ctx, func(ctx context.Context) error {
		return local.soHost.ImportPeerSnapshot(ctx, checkpoint.GetState(), suffix, local.GetPeerID(), validate)
	})
	if err != nil {
		return nil, err
	}
	return &provider_migration.AccountTransitionReceipt{}, nil
}

// maxTransitionBytes bounds the encoded size of a delivered shared object: its
// state, at most one sync frame, and its config lineage, at most
// MaxConfigSuffixBytes. It is not the size of one checkpoint.
const maxTransitionBytes = sobject.MaxSyncStateSize + sobject.MaxConfigSuffixBytes

// validateTransitionBounds rejects a delivered shared object whose state and
// config lineage are too large to verify.
func validateTransitionBounds(checkpoint *pairing.SharedObject) error {
	if checkpoint.SizeVT() > maxTransitionBytes || len(checkpoint.GetConfigLineage()) > sobject.MaxConfigSuffixEntries {
		return sobject.ErrConfigHistoryUnavailable
	}
	return nil
}

// deliverAccountTransitions sends retained signed redirects when an old Session
// reconnects. It waits on transport events. Offline clients create no traffic.
func (a *ProviderAccount) deliverAccountTransitions(ctx context.Context, sts *transport.SessionTransport, settings *account_settings.AccountSettings) error {
	// Leave accounts without retained redirects idle.
	if len(settings.GetAcceptedMigrations()) == 0 {
		return nil
	}

	// Resend retained redirects when the Session's transport links change.
	for {
		links, wait := sts.GetLinkSnapshotsWithWait()
		for _, transition := range settings.GetAcceptedMigrations() {
			if !transition.AuthorizesPeer(sts.GetPeerID().String()) {
				continue
			}

			// Index this redirect's Session recipients before walking its links.
			sessionPeers := make(map[string]struct{}, len(transition.GetSessionPeerIds()))
			for _, id := range transition.GetSessionPeerIds() {
				sessionPeers[id] = struct{}{}
			}

			// Deliver the matching recovery object's durable checkpoint.
			for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
				if entry.GetSource() != "migration-recovery" || entry.GetRef().GetProviderResourceRef().GetId() != transition.GetSource().GetId() {
					continue
				}
				object, release, err := a.MountSharedObject(ctx, entry.GetRef(), nil)
				if err != nil {
					return err
				}
				local := object.(*SharedObject)
				checkpoint, err := local.soHost.GetHostState(ctx)
				if err != nil {
					release()
					return err
				}
				lineage, err := local.soHost.ReadConfigLineage(ctx, checkpoint.GetConfig().GetConfigChainHash())
				if err == nil {
					err = local.soHost.WaitDurable(ctx)
				}
				release()
				if err != nil {
					return err
				}
				message := &pairing.SharedObject{Entry: entry, State: checkpoint, ConfigLineage: lineage}
				for _, connection := range links {
					remote := connection.RemotePeerID
					_, authorized := sessionPeers[remote.String()]
					if !authorized || settings.FindAccountSession(remote.String()) != nil {
						continue
					}
					requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
					open := stream_srpc.NewOpenStreamFunc(sts.GetChildBus(), provider_migration.RecoveryProtocol, sts.GetPeerID(), remote, 0)
					_, err := provider_migration.NewSRPCAccountMigrationServiceClient(srpc.NewClient(open)).DeliverAccountTransition(requestCtx, message)
					cancel()
					if err != nil {
						return err
					}
				}
			}
		}
		if err := broadcast.WaitAny(ctx, wait...); err != nil {
			return err
		}
	}
}
