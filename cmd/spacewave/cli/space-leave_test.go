//go:build !js

package spacewave_cli

import (
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// TestSuccessorPeerID checks that a member name selects that member's
// strongest peer, a peer ID selects itself, and the viewer and an account two
// storage peers claim are refused.
func TestSuccessorPeerID(t *testing.T) {
	// One owner leaving, and a member with a reader and two writer peers.
	state := &s4wave_space.SpaceSharingState{
		Participants: []*sobject.SOParticipantConfig{
			{PeerId: "self", Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
			{PeerId: "m-reader", Role: sobject.SOParticipantRole_SOParticipantRole_READER},
			{PeerId: "m-writer-1", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
			{PeerId: "m-writer-2", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
			{PeerId: "x-victim", Role: sobject.SOParticipantRole_SOParticipantRole_READER},
			{PeerId: "x-claimant", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
		},
		ParticipantInfo: []*s4wave_space.SpaceParticipantInfo{
			{AccountId: "acct-self", PeerIds: []string{"self"}, IsSelf: true},
			{AccountId: "acct-m", EntityId: "m", PeerIds: []string{"m-reader", "m-writer-1", "m-writer-2"}},
			{AccountId: "acct-x", PeerIds: []string{"x-victim", "x-claimant"}, AccountDisputed: true},
		},
	}

	// Names pick the strongest, earliest peer. A peer ID is taken as given.
	for name, want := range map[string]string{
		"acct-m":     "m-writer-1",
		"m":          "m-writer-1",
		"m-reader":   "m-reader",
		"m-writer-2": "m-writer-2",
		"x-victim":   "x-victim",
	} {
		got, err := successorPeerID(state, name)
		if err != nil || got != want {
			t.Fatalf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}

	// The viewer, strangers and a disputed account are refused: the claimant's
	// writer outranks the victim's reader, so the account must not pick it.
	for _, name := range []string{"acct-self", "self", "nobody", "acct-x"} {
		if got, err := successorPeerID(state, name); err == nil {
			t.Fatalf("%s: got %q, want an error", name, got)
		}
	}
}
