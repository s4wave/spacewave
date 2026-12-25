package sobject

import (
	"bytes"
	"context"
	"slices"
	"testing"
)

// TestReadDevicePeersShortLineage checks that a lineage that does not reach
// genesis never proves that a Device left no storage peer behind.
func TestReadDevicePeersShortLineage(t *testing.T) {
	for _, test := range []struct {
		name string
		// entry answers a read of the head entry.
		entry *SOConfigChange
		err   error
		known []string
		want  bool
	}{
		{name: "genesis", entry: &SOConfigChange{}},
		{name: "unavailable", entry: &SOConfigChange{}, err: ErrConfigHistoryUnavailable, want: true},
		{name: "ends early", entry: &SOConfigChange{PreviousHash: []byte("older")}, want: true},
		{name: "storage recorded", entry: &SOConfigChange{}, err: ErrConfigHistoryUnavailable, known: []string{"storage"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Name the entry as the head of the held config.
			head, err := HashSOConfigChange(test.entry)
			if err != nil {
				t.Fatal(err)
			}
			state := &SOState{Config: &SharedObjectConfig{ConfigChainHash: head}}

			// Serve only the head entry.
			host := NewSOHost(nil, nil, nil, "space", &SOHostSyncFuncs{
				Entry: func(_ context.Context, _ string, hash []byte) (*SOConfigChange, error) {
					if !bytes.Equal(hash, head) {
						return nil, ErrConfigHistoryUnavailable
					}
					return test.entry, test.err
				},
			})

			// Read a session that the held config does not list.
			peers, err := host.ReadDevicePeers(t.Context(), state, "session", map[string][]string{"session": test.known})
			if err != nil {
				t.Fatal(err)
			}
			if peers.Unbound != test.want {
				t.Fatalf("Unbound = %v, want %v", peers.Unbound, test.want)
			}
		})
	}
}

// TestReadDevicePeersRecordedSibling checks that a storage peer recorded for two
// sessions counts as shared when the config holds no account claims, and only
// while the other session participates.
func TestReadDevicePeersRecordedSibling(t *testing.T) {
	// Record one storage peer for two sessions.
	host := NewSOHost(nil, nil, nil, "space")
	recorded := map[string][]string{"session": {"storage"}, "other": {"storage"}}
	state := &SOState{Config: &SharedObjectConfig{Participants: []*SOParticipantConfig{
		{PeerId: "session"}, {PeerId: "storage"}, {PeerId: "other"},
	}}}
	peers, err := host.ReadDevicePeers(t.Context(), state, "session", recorded)
	if err != nil {
		t.Fatal(err)
	}
	if !peers.Session || !slices.Equal(peers.Storage, []string{"storage"}) || !slices.Equal(peers.Siblings, []string{"other"}) {
		t.Fatalf("peers = %+v", peers)
	}

	// Without the other session, the storage peer is this Device's alone.
	state.Config.Participants = state.Config.Participants[:2]
	if peers, err = host.ReadDevicePeers(t.Context(), state, "session", recorded); err != nil {
		t.Fatal(err)
	}
	if len(peers.Siblings) != 0 {
		t.Fatalf("siblings = %v, want none", peers.Siblings)
	}
}
