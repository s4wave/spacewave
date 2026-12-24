package sobject

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// ErrNoParticipantKey is returned when no current participant has a recorded
// key bundle that matches.
var ErrNoParticipantKey = errors.New("no participant of the shared object has a recorded key bundle that matches")

// FindParticipantBundle returns the first current participant of host whose
// recorded PeerKeyBundle match accepts, with that bundle. A post-quantum peer
// ID hashes the bundle, so the config chain is where a member's keys are read.
// match receives the peer ID the bundle hashes to and its signing key, both
// verified. FindParticipantBundle returns ErrNoParticipantKey when match
// accepts none. It reads the config lineage once and verifies each bundle in
// it.
func FindParticipantBundle(ctx context.Context, host *SOHost, match func(id peer.ID, pub crypto.PubKey) bool) (peer.ID, *peer.PeerKeyBundle, error) {
	// Collect the verified bundles the config lineage records.
	state, err := host.GetHostState(ctx)
	if err != nil {
		return "", nil, errors.Wrap(err, "get shared object state")
	}
	resolver, err := readConfigChainResolver(ctx, host, state)
	if err != nil {
		return "", nil, err
	}
	if resolver == nil {
		return "", nil, ErrNoParticipantKey
	}

	// Offer each current participant's bundle. A removed peer's bundle stays
	// in the lineage but the peer is no longer listed here.
	for _, participant := range state.GetConfig().GetParticipants() {
		id, err := peer.IDB58Decode(participant.GetPeerId())
		if err != nil {
			return "", nil, errors.Wrap(err, "parse participant peer id")
		}
		bundle, err := resolver.ResolveBundle(id)
		if errors.Is(err, peer.ErrNoPublicKey) {
			continue
		}
		if err != nil {
			return "", nil, err
		}
		pub, err := resolver.ResolveSigningKey(id)
		if err != nil {
			return "", nil, err
		}
		if match(id, pub) {
			return id, bundle, nil
		}
	}
	return "", nil, ErrNoParticipantKey
}
