package provider_local

import (
	"context"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/core/pairing"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// readAccountSettings reads the canonical local account state.
func (a *ProviderAccount) readAccountSettings(ctx context.Context) (*account_settings.AccountSettings, error) {
	// Resolve the settings object reference.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return nil, err
	}

	// Mount the settings object and decode its state.
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return nil, err
	}
	defer release()

	// Decode the settings state.
	snapshot, err := so.GetSharedObjectState(ctx)
	if err != nil {
		return nil, err
	}
	settings, err := account_settings.ReadSnapshot(ctx, snapshot)
	return settings, err
}

// commitAccountSettingsOp writes op and waits for a readable snapshot whose
// replay applied it.
func commitAccountSettingsOp(ctx context.Context, so sobject.SharedObject, op *account_settings.AccountSettingsOp) error {
	// Fail fast when an exposed local key cannot rotate, instead of hanging inside SOHost.lockToEncrypt.
	if host, ok := so.(sobject.InviteHost); ok {
		if rotator, ok := so.(sobject.KeyEpochRotator); ok {
			state, err := host.GetSOHost().GetHostState(ctx)
			if err != nil {
				return err
			}
			exposure, err := host.GetSOHost().KeyExposure(ctx, state)
			if err != nil {
				return err
			}
			if exposure == sobject.SOKeyExposed {
				if _, rotErr := rotator.RotateKeyEpoch(ctx); rotErr != nil {
					return errors.Wrap(rotErr, "account settings key is exposed and cannot rotate locally; revoke the blocking peer with spacewave session revoke")
				}
			}
		}
	}
	data, err := op.MarshalVT()
	if err != nil {
		return err
	}
	_, err = sobject.WriteOperation(ctx, so, data, account_settings.ProcessAccountSettingsOps)
	return err
}

// pairingEnrollmentMembers builds the AccountSession records authorized by an
// enrollment, carrying each PQ peer's verified PeerKeyBundle when present.
func pairingEnrollmentMembers(enrollment *pairing.Enrollment, source, receiving peer.ID) []*account_settings.AccountSession {
	offer, identity := enrollment.Offer, enrollment.Identity
	members := []*account_settings.AccountSession{
		{
			PeerId:        source.String(),
			StoragePeerId: offer.GetStoragePeerId(),
			PeerKeyBundle: offer.GetPeerKeyBundle().CloneVT(),
		},
		{
			PeerId:           identity.GetSessionProof().GetResponderPeerId(),
			StoragePeerId:    identity.GetStorageProof().GetResponderPeerId(),
			PeerKeyBundle:    identity.GetSessionProof().GetSignature().GetKeyBundle().CloneVT(),
			StorageKeyBundle: identity.GetStorageProof().GetSignature().GetKeyBundle().CloneVT(),
		},
	}
	if enrollment.Choice.Merging() {
		var receivingBundle *peer.PeerKeyBundle
		switch enrollment.Choice.GetOutcome() {
		case pairing.AccountOutcome_AccountOutcome_MERGE_INTO_OFFERED:
			receivingBundle = enrollment.Choice.GetReceivingAccount().GetPeerKeyBundle().CloneVT()
		case pairing.AccountOutcome_AccountOutcome_MERGE_INTO_RECEIVING:
			receivingBundle = enrollment.Choice.GetOfferedAccount().GetPeerKeyBundle().CloneVT()
		}
		members = append(members, &account_settings.AccountSession{
			PeerId:           receiving.String(),
			StoragePeerId:    identity.GetStorageProof().GetResponderPeerId(),
			PeerKeyBundle:    receivingBundle,
			StorageKeyBundle: identity.GetStorageProof().GetSignature().GetKeyBundle().CloneVT(),
		})
	}
	return members
}

// registerPairingReplicas publishes the approved identity bindings before
// exporting settings, so every client learns the same account membership.
func (a *ProviderAccount) registerPairingReplicas(ctx context.Context, enrollment *pairing.Enrollment, source, receiving peer.ID) error {
	// Build the member list from both proof identities.
	members := pairingEnrollmentMembers(enrollment, source, receiving)

	// Reject a member that a previous enrollment removed.
	settings, err := a.readAccountSettings(ctx)
	if err != nil {
		return err
	}
	for _, member := range members {
		if settings.FindAccountSession(member.GetPeerId()).GetRevoked() {
			return errors.New("removed Session must pair with a new identity")
		}
	}

	// Mount the settings object for the enrollment operations.
	ref, err := a.GetAccountSettingsRef(ctx)
	if err != nil {
		return err
	}
	so, release, err := a.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()

	// Publish each approved member binding durably.
	for _, member := range members {
		if err := commitAccountSettingsOp(ctx, so, &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpsertAccountSession{UpsertAccountSession: member},
		}); err != nil {
			return errors.Wrap(err, "register account replica")
		}
	}

	// Name the receiving Session with the label its client sent.
	if label := enrollment.RemoteLabel; label != "" {
		if err := commitAccountSettingsOp(ctx, so, &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpsertSessionPresentation{
				UpsertSessionPresentation: &account_settings.SessionPresentation{
					PeerId:     members[1].GetPeerId(),
					Label:      label,
					DeviceType: "linked",
				},
			},
		}); err != nil {
			return errors.Wrap(err, "name paired Session")
		}
	}

	// Seed existing objects through the same catalog operation used by creation.
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		if err := commitAccountSettingsOp(ctx, so, &account_settings.AccountSettingsOp{
			Op: &account_settings.AccountSettingsOp_UpsertCatalogEntry{
				UpsertCatalogEntry: &account_settings.AccountCatalogEntry{Entry: entry.CloneVT()},
			},
		}); err != nil {
			return errors.Wrap(err, "publish account catalog")
		}
	}
	return nil
}

