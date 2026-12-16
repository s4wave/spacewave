package provider_spacewave

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// rejoinConfigTimeout bounds a rejoin's configuration write. A pending
// change that never settles, such as one whose chain reads keep failing,
// would otherwise hold the mount's readiness forever: the mount fails with
// the phase it waited on instead, and retries.
const rejoinConfigTimeout = time.Minute

// tryRecoverMissingSharedObjectPeer repairs same-entity missing-peer access for
// a cloud shared object before mount completes.
func (t *sobjectTracker) tryRecoverMissingSharedObjectPeer(
	ctx context.Context,
	ref *sobject.SharedObjectRef,
	so *SharedObject,
	cli *SessionClient,
) error {
	// Only sessions that may self-enroll can repair access.
	if !t.a.canSelfEnrollCloudObjects() {
		return nil
	}

	// Cold-start gate: if the hydrated verified cache shows the local peer
	// already holds a grant in the current key epoch, the entity is enrolled
	// and rejoin would just reissue the same enrollment. Skip the entire
	// recovery path to avoid GET /recovery-envelope, GET
	// /recovery-entity-keypairs, and POST /config-state on every cold mount.
	// A stale cache (key rotation that excluded the local peer between mounts)
	// is recovered on the next config-chain re-verify, which still rotates the
	// host into the new participant set.
	if peerEnrolledInCurrentEpoch(so.host.GetKeyEpochs(), so.localPid.String()) {
		if epoch := currentEpochWithFallback(so.host.getCachedState(), so.host.GetKeyEpochs()); epoch != nil {
			so.host.applyKeyEpoch(ctx, epoch)
		}
		t.a.le.WithField("sobject-id", t.id).
			WithField("peer-id", so.localPid.String()).
			Debug("self-rejoin gate held: peer already enrolled in cached current epoch")
		return nil
	}

	// Load the initial state and serialize with local writes.
	if err := so.host.ensureInitialState(ctx, SeedReasonRejoin); err != nil {
		return errors.Wrap(err, "initial state pull")
	}

	// Keep the enrollment retry loop inside the config writer, for a bounded
	// time.
	ctx, cancel := context.WithTimeout(ctx, rejoinConfigTimeout)
	defer cancel()
	return so.host.withConfigWriter(ctx, func() error {
		// Enroll against the latest config, retrying when another writer advances it.
		for attempt := range maxWriteRetries {
			// Read the latest authority and reuse an existing grant when possible.
			state, currentCfg, epochs, err := so.loadLatestConfigState(ctx)
			if err != nil {
				return err
			}
			localPeerID := so.localPid.String()
			localParticipant := participantConfigForPeer(currentCfg, localPeerID)
			epoch := currentEpochWithFallback(state, epochs)
			if epoch == nil {
				return errSharedObjectCurrentKeyEpochMissing
			}
			if localParticipant != nil && epoch.FindGrant(localPeerID) != nil {
				stateGrantExists := state != nil &&
					state.CurrentKeyEpoch().FindGrant(localPeerID) != nil
				if !peerEnrolledInCurrentEpoch(epochs, localPeerID) || !stateGrantExists {
					so.host.applyKeyEpoch(ctx, epoch)
				}
				return nil
			}

			// Require the entity to retain a readable role before enrolling its peer.
			role := readableParticipantRoleForEntity(currentCfg, t.a.accountID)
			if !sobject.CanReadState(role) {
				return sobject.ErrNotParticipant
			}

			// Recover the current read key for this entity.
			material, err := t.resolveRejoinRecoveryMaterial(
				ctx,
				ref,
				so.GetSharedObjectID(),
				cli,
				epoch.GetEpoch(),
			)
			if err != nil {
				return err
			}
			if material.GetGrantInner().SizeVT() == 0 {
				return errors.New("shared object recovery material is missing grant inner")
			}

			// Limit the recovered role to the entity's current authority.
			rejoinRole := material.GetRole()
			if !sobject.CanReadState(rejoinRole) || role < rejoinRole {
				rejoinRole = role
			}

			// Encrypt the current read key for the local peer.
			grant, err := sobject.BuildSelfEnrollPeerGrant(
				so.privKey,
				so.localPid,
				so.GetSharedObjectID(),
				material,
			)
			if err != nil {
				return errors.Wrap(err, "build self-enroll grant")
			}
			epoch.Grants = append(epoch.GetGrants(), grant)
			if err := so.host.checkKeyEpochRoom(epoch); err != nil {
				return err
			}

			// Build the signed participant change when the peer is absent.
			var entry *sobject.SOConfigChange
			recoveryCfg := currentCfg
			if localParticipant == nil {
				entry, err = sobject.BuildSelfEnrollPeerConfigChange(
					so.GetSharedObjectID(),
					currentCfg,
					so.privKey,
					localPeerID,
					t.a.accountID,
					rejoinRole,
				)
				if err != nil {
					return errors.Wrap(err, "build self-enroll config change")
				}
				recoveryCfg, err = configWithConfigChangeHash(entry)
				if err != nil {
					return errors.Wrap(err, "build recovery config snapshot")
				}
			}
			recoveryEnvelopes, err := buildSORecoveryEnvelopes(
				ctx,
				cli,
				so.GetSharedObjectID(),
				recoveryCfg,
				epoch.GetEpoch(),
				material.GetGrantInner(),
			)
			if err != nil {
				return errors.Wrap(err, "build recovery envelopes")
			}

			// Publish only the missing grant when the participant already exists.
			if localParticipant != nil {
				if err := cli.PostKeyEpoch(
					ctx,
					so.GetSharedObjectID(),
					epoch,
					recoveryEnvelopes,
				); err != nil {
					var ce *cloudError
					if !errors.As(err, &ce) || ce.StatusCode != 409 || attempt+1 == maxWriteRetries {
						return err
					}
					// Exponential backoff: 100ms, 200ms, 400ms.
					backoff := 100 * time.Millisecond << uint(attempt)
					select {
					case <-ctx.Done():
						return ctx.Err()
					//gostyle:timer backoff
					case <-time.After(backoff):
					}
					continue
				}
				t.persistOwnRecoveryEnvelope(ctx, so.GetSharedObjectID(), recoveryEnvelopes)
				so.host.applyKeyEpoch(ctx, epoch)
				return nil
			}

			// Publish the participant change with its grant and recovery
			// envelopes. Cache the envelope whenever the cloud may hold the
			// change, so the next mount need not fetch it again.
			err = so.host.commitConfigState(ctx, cli, entry, nil, epoch, recoveryEnvelopes)
			if err == nil || errors.Is(err, sobject.ErrStateWriteUnknown) {
				t.persistOwnRecoveryEnvelope(ctx, so.GetSharedObjectID(), recoveryEnvelopes)
			}
			if err != nil {
				if !isConfigConflict(err) || attempt+1 == maxWriteRetries {
					return err
				}
				// Exponential backoff: 100ms, 200ms, 400ms.
				backoff := 100 * time.Millisecond << uint(attempt)
				select {
				case <-ctx.Done():
					return ctx.Err()
				//gostyle:timer backoff
				case <-time.After(backoff):
				}
				continue
			}
			return nil
		}

		// Report exhaustion of the existing conflict retry budget.
		return errors.New("self-enroll recovery failed after max retries due to config conflicts")
	})
}

