package sobject

import (
	"context"
	"maps"
	"slices"

	"github.com/pkg/errors"
)

// DevicePeers are the participants of a shared object that belong to the
// Device of one session peer.
type DevicePeers struct {
	// Session is true while the session peer participates.
	Session bool
	// Storage lists the participating storage peers that write for the session.
	Storage []string
	// Siblings lists the other participating sessions that the same storage
	// peers write for.
	Siblings []string
	// Unbound is true when the session peer participated, or may have, and
	// nothing records which storage peer writes for it. A storage peer may then
	// participate that these peers do not name.
	Unbound bool
	// StorageIDs lists every storage peer known to write for the session,
	// whether or not it participates.
	StorageIDs []string
}

// ReadDevicePeers finds the participants of state that belong to the Device
// whose session peer is sessionPeerID. recorded maps session peers to the storage
// peers the caller has recorded for each, which need not participate.
//
// A redemption signs one invite with both the session and the storage key, and
// the admitting owner records the storage peer in the account claim of both.
// The binding therefore cannot name a storage peer whose key the Device does
// not hold, although no key backs the claimed account ID. When neither the
// caller nor the held config names a storage peer, the binding comes from the
// config lineage, so a Device whose session alone was removed is still found.
// That reads the whole lineage. A lineage that does not reach genesis proves
// nothing about the peers it does not show.
func (s *SOHost) ReadDevicePeers(ctx context.Context, state *SOState, sessionPeerID string, recorded map[string][]string) (*DevicePeers, error) {
	// Find the storage peers bound to the session, in the held config first.
	seen := false
	storage := make(map[string]struct{})
	for _, id := range recorded[sessionPeerID] {
		storage[id] = struct{}{}
	}
	collect := func(cfg *SharedObjectConfig) {
		for _, p := range cfg.GetParticipants() {
			if p.GetPeerId() != sessionPeerID {
				continue
			}
			seen = true
			if id := p.GetAccountClaim().GetStoragePeerId(); id != "" {
				storage[id] = struct{}{}
			}
		}
	}
	collect(state.GetConfig())
	if head := state.GetConfig().GetConfigChainHash(); len(storage) == 0 && len(head) != 0 {
		lineage, err := s.ReadConfigLineage(ctx, head)
		if err != nil {
			return nil, errors.Wrap(err, "read config lineage")
		}
		if len(lineage) == 0 || len(lineage[0].GetPreviousHash()) != 0 {
			seen = true
		}
		for _, change := range lineage {
			collect(change.GetConfig())
		}
	}

	// Collect the sessions recorded with one of the storage peers.
	sharing := make(map[string]struct{})
	for id, storageIDs := range recorded {
		for _, storageID := range storageIDs {
			if _, ok := storage[storageID]; ok {
				sharing[id] = struct{}{}
			}
		}
	}

	// Sort the participants the session or its storage peers identify.
	peers := &DevicePeers{Unbound: seen && len(storage) == 0, StorageIDs: slices.Sorted(maps.Keys(storage))}
	for _, p := range state.GetConfig().GetParticipants() {
		_, isStorage := storage[p.GetPeerId()]
		_, isBound := storage[p.GetAccountClaim().GetStoragePeerId()]
		_, isRecorded := sharing[p.GetPeerId()]
		switch {
		case p.GetPeerId() == sessionPeerID:
			peers.Session = true
		case isStorage:
			peers.Storage = append(peers.Storage, p.GetPeerId())
		case isBound || isRecorded:
			peers.Siblings = append(peers.Siblings, p.GetPeerId())
		}
	}
	return peers, nil
}
