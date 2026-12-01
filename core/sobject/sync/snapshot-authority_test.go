package sobject_sync

import (
	"strings"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// TestSnapshotExchangeRequiresHeldAuthority drives the real packet exchange
// with valid readable candidates that differ only at the authority boundary.
func TestSnapshotExchangeRequiresHeldAuthority(t *testing.T) {
	// Establish authority before accepting anything from the remote stream.
	const soID = "snapshot-held-authority"
	owner := mustKeyPair(t)
	reader := mustKeyPair(t)
	local := mustKeyPair(t)
	localID, err := peer.IDFromPrivateKey(local)

	// Abort if peer iDFromPrivateKey fails.
	if err != nil {
		t.Fatal(err)
	}
	initial := &sobject.SOState{
		Config: &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{
			participantCfg(mustPeerIDStr(t, owner), sobject.SOParticipantRole_SOParticipantRole_OWNER),
			participantCfg(mustPeerIDStr(t, reader), sobject.SOParticipantRole_SOParticipantRole_READER),
			participantCfg(localID.String(), sobject.SOParticipantRole_SOParticipantRole_WRITER),
		}},
	}
	trustSnapshotConfig(t, soID, initial, owner)
	initial.KeyEpochs = []*sobject.SOKeyEpoch{{Grants: []*sobject.SOGrant{buildGrant(t, soID, owner, local.GetPublic())}}}

	// Each rejection preserves every held byte, including configuration and operations.
	for _, test := range []struct {
		// name identifies the attempted authority violation.
		name string
		// mutate changes an otherwise valid candidate and, when needed, its held checkpoint.
		mutate func(held, candidate *sobject.SOState)
		// wantError identifies the decisive boundary rather than an
		// unrelated earlier failure.
		wantError string
	}{
		{name: "authorized height jump"},
		{name: "same head self promotion", mutate: func(_, candidate *sobject.SOState) {
			candidate.Config.Participants[1].Role = sobject.SOParticipantRole_SOParticipantRole_OWNER
			advanceSnapshotCheckpoint(t, soID, candidate, reader)
		}, wantError: "configuration authority"},
		{name: "chainless different head", mutate: func(_, candidate *sobject.SOState) {
			candidate.Config.ConfigChainHash[0] ^= 1
			candidate.Config.ConfigChainSeqno++
		}, wantError: "requested history"},
		{name: "empty held checkpoint", mutate: func(held, candidate *sobject.SOState) {
			held.Config.ConfigChainHash = nil
			candidate.Config = held.Config.CloneVT()
		}, wantError: "configuration authority"},
		{name: "reader signed checkpoint", mutate: func(_, candidate *sobject.SOState) {
			advanceSnapshotCheckpoint(t, soID, candidate, reader)
		}, wantError: "checkpoint"},
		{name: "tampered checkpoint", mutate: func(_, candidate *sobject.SOState) {
			candidate.Checkpoint.Inner[0] ^= 1
		}, wantError: "checkpoint"},
		{name: "unsigned checkpoint", mutate: func(_, candidate *sobject.SOState) {
			candidate.Checkpoint.Signatures = nil
		}, wantError: "checkpoint"},
		{name: "divergent checkpoint", mutate: func(held, _ *sobject.SOState) {
			writeSyncOp(t, soID, held, owner, "covered only by the held checkpoint")
			advanceSnapshotCheckpoint(t, soID, held, owner)
		}, wantError: "does not follow"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// The owner advances the candidate two heights past the held checkpoint.
			held := initial.CloneVT()
			candidate := held.CloneVT()
			advanceSnapshotCheckpoint(t, soID, candidate, owner)
			advanceSnapshotCheckpoint(t, soID, candidate, owner)
			if test.mutate != nil {
				test.mutate(held, candidate)
			}
			before := held.CloneVT()
			host, ctr := newMemHost(soID, held)
			t.Cleanup(host.ClearContext)

			// Exchange the candidate, or import it directly when no chain is held.
			syncer := NewSOSync(gateLogger(), nil, nil, soID, localID, local, host, nopPeerObserver{})
			if len(held.GetConfig().GetConfigChainHash()) == 0 {
				err = host.ImportPeerSnapshot(t.Context(), candidate, nil, localID, nil)
			} else {
				err = runSnapshotExchange(t, syncer, t.Context(), snapshotMessage(t, candidate))
			}
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				if !ctr.GetValue().EqualVT(candidate) {
					t.Fatal("authorized height jump did not converge")
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want %q", err, test.wantError)
			}
			if !ctr.GetValue().EqualVT(before) {
				t.Fatal("rejected snapshot changed held state")
			}
		})
	}
}