// resolveRejoinRecoveryMaterial returns the decrypted recovery material for the
// local entity, fetching /recovery-envelope only when the cached envelope is
// missing or older than currentEpoch.
func (t *sobjectTracker) resolveRejoinRecoveryMaterial(
	ctx context.Context,
	ref *sobject.SharedObjectRef,
	soID string,
	cli *SessionClient,
	currentEpoch uint64,
) (*sobject.SOEntityRecoveryMaterial, error) {
	// Load the cached envelope. It serves only for this entity at
	// currentEpoch.
	cachedEnv, err := t.a.loadRecoveryEnvelopeCache(ctx, soID)
	if err != nil {
		t.a.le.WithError(err).WithField("sobject-id", soID).
			Warn("failed to load cached recovery envelope")
		cachedEnv = nil
	}
	envCacheValid := cachedEnv != nil &&
		cachedEnv.GetKeyEpoch() == currentEpoch &&
		(cachedEnv.GetEntityId() == "" || cachedEnv.GetEntityId() == t.a.accountID)

	// Decrypt the cached envelope, clearing it when it no longer decrypts.
	if envCacheValid {
		material, err := t.decryptRecoveryEnvelope(ctx, cachedEnv)
		if err == nil {
			return material, nil
		}
		// Cached envelope failed to decrypt: clear it and fall through to a
		// fresh fetch on this attempt rather than waiting for the outer
		// maxWriteRetries loop. The failure is exceptional (key rotation
		// between mounts, corrupted persisted bytes). Reclassify in-line.
		if delErr := t.a.deleteRecoveryEnvelopeCache(ctx, soID); delErr != nil {
			t.a.le.WithError(delErr).WithField("sobject-id", soID).
				Warn("failed to clear stale recovery envelope cache")
		}
		t.a.le.WithError(err).WithField("sobject-id", soID).
			Debug("cached recovery envelope failed to decrypt; refetching")
	}

	// Fetch, check and decrypt the current envelope, then cache it.
	fetchedEnv, err := cli.GetSORecoveryEnvelope(ctx, soID)
	if err != nil {
		return nil, err
	}
	if fetchedEnv.GetEntityId() != "" && fetchedEnv.GetEntityId() != t.a.accountID {
		return nil, sobject.ErrSharedObjectRecoveryEntityMismatch
	}
	material, err := t.decryptRecoveryEnvelope(ctx, fetchedEnv)
	if err != nil {
		return nil, err
	}
	if writeErr := t.a.writeRecoveryEnvelopeCache(ctx, soID, fetchedEnv); writeErr != nil {
		t.a.le.WithError(writeErr).WithField("sobject-id", soID).
			Warn("failed to persist recovery envelope cache")
	}
	return material, nil
}

