package s4wave_secret

import (
	"context"
	"maps"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
)

// statePuller is a shared object whose held state can be older than its
// provider's. A local object has no other copy to ask.
type statePuller interface {
	// PullLatestState brings the held state up to what the provider holds.
	PullLatestState(ctx context.Context) error
}

// RevokeSpacePeers removes peerIDs from every Secret of the Space spaceID that
// the account behind soProvider holds. It returns nil only when none of those
// Secrets admits any of the peers, and can be repeated.
//
// It finds the Secrets in the account's own list and by the owner Space their
// payloads record, never by the Secret objects of the World: any writer of the
// Space can edit or delete those, and could hide a Secret or name one of another
// Space. A Secret of another Space keeps its peers.
//
// proven says that the peers are known to belong to what is being revoked.
// Without it, a Secret that admits one of them fails the call and is unchanged.
//
// It refreshes the account's list, then mounts each Secret in it once and pulls
// its latest state, so a grant made on another computer counts.
func RevokeSpacePeers(ctx context.Context, soProvider sobject.SharedObjectProvider, spaceID string, peerIDs []string, proven bool) error {
	// Read the account's current list.
	if err := soProvider.RefreshSharedObjectList(ctx); err != nil {
		return errors.Wrap(err, "refresh shared object list")
	}
	watch, release, err := soProvider.AccessSharedObjectList(ctx, nil)
	if err != nil {
		return err
	}
	defer release()
	list, err := watch.WaitValue(ctx, nil)
	if err != nil {
		return err
	}

	// Index the peers.
	peers := make(map[string]struct{}, len(peerIDs))
	for _, id := range peerIDs {
		peers[id] = struct{}{}
	}

	// Revoke the peers on each Secret.
	for _, entry := range list.GetSharedObjects() {
		if entry.GetMeta().GetBodyType() != SecretBodyType {
			continue
		}
		if err := revokeSecretPeers(ctx, soProvider, entry.GetRef(), spaceID, peers, proven); err != nil {
			return errors.Wrapf(err, "revoke access to secret %s", entry.GetRef().GetProviderResourceRef().GetId())
		}
	}
	return nil
}

// revokeSecretPeers removes peers from the Secret at ref when its payload
// belongs to the Space spaceID.
func revokeSecretPeers(
	ctx context.Context,
	soProvider sobject.SharedObjectProvider,
	ref *sobject.SharedObjectRef,
	spaceID string,
	peers map[string]struct{},
	proven bool,
) error {
	// Mount the Secret at its latest state.
	so, release, err := soProvider.MountSharedObject(ctx, ref, nil)
	if err != nil {
		return err
	}
	defer release()
	host, ok := so.(sobject.InviteHost)
	if !ok {
		return errors.New("the secret holds no participant state")
	}
	if puller, ok := so.(statePuller); ok {
		if err := puller.PullLatestState(ctx); err != nil {
			return err
		}
	}

	// Skip a Secret that admits none of the peers.
	state, err := host.GetSOHost().GetHostState(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(state.GetConfig().GetParticipants(), func(p *sobject.SOParticipantConfig) bool {
		_, ok := peers[p.GetPeerId()]
		return ok
	}) {
		return nil
	}

	// Leave a Secret of another Space alone, and refuse one of unknown origin.
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		return err
	}
	payload, err := ReadSecretPayloadFromSnapshot(ctx, snap)
	if err != nil {
		return err
	}
	switch payload.GetOwnerSpaceId() {
	case spaceID:
	case "":
		return errors.New("the peer can read this secret, which does not record its Space: revoke the peer's session")
	default:
		return nil
	}
	if !proven {
		return errors.New("the peer can read this secret, but this account did not approve it as a Device")
	}

	// Remove the peers.
	_, err = sobject.RemoveSOParticipants(ctx, host.GetSOHost(), slices.Collect(maps.Keys(peers)), host.GetPrivKey(), nil)
	return err
}
