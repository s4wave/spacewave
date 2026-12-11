package provider

import (
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/peer"
)

// Validate checks the fixed account relationship and independently authorized peers.
func (t *AccountTransition) Validate() error {
	// Require the transition to carry its operation identity.
	if t.GetOperationId() == "" {
		return errors.New("account transition requires an operation identity")
	}
	for _, ref := range []*ProviderResourceRef{t.GetSource(), t.GetDestination()} {
		if err := ref.Validate(); err != nil {
			return err
		}
	}

	// Require the source and destination accounts to differ.
	source, destination := t.GetSource(), t.GetDestination()
	if source.GetProviderId() == destination.GetProviderId() && source.GetProviderAccountId() == destination.GetProviderAccountId() {
		return errors.New("account transition requires different accounts")
	}

	// Validate and deduplicate each authorized peer list.
	for _, peers := range [][]string{t.GetDestinationPeerIds(), t.GetSessionPeerIds()} {
		if len(peers) == 0 {
			return errors.New("account transition requires authorized Session peers")
		}
		seen := make(map[string]bool, len(peers))
		for _, id := range peers {
			if _, err := peer.ParsePeerID(id); err != nil {
				return err
			}
			if seen[id] {
				return errors.New("account transition repeats a Session peer")
			}
			seen[id] = true
		}
	}

	// Verify each PQ session key bundle belongs to an authorized Session peer without duplicates.
	sessionSet := make(map[string]struct{}, len(t.GetSessionPeerIds()))
	for _, id := range t.GetSessionPeerIds() {
		sessionSet[id] = struct{}{}
	}
	seenBundles := make(map[string]struct{}, len(t.GetSessionKeyBundles()))
	for _, bundle := range t.GetSessionKeyBundles() {
		if _, _, err := bundle.Verify(); err != nil {
			return errors.Wrap(err, "account transition session key bundle")
		}
		bundleID, err := peer.IDFromBundle(bundle)
		if err != nil {
			return errors.Wrap(err, "account transition session key bundle peer ID")
		}
		if _, ok := sessionSet[bundleID.String()]; !ok {
			return errors.Errorf("account transition key bundle %s is not in session_peer_ids", bundleID.String())
		}
		if _, dup := seenBundles[bundleID.String()]; dup {
			return errors.New("account transition repeats a Session key bundle")
		}
		seenBundles[bundleID.String()] = struct{}{}
	}
	return nil
}

// AuthorizesPeer reports whether t lists peerID as a destination or Session
// peer.
func (t *AccountTransition) AuthorizesPeer(peerID string) bool {
	return slices.Contains(t.GetDestinationPeerIds(), peerID) || slices.Contains(t.GetSessionPeerIds(), peerID)
}