// enrollAccountMemberObject grants stored, approved bindings before exporting
// one durable checkpoint. The caller validates each member's current membership.
func (a *ProviderAccount) enrollAccountMemberObject(
	ctx context.Context,
	entry *sobject.SharedObjectListEntry,
	members ...*account_settings.AccountSession,
) (*pairing.SharedObject, error) {
	// Require every binding to be approved before issuing any grant.
	for _, member := range members {
		if member == nil || member.GetRevoked() {
			return nil, errors.New("account Session is not authorized")
		}
	}

	// Mount the object and resolve the volume's owner key.
	so, release, err := a.MountSharedObject(ctx, entry.GetRef(), nil)
	if err != nil {
		return nil, err
	}
	defer release()
	local := so.(*SharedObject)
	owner, err := a.vol.GetPeer(ctx, true)
	if err != nil {
		return nil, err
	}
	key, err := owner.GetPrivKey(ctx)
	if err != nil {
		return nil, err
	}

	// Grant each approved Session and its storage identity before the export.
	// The storage identity writes for the Session, which never builds on the
	// checkpointer's edits, so the Session leaves the trimming roster.
	var sessions []string
	for _, member := range members {
		type participantEntry struct {
			id     string
			bundle *peer.PeerKeyBundle
		}
		for _, p := range []participantEntry{
			{id: member.GetPeerId(), bundle: member.GetPeerKeyBundle()},
			{id: member.GetStoragePeerId(), bundle: member.GetStorageKeyBundle()},
		} {
			var (
				participant peer.ID
				publicKey   crypto.PubKey
			)
			if p.bundle.SizeVT() != 0 {
				participant, err = peer.IDFromBundle(p.bundle)
				if err != nil {
					return nil, err
				}
				if participant.String() != p.id {
					return nil, errors.Errorf("account session key bundle %s does not match peer ID %s", participant.String(), p.id)
				}
				publicKey, _, err = p.bundle.Verify()
				if err != nil {
					return nil, err
				}
			} else {
				participant, publicKey, err = peer.ParsePeerIDWithPubKey(p.id)
				if err != nil {
					return nil, err
				}
			}
			if _, _, _, err := sobject.AddSOParticipantWithBundle(
				ctx, local.soHost, so.GetSharedObjectID(), key, owner.GetPeerID().String(),
				participant.String(), publicKey, p.bundle, sobject.SOParticipantRole_SOParticipantRole_OWNER, "", "", nil,
			); err != nil {
				return nil, err
			}
		}
		if member.GetPeerId() != member.GetStoragePeerId() {
			sessions = append(sessions, member.GetPeerId())
		}
	}
	if _, err := sobject.DropFromSORoster(ctx, local.soHost, sessions, key); err != nil {
		return nil, err
	}

	// Export the durable state and its config lineage.
	state, err := local.soHost.GetHostState(ctx)
	if err != nil {
		return nil, err
	}
	lineage, err := local.soHost.ReadConfigLineage(ctx, state.GetConfig().GetConfigChainHash())
	if err != nil {
		return nil, err
	}
	if err := local.soHost.WaitDurable(ctx); err != nil {
		return nil, err
	}
	return &pairing.SharedObject{Entry: entry.CloneVT(), State: state.Clone(), ConfigLineage: lineage}, nil
}

// revokeAccountReplicaAccess lets the initiating replica finish its one signed
// revocation lineage, including objects discovered after the initial request.
// Other replicas receive those configuration changes through SharedObject sync.
func (a *ProviderAccount) revokeAccountReplicaAccess(ctx context.Context, settings *account_settings.AccountSettings, member *account_settings.AccountSession) error {
	// Remove the revoked member only from this replica's own revocation.
	writer, err := a.vol.GetPeer(ctx, true)
	if err != nil {
		return err
	}
	if member.GetRevokedByStoragePeerId() != writer.GetPeerID().String() {
		return nil
	}
	writerPriv, err := writer.GetPrivKey(ctx)
	if err != nil {
		return err
	}

	// Serialize revocation with other membership mutations.
	release, err := a.replicaAuth.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Remove the member's storage identity only when no other Session shares it.
	identities := []string{member.GetPeerId()}
	shared := false
	for _, current := range settings.GetSessions() {
		if !current.GetRevoked() && current.GetStoragePeerId() == member.GetStoragePeerId() {
			shared = true
			break
		}
	}
	if !shared && member.GetStoragePeerId() != member.GetPeerId() {
		identities = append(identities, member.GetStoragePeerId())
	}

	// Remove the revoked identities from every mounted object.
	for _, entry := range a.soListCtr.GetValue().GetSharedObjects() {
		so, releaseSO, err := a.MountSharedObject(ctx, entry.GetRef(), nil)
		if err != nil {
			return err
		}

		// Remove the identities that participate in one config change.
		_, err = sobject.RemoveSOParticipants(ctx, so.(*SharedObject).soHost, identities, writerPriv, nil)
		releaseSO()
		if err != nil {
			return err
		}
	}
	return nil
}
