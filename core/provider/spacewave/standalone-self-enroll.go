package provider_spacewave

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
)

// SelfEnrollSpacePeer self-enrolls the authenticated session peer into a
// shared object for the same readable entity using recovery-envelope material.
//
// Returns true when the command wrote new config/key-epoch state, or false when
// the current peer was already enrolled in the current epoch.
func (c *SessionClient) SelfEnrollSpacePeer(
	ctx context.Context,
	entityPriv crypto.PrivKey,
	entityID string,
	spaceID string,
) (bool, error) {
	// Require the inputs and the session identity.
	if c == nil {
		return false, errors.New("session client is required")
	}

	// Read the key for this operation while the signer is live.
	priv := c.signer.PrivKey()
	if entityPriv == nil {
		return false, errors.New("entity private key is required")
	}
	if entityID == "" {
		return false, errors.New("entity id is required")
	}
	if spaceID == "" {
		return false, errors.New("space id is required")
	}
	if priv == nil {
		return false, errors.New("session private key not available")
	}
	if c.signer.GetPeerID() == "" {
		return false, errors.New("session peer id not available")
	}

	// Enroll against the latest config, retrying when another writer advances it.
	for attempt := range maxWriteRetries {
		state, currentCfg, epochs, err := c.loadStandaloneConfigState(ctx, spaceID)
		if err != nil {
			return false, err
		}

		// Check whether the session already holds a readable participant grant.
		localPeerID := c.signer.GetPeerID().String()
		localParticipant := participantConfigForPeer(currentCfg, localPeerID)
		epoch := currentEpochWithFallback(state, epochs)
		if epoch == nil {
			return false, errSharedObjectCurrentKeyEpochMissing
		}
		if localParticipant != nil && epoch.FindGrant(localPeerID) != nil {
			return false, nil
		}

		// Require readable entity membership before recovering a session grant.
		role := readableParticipantRoleForEntity(currentCfg, entityID)
		if !sobject.CanReadState(role) {
			return false, sobject.ErrNotParticipant
		}

		// Fetch the recovery envelope and verify its entity identity.
		env, err := c.GetSORecoveryEnvelope(ctx, spaceID)
		if err != nil {
			return false, err
		}
		if env.GetEntityId() != "" && env.GetEntityId() != entityID {
			return false, sobject.ErrSharedObjectRecoveryEntityMismatch
		}

		// Unlock recovery material and verify its entity and grant.
		material, err := sobject.UnlockSOEntityRecoveryEnvelope([]crypto.PrivKey{entityPriv}, env)
		if err != nil {
			return false, err
		}
		if material.GetEntityId() != "" && material.GetEntityId() != entityID {
			return false, sobject.ErrSharedObjectRecoveryEntityMismatch
		}
		if material.GetGrantInner().SizeVT() == 0 {
			return false, errors.New("shared object recovery material is missing grant inner")
		}

		// Keep the recovered role within the current entity membership.
		rejoinRole := material.GetRole()
		if !sobject.CanReadState(rejoinRole) || role < rejoinRole {
			rejoinRole = role
		}

		// Build and attach the session grant to the current epoch.
		grant, err := sobject.BuildSelfEnrollPeerGrant(
			priv,
			c.signer.GetPeerID(),
			spaceID,
			material,
		)
		if err != nil {
			return false, errors.Wrap(err, "build self-enroll grant")
		}
		epoch.Grants = append(epoch.GetGrants(), grant)
		if err := sobject.KeyEpochsFit(epochs, epoch); err != nil {
			return false, err
		}

		// Build a participant change when this session has no participant yet.
		var (
			entry       *sobject.SOConfigChange
			entryData   []byte
			recoveryCfg = currentCfg
		)
		if localParticipant == nil {
			entry, err = sobject.BuildSelfEnrollPeerConfigChange(
				spaceID,
				currentCfg,
				priv,
				localPeerID,
				entityID,
				rejoinRole,
			)
			if err != nil {
				return false, errors.Wrap(err, "build self-enroll config change")
			}
			entryData, err = entry.MarshalVT()
			if err != nil {
				return false, errors.Wrap(err, "marshal self-enroll config change")
			}
			recoveryCfg, err = configWithConfigChangeHash(entry)
			if err != nil {
				return false, errors.Wrap(err, "build recovery config snapshot")
			}
		}

		// Build recovery envelopes for the updated membership.
		recoveryEnvelopes, err := buildSORecoveryEnvelopes(
			ctx,
			c,
			spaceID,
			recoveryCfg,
			epoch.GetEpoch(),
			material.GetGrantInner(),
		)
		if err != nil {
			return false, errors.Wrap(err, "build recovery envelopes")
		}

		// Update only the key epoch when the participant already exists.
		if localParticipant != nil {
			if err := c.PostKeyEpoch(
				ctx,
				spaceID,
				epoch,
				recoveryEnvelopes,
			); err != nil {
				var ce *cloudError
				if !errors.As(err, &ce) || ce.StatusCode != 409 || attempt+1 == maxWriteRetries {
					return false, err
				}
				backoff := 100 * time.Millisecond << uint(attempt)
				select {
				case <-ctx.Done():
					return false, ctx.Err()
				//gostyle:timer backoff
				case <-time.After(backoff):
				}
				continue
			}
			return true, nil
		}

		// Publish the participant change and retry concurrent config updates.
		if err := c.PostConfigState(
			ctx,
			spaceID,
			entryData,
			nil,
			epoch,
			recoveryEnvelopes,
		); err != nil {
			var ce *cloudError
			if !errors.As(err, &ce) || ce.StatusCode != 409 || attempt+1 == maxWriteRetries {
				return false, err
			}
			backoff := 100 * time.Millisecond << uint(attempt)
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			//gostyle:timer backoff
			case <-time.After(backoff):
			}
			continue
		}
		return true, nil
	}

	// Report that concurrent config updates exhausted recovery attempts.
	return false, errors.New("self-enroll recovery failed after max retries due to config conflicts")
}