// TestPeerSnapshotSameContentKeepsHeldProof accepts an independently signed
// copy of the held checkpoint while rejecting a different one at its height.
func TestPeerSnapshotSameContentKeepsHeldProof(t *testing.T) {
	// Two owners. The first signed the held genesis checkpoint.
	const soID = "same-content-independent-owners"
	first, second := mustKeyPair(t), mustKeyPair(t)
	localID, err := peer.IDFromPrivateKey(first)
	if err != nil {
		t.Fatal(err)
	}
	initial := &sobject.SOState{
		Config: &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{
			participantCfg(localID.String(), sobject.SOParticipantRole_SOParticipantRole_OWNER),
			participantCfg(mustPeerIDStr(t, second), sobject.SOParticipantRole_SOParticipantRole_OWNER),
		}},
	}
	trustSnapshotConfig(t, soID, initial, first)

	// The second owner signs the same checkpoint body.
	inner, err := initial.GetCheckpointInner()
	if err != nil {
		t.Fatal(err)
	}
	candidate := initial.CloneVT()
	candidate.Checkpoint, err = sobject.BuildSOCheckpoint(second, inner)
	if err != nil {
		t.Fatal(err)
	}
	if candidate.GetCheckpoint().EqualVT(initial.GetCheckpoint()) {
		t.Fatal("fixture needs independent signatures")
	}

	// Importing it keeps the held proof.
	host, state := newMemHost(soID, initial)
	t.Cleanup(host.ClearContext)
	if err := host.ImportPeerSnapshot(t.Context(), candidate, nil, localID, nil); err != nil {
		t.Fatal(err)
	}
	if !state.GetValue().EqualVT(initial) {
		t.Fatal("same-content import replaced held proof")
	}

	// A different body at the held height conflicts.
	changed := inner.CloneVT()
	changed.StateData = append(changed.StateData, 1)
	candidate.Checkpoint, err = sobject.BuildSOCheckpoint(second, changed)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.ImportPeerSnapshot(t.Context(), candidate, nil, localID, nil); err == nil || !strings.Contains(err.Error(), "conflicts") {
		t.Fatalf("conflicting checkpoint accepted: %v", err)
	}
	if !state.GetValue().EqualVT(initial) {
		t.Fatal("conflicting import modified held state")
	}
}

