//go:build !js

package spacewave_cli

import (
	"strings"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// TestSuccessorPeerID checks that a verified member name selects that member's
// strongest peer, a peer ID selects itself, and the viewer, an unproven
// account claim, and a disputed account are refused.
func TestSuccessorPeerID(t *testing.T) {
	// Build a Space with an owner, a verified member, a disputed account, and
	// a single-claimant unproven account.
	state := &s4wave_space.SpaceSharingState{
		Participants: []*sobject.SOParticipantConfig{
			{PeerId: "self", Role: sobject.SOParticipantRole_SOParticipantRole_OWNER},
			{PeerId: "m-reader", Role: sobject.SOParticipantRole_SOParticipantRole_READER, EntityId: "acct-m"},
			{PeerId: "m-writer-1", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER, EntityId: "acct-m"},
			{PeerId: "m-writer-2", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER, EntityId: "acct-m"},
			{PeerId: "z-first", EntityId: "acct-z"},
			{PeerId: "z-second", EntityId: "acct-z"},
			{PeerId: "x-victim", Role: sobject.SOParticipantRole_SOParticipantRole_READER},
			{PeerId: "x-claimant", Role: sobject.SOParticipantRole_SOParticipantRole_WRITER},
			{
				PeerId: "c-storage",
				Role:   sobject.SOParticipantRole_SOParticipantRole_READER,
				AccountClaim: &sobject.SOAccountClaim{
					AccountId:     "acct-claimed",
					StoragePeerId: "c-storage",
				},
			},
			{
				PeerId: "c-session",
				Role:   sobject.SOParticipantRole_SOParticipantRole_WRITER,
				AccountClaim: &sobject.SOAccountClaim{
					AccountId:     "acct-claimed",
					StoragePeerId: "c-storage",
				},
			},
		},
		ParticipantInfo: []*s4wave_space.SpaceParticipantInfo{
			{AccountId: "acct-self", PeerIds: []string{"self"}, IsSelf: true},
			{AccountId: "acct-m", EntityId: "m", PeerIds: []string{"m-reader", "m-writer-1", "m-writer-2"}},
			{AccountId: "acct-z", EntityId: "z", PeerIds: []string{"z-first", "z-second"}},
			{AccountId: "acct-x", PeerIds: []string{"x-victim", "x-claimant"}, AccountDisputed: true},
			{AccountId: "acct-claimed", PeerIds: []string{"c-storage", "c-session"}},
		},
	}

	// Verified names pick the strongest, earliest peer; any peer ID is taken as given.
	for name, want := range map[string]string{
		"acct-m":     "m-writer-1",
		"m":          "m-writer-1",
		"acct-z":     "z-first",
		"m-reader":   "m-reader",
		"m-writer-2": "m-writer-2",
		"x-victim":   "x-victim",
		"c-storage":  "c-storage",
		"c-session":  "c-session",
	} {
		got, err := successorPeerID(state, name)
		if err != nil || got != want {
			t.Fatalf("%s: got %q, %v; want %q", name, got, err, want)
		}
	}

	// The viewer, strangers, and a disputed account are refused.
	for _, name := range []string{"acct-self", "self", "nobody", "acct-x"} {
		if got, err := successorPeerID(state, name); err == nil {
			t.Fatalf("%s: got %q, want an error", name, got)
		}
	}

	// A claimed (unproven) account is refused and lists the row's peers so the
	// caller can pass a peer ID instead.
	got, err := successorPeerID(state, "acct-claimed")
	if err == nil {
		t.Fatalf("acct-claimed: got %q, want an error", got)
	}
	for _, wantSubstr := range []string{"acct-claimed", "peer ID", "c-storage", "c-session"} {
		if !strings.Contains(err.Error(), wantSubstr) {
			t.Fatalf("acct-claimed error %q does not contain %q", err.Error(), wantSubstr)
		}
	}
}
