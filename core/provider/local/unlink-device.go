package provider_local

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrDeviceNotLinked is returned when a peer is neither a Session nor a paired
// Device of the account.
var ErrDeviceNotLinked = errors.New("peer is not a session or paired device of this account")

// UnlinkDevice removes a paired device from the account settings SO and
// revokes its SO participant access on all shared objects, with any invite it
// has not redeemed. That includes the storage peer that writes for it, unless
// the storage peer also writes for another session. It forgets the Device last,
// so a call that failed partway can be repeated.
func (a *ProviderAccount) UnlinkDevice(ctx context.Context, remotePeerID peer.ID) error {
	// Hold the replica auth lock until unlinking finishes.
	release, err := a.replicaAuth.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Resolve the account settings and the peer identity to revoke.
	remotePeerIDStr := remotePeerID.String()
	accountSettingsRef, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return errors.Wrap(err, "get account settings ref")
	}
	accountSettingsID := accountSettingsRef.GetProviderResourceRef().GetId()
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	identities := []string{remotePeerIDStr}

	// Refuse a peer that is not a Session, paired Device, or stale non-self
	// participant of the account settings SharedObject.
	member := settings.FindAccountSession(remotePeerIDStr)
	paired := findPairedDevice(settings, remotePeerIDStr)
	if member == nil && paired == nil {
		// Never treat this device's own storage identity or mounted Sessions as orphans.
		volPeer, volErr := a.vol.GetPeer(ctx, true)
		if volErr != nil {
			return volErr
		}
		isOwn := volPeer.GetPeerID().String() == remotePeerIDStr
		if !isOwn {
			for _, own := range a.ownSessionPeers(ctx) {
				if own.String() == remotePeerIDStr {
					isOwn = true
					break
				}
			}
		}
		if isOwn {
			return errors.Wrap(ErrDeviceNotLinked, remotePeerIDStr)
		}

		// Mount account settings read-only and verify remotePeerIDStr participates.
		so, relSO, mountErr := a.MountSharedObject(ctx, accountSettingsRef, nil)
		if mountErr != nil {
			return mountErr
		}
		localSO, ok := so.(*SharedObject)
		var orphan bool
		if ok {
			state, stateErr := localSO.soHost.GetHostState(ctx)
			if stateErr != nil {
				relSO()
				return stateErr
			}
			orphan = slices.ContainsFunc(state.GetConfig().GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
				return p.GetPeerId() == remotePeerIDStr
			})
		}
		relSO()
		if !orphan {
			return errors.Wrap(ErrDeviceNotLinked, remotePeerIDStr)
		}
	}

	// Revoke the session member and release its replica peer.
	if member != nil {
		writer, err := a.vol.GetPeer(ctx, true)
		if err != nil {
			return err
		}
		if member.GetRevokedByStoragePeerId() != "" && member.GetRevokedByStoragePeerId() != writer.GetPeerID().String() {
			return errors.New("this Session's removal is already being completed by another replica")
		}
		storageShared := false
		for _, other := range settings.GetSessions() {
			if other.GetPeerId() != remotePeerIDStr && !other.GetRevoked() && other.GetStoragePeerId() == member.GetStoragePeerId() {
				storageShared = true
				break
			}
		}
		if !storageShared && member.GetStoragePeerId() != remotePeerIDStr {
			identities = append(identities, member.GetStoragePeerId())
		}

		// Commit revocation before removing grants so concurrent discovery fails
		// closed. If the account settings key is exposed behind the peer being
		// revoked, remove its participants first so the key rotates cleanly.
		next := member.CloneVT()
		next.Revoked = true
		next.RevokedByStoragePeerId = writer.GetPeerID().String()
		so, releaseSO, err := a.MountSharedObject(ctx, accountSettingsRef, nil)
		if err != nil {
			return err
		}
		revokeOp := &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpsertAccountSession{UpsertAccountSession: next},
		}
		err = commitAccountSettingsOp(ctx, so, revokeOp)
		if errors.Is(err, sobject.ErrKeyRotationShared) {
			if revokeErr := a.revokeSOPeers(ctx, so, remotePeerIDStr, identities, nil); revokeErr == nil {
				err = commitAccountSettingsOp(ctx, so, revokeOp)
			}
		}
		releaseSO()
		if err != nil {
			return err
		}
		settings, err = a.readAccountSettings(ctx)
		if err != nil {
			return err
		}
		if accepted := settings.FindAccountSession(remotePeerIDStr); accepted.GetRevokedByStoragePeerId() != next.GetRevokedByStoragePeerId() {
			return errors.New("another replica owns this Session's removal")
		}
	}
	a.peerSync.DropPeer(remotePeerID)

	// Revoke the peer on every shared object, then forget the paired device in
	// the account settings, which come last.
	entries := slices.Clone(a.soListCtr.GetValue().GetSharedObjects())
	slices.SortStableFunc(entries, func(x, y *sobject.SharedObjectListEntry) int {
		isSettings := func(e *sobject.SharedObjectListEntry) int {
			if e.GetRef().GetProviderResourceRef().GetId() == accountSettingsID {
				return 1
			}
			return 0
		}
		return isSettings(x) - isSettings(y)
	})
	var recorded map[string][]string
	if member == nil {
		recorded = recordedStoragePeers(settings)
	}
	for _, entry := range entries {
		ref := entry.GetRef()
		soID := ref.GetProviderResourceRef().GetId()

		so, relSO, err := a.MountSharedObject(ctx, ref, nil)
		if err != nil {
			return errors.Wrap(err, "mount object for unlink: "+soID)
		}

		if err := a.revokeSOPeers(ctx, so, remotePeerIDStr, identities, recorded); err != nil {
			relSO()
			return errors.Wrap(err, "revoke object access: "+soID)
		}

		if soID == accountSettingsID && (member != nil || paired != nil) {
			if paired != nil {
				if err := a.queueRemovePairedDevice(ctx, so, remotePeerIDStr); err != nil {
					relSO()
					return errors.Wrap(err, "remove paired device")
				}
			}
			if err := a.queueRemoveSessionPresentation(ctx, so, remotePeerIDStr); err != nil {
				relSO()
				return errors.Wrap(err, "remove session presentation")
			}
		}

		relSO()
	}

	return nil
}

