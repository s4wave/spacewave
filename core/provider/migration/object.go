// Package provider_migration composes authorized account resource movement.
package provider_migration

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// CheckObject requires the current participant to authorize new account peers.
// Existing third-party permissions remain part of the verified configuration.
func CheckObject(ctx context.Context, object sobject.SharedObject, peers []string) error {
	// Read the object's host state.
	host, ok := object.(sobject.InviteHost)
	if !ok {
		return errors.New("SharedObject cannot authorize account migration")
	}
	state, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		return err
	}

	// Track the incoming peers not already participants.
	remaining := make(map[string]bool, len(peers))
	for _, id := range peers {
		if _, err := peer.ParsePeerID(id); err != nil {
			return err
		}
		remaining[id] = true
	}

	// Remove existing participants and detect the local owner role.
	owner := false
	for _, participant := range state.GetConfig().GetParticipants() {
		delete(remaining, participant.GetPeerId())
		if participant.GetPeerId() == object.GetPeerID().String() {
			owner = participant.GetRole() == sobject.SOParticipantRole_SOParticipantRole_OWNER
		}
	}

	// Accept the object when every incoming peer is already a participant.
	if len(remaining) == 0 {
		return nil
	}
	if !owner {
		return errors.New("the Space owner must authorize the destination account before this Space can move")
	}
	return nil
}

// AuthorizeObject extends the existing signed lineage without replacing roles,
// grants, roots, or external participants. Existing peers keep their exact role.
func AuthorizeObject(ctx context.Context, object sobject.SharedObject, peers []string, entityID, username string) (*sobject.SOState, error) {
	return AuthorizeObjectWithBundles(ctx, object, peers, nil, entityID, username)
}

// AuthorizeObjectWithBundles behaves like AuthorizeObject and seals PQ grants
// for peers whose verified PeerKeyBundle appears in bundles.
func AuthorizeObjectWithBundles(
	ctx context.Context,
	object sobject.SharedObject,
	peers []string,
	bundles map[string]*peer.PeerKeyBundle,
	entityID, username string,
) (*sobject.SOState, error) {
	// Verify authorization and snapshot existing participants once so adding
	// multiple peers avoids repeated host-state reads and quadratic scans.
	if err := CheckObject(ctx, object, peers); err != nil {
		return nil, err
	}
	host := object.(sobject.InviteHost)
	state, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		return nil, err
	}
	participants := state.GetConfig().GetParticipants()
	present := make(map[string]struct{}, len(participants)+len(peers))
	for _, participant := range participants {
		present[participant.GetPeerId()] = struct{}{}
	}

	// Admit each peer not yet in the participant roster.
	var added bool
	for _, id := range peers {
		if _, ok := present[id]; ok {
			continue
		}
		var (
			public crypto.PubKey
			bundle *peer.PeerKeyBundle
		)
		if b := bundles[id]; b.SizeVT() != 0 {
			bundleID, err := peer.IDFromBundle(b)
			if err != nil {
				return nil, err
			}
			if bundleID.String() != id {
				return nil, errors.Errorf("key bundle peer ID %s does not match %s", bundleID.String(), id)
			}
			public, _, err = b.Verify()
			if err != nil {
				return nil, err
			}
			bundle = b
		} else {
			_, public, err = peer.ParsePeerIDWithPubKey(id)
			if err != nil {
				return nil, err
			}
		}
		if remotePQ, ok := object.(interface {
			AddParticipantWithBundle(
				context.Context, string, crypto.PubKey, *peer.PeerKeyBundle, sobject.SOParticipantRole, string, string,
			) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error)
		}); ok {
			_, _, _, err = remotePQ.AddParticipantWithBundle(ctx, id, public, bundle, sobject.SOParticipantRole_SOParticipantRole_OWNER, entityID, username)
		} else if remote, ok := object.(interface {
			AddParticipant(
				context.Context, string, crypto.PubKey, sobject.SOParticipantRole, string, string,
			) (*sobject.SOGrant, sobject.SOParticipantAddOutcome, sobject.SOParticipantRole, error)
		}); ok {
			_, _, _, err = remote.AddParticipant(ctx, id, public, sobject.SOParticipantRole_SOParticipantRole_OWNER, entityID, username)
		} else {
			_, _, _, err = sobject.AddSOParticipantWithBundle(
				ctx, host.GetSOHost(), object.GetSharedObjectID(), host.GetPrivKey(), object.GetPeerID().String(),
				id, public, bundle, sobject.SOParticipantRole_SOParticipantRole_OWNER, entityID, username, nil,
			)
		}
		if err != nil {
			return nil, err
		}
		present[id] = struct{}{}
		added = true
	}
	if !added {
		return state, nil
	}
	return host.GetSOHost().GetHostState(ctx)
}