// decryptRecoveryEnvelope decrypts env into recovery material using the
// account's cached entity keys.
func (t *sobjectTracker) decryptRecoveryEnvelope(
	ctx context.Context,
	env *sobject.SOEntityRecoveryEnvelope,
) (*sobject.SOEntityRecoveryMaterial, error) {
	// Decrypt with the account's decoder, refusing material for another entity.
	decoder, err := t.a.GetSharedObjectRecoveryDecoder(ctx)
	if err != nil {
		return nil, err
	}
	material, err := decoder.DecryptSharedObjectRecoveryEnvelope(ctx, env)
	if err != nil {
		return nil, err
	}
	if material.GetEntityId() != "" && material.GetEntityId() != t.a.accountID {
		return nil, sobject.ErrSharedObjectRecoveryEntityMismatch
	}
	return material, nil
}

// persistOwnRecoveryEnvelope stores the local entity's freshly built recovery
// envelope so subsequent mounts of soID hit the cache. Failures are warned and
// not propagated. The cache is opportunistic.
func (t *sobjectTracker) persistOwnRecoveryEnvelope(
	ctx context.Context,
	soID string,
	envs []*sobject.SOEntityRecoveryEnvelope,
) {
	for _, env := range envs {
		if env == nil || env.GetEntityId() != t.a.accountID {
			continue
		}
		if err := t.a.writeRecoveryEnvelopeCache(ctx, soID, env); err != nil {
			t.a.le.WithError(err).WithField("sobject-id", soID).
				Warn("failed to persist post-rejoin recovery envelope")
		}
		return
	}
}

func readableParticipantRoleForEntity(
	cfg *sobject.SharedObjectConfig,
	entityID string,
) sobject.SOParticipantRole {
	var role sobject.SOParticipantRole
	for _, participant := range cfg.GetParticipants() {
		if participant.GetEntityId() != entityID {
			continue
		}
		nextRole := participant.GetRole()
		if !sobject.CanReadState(nextRole) {
			continue
		}
		if nextRole > role {
			role = nextRole
		}
	}
	return role
}

// peerEnrolledInCurrentEpoch reports whether peerID has a grant in the
// current (highest-numbered) key epoch from the supplied list. Used as the
// cold-start rejoin precondition: a hydrated verified cache containing such
// a grant proves the peer is already enrolled, so the recovery sweep can
// short-circuit.
func peerEnrolledInCurrentEpoch(epochs []*sobject.SOKeyEpoch, peerID string) bool {
	if len(epochs) == 0 || peerID == "" {
		return false
	}
	current := slices.MaxFunc(epochs, func(a, b *sobject.SOKeyEpoch) int {
		return cmp.Compare(a.GetEpoch(), b.GetEpoch())
	})
	return current.FindGrant(peerID) != nil
}

func participantConfigForPeer(
	cfg *sobject.SharedObjectConfig,
	peerID string,
) *sobject.SOParticipantConfig {
	for _, participant := range cfg.GetParticipants() {
		if participant.GetPeerId() == peerID {
			return participant
		}
	}
	return nil
}