func (a *ProviderAccount) queueRemoveSessionPresentation(
	ctx context.Context,
	so sobject.SharedObject,
	peerID string,
) error {
	// Marshal the remove-session-presentation operation and queue it.
	removeOp := &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_RemoveSessionPresentation{
			RemoveSessionPresentation: &account_settings.RemoveSessionPresentationOp{
				PeerId: peerID,
			},
		},
	}
	opData, err := removeOp.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal remove session presentation op")
	}
	if _, _, err := so.QueueOperation(ctx, opData); err != nil {
		return errors.Wrap(err, "queue remove session presentation operation")
	}
	return nil
}

// queueRemovePairedDevice queues a RemovePairedDevice operation on the
// given (already-mounted) shared object.
func (a *ProviderAccount) queueRemovePairedDevice(
	ctx context.Context,
	so sobject.SharedObject,
	remotePeerIDStr string,
) error {
	// Marshal the remove-paired-device operation.
	removeOp := &account_settings.AccountSettingsOp{
		Op: &account_settings.AccountSettingsOp_RemovePairedDevice{
			RemovePairedDevice: &account_settings.RemovePairedDeviceOp{
				PeerId: remotePeerIDStr,
			},
		},
	}
	opData, err := removeOp.MarshalVT()
	if err != nil {
		return errors.Wrap(err, "marshal remove paired device op")
	}

	// Queue the remove-paired-device operation on the mounted shared object.
	if _, _, err := so.QueueOperation(ctx, opData); err != nil {
		return errors.Wrap(err, "queue remove paired device operation")
	}
	return nil
}

// revokeSOPeers revokes the live invites that target sessionPeerID and removes
// identities from an already-mounted shared object in one config change. When
// recorded is set, it maps each session to its recorded storage peers, and
// revokeSOPeers also removes the storage peers that write for sessionPeerID,
// unless they write for another participating session too. The caller holds
// replicaAuth.
func (a *ProviderAccount) revokeSOPeers(
	ctx context.Context,
	so sobject.SharedObject,
	sessionPeerID string,
	identities []string,
	recorded map[string][]string,
) error {
	// Require the mounted object to be a local shared object.
	localSO, ok := so.(*SharedObject)
	if !ok {
		return errors.New("unexpected shared object type")
	}

	// Read the volume peer and its private key for the removal signature.
	volPeer, err := a.vol.GetPeer(ctx, true)
	if err != nil {
		return errors.Wrap(err, "get volume peer")
	}
	volPriv, err := volPeer.GetPrivKey(ctx)
	if err != nil {
		return errors.Wrap(err, "get volume private key")
	}

	// Revoke unredeemed invites first, so the peer cannot join after its removal.
	state, err := localSO.soHost.GetHostState(ctx)
	if err != nil {
		return err
	}
	for _, invite := range state.GetInvites() {
		if invite.GetTargetPeerId() != sessionPeerID || invite.GetRevoked() {
			continue
		}
		if err := localSO.RevokeInvite(ctx, volPriv, invite.GetInviteId()); err != nil {
			return errors.Wrap(err, "revoke invite")
		}
	}

	// Remove the peers' participant configs and grants, reading the bindings
	// after the invites closed so a redemption that won the race is included.
	if recorded != nil {
		if state, err = localSO.soHost.GetHostState(ctx); err != nil {
			return err
		}
		peers, err := localSO.soHost.ReadDevicePeers(ctx, state, sessionPeerID, recorded)
		if err != nil {
			return err
		}
		if len(peers.Siblings) == 0 {
			identities = append(slices.Clone(identities), peers.Storage...)
		}
	}
	_, err = sobject.RemoveSOParticipants(ctx, localSO.soHost, identities, volPriv, nil)
	return err
}