// TestSnapshotExchangeFromAnchorRequiresSuffix drives the real packet exchange
// into a receiver that holds a verified anchor without content. Only a
// candidate whose config a signed suffix proves from the anchor hydrates it;
// a forged suffix, a head with no suffix and a checkpoint outside the anchor's
// authority leave it holding the anchor alone.
func TestSnapshotExchangeFromAnchorRequiresSuffix(t *testing.T) {
	// The anchor lists the owner, a reader and the local writer, with the
	// local grant, and no checkpoint.
	const soID = "snapshot-anchor-authority"
	owner, reader, local := mustKeyPair(t), mustKeyPair(t), mustKeyPair(t)
	localID, err := peer.IDFromPrivateKey(local)
	if err != nil {
		t.Fatal(err)
	}
	genesis := &sobject.SOState{Config: &sobject.SharedObjectConfig{Participants: []*sobject.SOParticipantConfig{
		participantCfg(mustPeerIDStr(t, owner), sobject.SOParticipantRole_SOParticipantRole_OWNER),
		participantCfg(mustPeerIDStr(t, reader), sobject.SOParticipantRole_SOParticipantRole_READER),
		participantCfg(localID.String(), sobject.SOParticipantRole_SOParticipantRole_WRITER),
	}}}
	trustSnapshotConfig(t, soID, genesis, owner)
	genesis.KeyEpochs = []*sobject.SOKeyEpoch{{Grants: []*sobject.SOGrant{buildGrant(t, soID, owner, local.GetPublic())}}}
	anchor := &sobject.SOState{Config: genesis.Config.CloneVT(), KeyEpochs: genesis.KeyEpochs}

	// invite advances candidate's config by an ADD_INVITE change signed by
	// signer. A non-owner signer forges the suffix: it claims the owner role
	// in the config its change carries.
	invite := func(candidate *sobject.SOState, signer crypto.PrivKey) *sobject.SOConfigChange {
		authority := candidate.Config.CloneVT()
		for _, participant := range authority.Participants {
			if participant.GetPeerId() == mustPeerIDStr(t, signer) {
				participant.Role = sobject.SOParticipantRole_SOParticipantRole_OWNER
			}
		}
		change, err := sobject.BuildSOConfigChange(soID, authority, authority, sobject.SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_ADD_INVITE, signer, nil)
		if err != nil {
			t.Fatal(err)
		}
		next, err := sobject.VerifyConfigChange(soID, authority, change)
		if err != nil {
			t.Fatal(err)
		}
		candidate.Config = next
		return change
	}

	for _, test := range []struct {
		// name identifies the offer.
		name string
		// build returns the offered candidate and its suffix from the anchor.
		build func() (*sobject.SOState, []*sobject.SOConfigChange)
		// wantError identifies the refusal, or is empty when the offer hydrates.
		wantError string
	}{
		{name: "owner suffix hydrates", build: func() (*sobject.SOState, []*sobject.SOConfigChange) {
			candidate := genesis.CloneVT()
			change := invite(candidate, owner)
			advanceSnapshotCheckpoint(t, soID, candidate, owner)
			return candidate, []*sobject.SOConfigChange{change}
		}},
		{name: "anchor head hydrates", build: func() (*sobject.SOState, []*sobject.SOConfigChange) {
			candidate := genesis.CloneVT()
			advanceSnapshotCheckpoint(t, soID, candidate, owner)
			return candidate, nil
		}},
		{name: "forged suffix", build: func() (*sobject.SOState, []*sobject.SOConfigChange) {
			candidate := genesis.CloneVT()
			change := invite(candidate, reader)
			advanceSnapshotCheckpoint(t, soID, candidate, owner)
			return candidate, []*sobject.SOConfigChange{change}
		}, wantError: "authority"},
		{name: "head ahead without suffix", build: func() (*sobject.SOState, []*sobject.SOConfigChange) {
			candidate := genesis.CloneVT()
			_ = invite(candidate, owner)
			advanceSnapshotCheckpoint(t, soID, candidate, owner)
			return candidate, nil
		}, wantError: "history"},
		{name: "self promotion at the anchor head", build: func() (*sobject.SOState, []*sobject.SOConfigChange) {
			candidate := genesis.CloneVT()
			candidate.Config.Participants[1].Role = sobject.SOParticipantRole_SOParticipantRole_OWNER
			advanceSnapshotCheckpoint(t, soID, candidate, reader)
			return candidate, nil
		}, wantError: "configuration authority"},
		{name: "reader signed checkpoint", build: func() (*sobject.SOState, []*sobject.SOConfigChange) {
			candidate := genesis.CloneVT()
			advanceSnapshotCheckpoint(t, soID, candidate, reader)
			return candidate, nil
		}, wantError: "checkpoint"},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Offer the candidate to a fresh anchor-only receiver.
			candidate, changes := test.build()
			host, states, helds := newAnchorMemHost(soID, anchor.CloneVT())
			t.Cleanup(host.ClearContext)
			before := helds.GetValue()
			syncer := NewSOSync(gateLogger(), nil, nil, soID, localID, local, host, nopPeerObserver{})
			err := runAnchorExchange(t, syncer, t.Context(), candidate, changes)

			// An authorized candidate hydrates the receiver.
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
				if !states.GetValue().EqualVT(candidate) || !helds.GetValue().HasContent() {
					t.Fatal("authorized candidate did not hydrate the anchor")
				}
				return
			}

			// A refused candidate leaves the anchor alone and publishes nothing.
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("error = %v, want %q", err, test.wantError)
			}
			if states.GetValue() != nil || helds.GetValue() != before {
				t.Fatal("refused candidate changed the held anchor")
			}
		})
	}
}
