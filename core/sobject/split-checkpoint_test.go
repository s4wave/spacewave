package sobject

import (
	"bytes"
	"context"
	"slices"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/sirupsen/logrus"
)

// TestOwnersApartKeepOneCheckpointLine checks that two owners of a local Space
// who each write past RosterDropBytes apart sign one line of checkpoints: only
// the checkpointer drops the other owner and trims, and once they meet again
// both reach one checkpoint that covers every edit of both.
func TestOwnersApartKeepOneCheckpointLine(t *testing.T) {
	// Host one Space on the Devices of owners A and B, with a body driver each.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	le := logrus.New().WithField("test", t.Name())
	var hosts [2]*localKeyHost
	var drivers [2]*BodyDriver
	for i, key := range keys {
		hosts[i] = newLocalKeyHost(t, state, key, genesis)
		so := &testDriverSharedObject{peerID: peers[i].GetPeerID()}
		drivers[i] = NewBodyDriver(le, so, &testBody{hashed: true}, nil, NewBodyCheckpointer(hosts[i].SOHost, key, testStepFactorySet(), 0))
	}
	records := []*SOConfigChange{genesis}

	// write adds an operation of owner i, and maintain does one round of its
	// roster and checkpoint duties.
	ids := []string{peers[0].GetPeerID().String(), peers[1].GetPeerID().String()}
	write := func(i int, data []byte) {
		t.Helper()
		if _, _, err := hosts[i].AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[i], data); err != nil {
			t.Fatal(err)
		}
	}
	maintain := func(i int) {
		t.Helper()
		held := hosts[i].states.GetValue()
		next := nextRosterDropped(held.GetConfig(), mustOperationSet(t, held), ids[i], false)
		if changed, err := SetSORoster(t.Context(), hosts[i].SOHost, next, keys[i]); err != nil {
			t.Fatal(err)
		} else if changed {
			records = append(records, hosts[i].record(t))
		}
		if err := drivers[i].Step(t.Context(), testHandle(t, hosts[i].states.GetValue(), keys[i], records...)); err != nil {
			t.Fatal(err)
		}
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Millisecond) {
			drivers[i].mtx.Lock()
			storing := drivers[i].storing
			drivers[i].mtx.Unlock()
			if !storing {
				return
			}
			if time.Now().After(deadline) {
				t.Fatal("the checkpoint did not store")
			}
		}
	}

	// Apart, each owner writes past the size at which it would drop the other.
	edit := bytes.Repeat([]byte("x"), MaxInnerDataSize/2)
	var last [2]uint64
	for i := range hosts {
		for mustOperationSet(t, hosts[i].states.GetValue()).Size() < RosterDropBytes {
			write(i, edit)
			last[i]++
		}
		maintain(i)
	}
	if height := mustHeight(t, hosts[0].states.GetValue()); height != 1 {
		t.Fatalf("the checkpointer is at height %d; want 1", height)
	}
	apart := hosts[1].states.GetValue()
	if height := mustHeight(t, apart); height != 0 || len(apart.GetOps()) != int(last[1]) || len(apart.GetConfig().GetRosterDroppedPeerIds()) != 0 {
		t.Fatalf("the other owner is at height %d with %d operations and dropped %v", height, len(apart.GetOps()), apart.GetConfig().GetRosterDroppedPeerIds())
	}

	// Together, they exchange states and acknowledge until A's checkpoint
	// covers the last edit of B.
	exchange := func(from, to int) {
		t.Helper()
		if err := hosts[to].ImportPeerSnapshot(t.Context(), hosts[from].states.GetValue(), records, peers[to].GetPeerID(), nil); err != nil {
			t.Fatalf("import from %d into %d: %v", from, to, err)
		}
	}
	for round := 0; !coversNonce(t, hosts[0].states.GetValue(), peers[1].GetPeerID(), last[1]); round++ {
		if round == 16 {
			t.Fatal("the checkpoint does not reach the other owner's edits")
		}
		exchange(0, 1)
		write(1, nil)
		exchange(1, 0)
		write(0, nil)
		maintain(0)
	}
	exchange(0, 1)
	maintain(1)

	// Both hold one checkpoint over every edit, and replayed to its state.
	for i, host := range hosts {
		if !bytes.Equal(host.states.GetValue().GetCheckpoint().Hash(), hosts[0].states.GetValue().GetCheckpoint().Hash()) {
			t.Fatal("the owners hold different checkpoints")
		}
		for j, nonce := range last {
			if !coversNonce(t, host.states.GetValue(), peers[j].GetPeerID(), nonce) {
				t.Fatalf("owner %d lost edits of owner %d", i, j)
			}
		}
		if drivers[i].mismatch != nil {
			t.Fatalf("owner %d replayed to another state", i)
		}
	}
}

// TestSplitCheckpointKeepsBothHistories checks that a replica refuses the state
// of a history its checkpoint does not belong to, at any distance in height and
// in both directions, without changing what it holds, and still takes a
// descendant across a skipped height and a lagging peer's edits.
func TestSplitCheckpointKeepsBothHistories(t *testing.T) {
	// Two owners each checkpoint their own edits, as builds that let the
	// second one take over did.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	base, genesis := newTestSOState(t, peers, owner, owner)
	line := func(signer crypto.PrivKey, heights int) []*SOState {
		states := []*SOState{base.Clone()}
		for range heights {
			next := states[len(states)-1].Clone()
			writeTestOp(t, next, signer, "covered")
			advanceTestCheckpoint(t, next, signer)
			states = append(states, next)
		}
		return states
	}
	first, second := line(keys[0], 3), line(keys[1], 3)

	// No height of one history enters the other.
	for i := 1; i <= 3; i++ {
		for j := 1; j <= 3; j++ {
			for _, pair := range [][2]*SOState{{first[i], second[j]}, {second[j], first[i]}} {
				host := newLocalKeyHost(t, pair[0], keys[2], genesis)
				held := host.states.GetValue()
				incoming := pair[1].Clone()
				writeTestOp(t, incoming, keys[0], "above")
				if err := host.ImportPeerSnapshot(t.Context(), incoming, nil, peers[2].GetPeerID(), nil); !errors.Is(err, ErrCheckpointSplit) {
					t.Fatalf("import of heights %d and %d: %v", i, j, err)
				}
				if host.states.GetValue() != held {
					t.Fatal("the refused import changed the state")
				}
			}
		}
	}

	// A descendant two heights up is adopted.
	host := newLocalKeyHost(t, first[1], keys[2], genesis)
	if err := host.ImportPeerSnapshot(t.Context(), first[3], nil, peers[2].GetPeerID(), nil); err != nil {
		t.Fatal(err)
	}
	if height := mustHeight(t, host.states.GetValue()); height != 3 {
		t.Fatalf("height %d after a descendant; want 3", height)
	}

	// An ancestor is ignored, and the edit that comes with it is kept.
	lagging := first[1].Clone()
	writeTestOp(t, lagging, keys[2], "late")
	if err := host.ImportPeerSnapshot(t.Context(), lagging, nil, peers[2].GetPeerID(), nil); err != nil {
		t.Fatal(err)
	}
	if state := host.states.GetValue(); mustHeight(t, state) != 3 || len(state.GetOps()) != 1 {
		t.Fatalf("height %d with %d operations after a lagging peer", mustHeight(t, state), len(state.GetOps()))
	}
}

// TestCheckpointerHandoverNeedsItsSignature checks that an owner of a local
// Space cannot take over the checkpoints by a roster change, while the
// checkpointer can hand them over and an owner can remove it.
func TestCheckpointerHandoverNeedsItsSignature(t *testing.T) {
	// Owner A checkpoints ahead of owner B.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	ids := []string{peers[0].GetPeerID().String(), peers[1].GetPeerID().String()}

	// B cannot drop A from the roster, and may on a server ordered Space.
	host := newLocalKeyHost(t, state, keys[1], genesis)
	if _, err := SetSORoster(t.Context(), host.SOHost, ids[:1], keys[1]); !errors.Is(err, ErrRosterTakeover) {
		t.Fatalf("takeover: %v", err)
	}
	if host.writes != 0 {
		t.Fatal("the refused takeover wrote the state")
	}
	ordered, _ := newTestSOHost(t.Context(), state.Clone())
	if changed, err := SetSORoster(t.Context(), ordered, ids[:1], keys[1]); err != nil || !changed {
		t.Fatalf("takeover on a server ordered Space: %v, %v", changed, err)
	}

	// A hands its checkpoints to B, whose next change may keep them.
	handed := newLocalKeyHost(t, state, keys[0], genesis)
	if changed, err := SetSORoster(t.Context(), handed.SOHost, ids[:1], keys[0]); err != nil || !changed {
		t.Fatalf("handover: %v, %v", changed, err)
	}
	if got := handed.states.GetValue().GetConfig().Checkpointer(); got != ids[1] {
		t.Fatalf("checkpointer %s after the handover", got)
	}

	// A person on B removes A.
	if removed, err := RemoveSOParticipant(t.Context(), host.SOHost, ids[0], keys[1], nil); err != nil || !removed {
		t.Fatalf("removal of the checkpointer: %v, %v", removed, err)
	}
	if got := host.states.GetValue().GetConfig().Checkpointer(); got != ids[1] {
		t.Fatalf("checkpointer %s after the removal", got)
	}
}

// TestCheckpointAfterHandoverIsStale checks that a checkpoint built before this
// device handed its checkpoints over is not signed afterwards.
func TestCheckpointAfterHandoverIsStale(t *testing.T) {
	// A holds a stable operation, then hands over to B.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner)
	writeTestOp(t, state, keys[0], "edit")
	writeTestOp(t, state, keys[1], "")
	host := newLocalKeyHost(t, state, keys[0], genesis)
	prefix := mustOperationSet(t, state).StablePoint(state.GetConfig().TrimRoster())
	if len(prefix) == 0 {
		t.Fatal("fixture has no stable operation")
	}
	if _, err := SetSORoster(t.Context(), host.SOHost, []string{peers[0].GetPeerID().String()}, keys[0]); err != nil {
		t.Fatal(err)
	}

	// The key and the operation still allow a checkpoint, and the locked step
	// refuses it.
	host.wantExposure(t, SOKeyFresh)
	held := host.states.GetValue()
	if stable := mustOperationSet(t, held).StablePoint(held.GetConfig().TrimRoster()); len(stable) < len(prefix) {
		t.Fatalf("%d operations are stable after the handover; want %d", len(stable), len(prefix))
	}
	so := &testDriverSharedObject{peerID: peers[0].GetPeerID()}
	le := logrus.New().WithField("test", t.Name())
	checkpointer := NewBodyCheckpointer(host.SOHost, keys[0], testStepFactorySet(), 0)
	if err := checkpointer.adoptHeld(context.Background(), le, so, slices.Clone(prefix), nil, []byte("state"), 0); !errors.Is(err, errCheckpointStale) {
		t.Fatalf("checkpoint after the handover: %v", err)
	}
	if height := mustHeight(t, host.states.GetValue()); height != 0 {
		t.Fatalf("height %d; want 0", height)
	}
}

// TestCheckpointingSessionLeavesRoster checks that a device whose Session is
// listed before its storage identity drops the Session from the roster, which
// only the Session's key may sign.
func TestCheckpointingSessionLeavesRoster(t *testing.T) {
	// A Session checkpoints ahead of its storage identity and owner B.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	owner := SOParticipantRole_SOParticipantRole_OWNER
	state, genesis := newTestSOState(t, peers, owner, owner, owner)
	host := newLocalKeyHost(t, state, keys[1], genesis)
	session := []string{peers[0].GetPeerID().String()}

	// The storage identity alone cannot drop it, and with its key can.
	if _, err := DropFromSORoster(t.Context(), host.SOHost, session, keys[1]); !errors.Is(err, ErrRosterTakeover) {
		t.Fatalf("drop without the Session's key: %v", err)
	}
	if changed, err := DropFromSORoster(t.Context(), host.SOHost, session, keys[1], keys[0]); err != nil || !changed {
		t.Fatalf("drop: %v, %v", changed, err)
	}
	if got := host.states.GetValue().GetConfig().Checkpointer(); got != peers[1].GetPeerID().String() {
		t.Fatalf("checkpointer %s after the drop", got)
	}

	// The storage identity signs a drop that moves no checkpoints.
	other := []string{peers[2].GetPeerID().String()}
	if changed, err := DropFromSORoster(t.Context(), host.SOHost, other, keys[1], keys[0]); err != nil || !changed {
		t.Fatalf("second drop: %v, %v", changed, err)
	}
	_, signer, err := host.record(t).GetSignatures()[0].Signer()
	if err != nil || signer != peers[1].GetPeerID() {
		t.Fatalf("second drop signed by %s, %v", signer, err)
	}
}

// TestPromotionKeepsCheckpointer checks that an owner can raise a participant
// listed before the checkpointer of a local Space, and that the checkpoints
// stay with the checkpointer.
func TestPromotionKeepsCheckpointer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		raise func(ctx context.Context, host *SOHost, keys []crypto.PrivKey, id string) error
	}{
		{"promoted", func(ctx context.Context, host *SOHost, keys []crypto.PrivKey, id string) error {
			return PromoteSOOwner(ctx, host, keys[3], id)
		}},
		{"added again", func(ctx context.Context, host *SOHost, keys []crypto.PrivKey, id string) error {
			_, _, _, err := AddSOParticipant(ctx, host, mockSharedObjectID, keys[3], id, id, keys[1].GetPublic(), SOParticipantRole_SOParticipantRole_OWNER, "", "", nil)
			return err
		}},
		{"with a departure", func(ctx context.Context, host *SOHost, keys []crypto.PrivKey, id string) error {
			state, err := host.GetHostState(ctx)
			if err != nil {
				return err
			}
			request, err := BuildSOLeaveRequest(mockSharedObjectID, state.GetConfig().GetConfigChainHash(), keys[4])
			if err != nil {
				return err
			}
			_, err = leaveSOParticipants(ctx, host, keys[3], request, []string{id})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The first owner is gone, so the third peer checkpoints. A writer
			// is listed before it, and another owner after it.
			peers := createMockPeers(t, 5)
			keys := mustPrivKeys(t, peers)
			owner, writer := SOParticipantRole_SOParticipantRole_OWNER, SOParticipantRole_SOParticipantRole_WRITER
			state, genesis := newTestSOState(t, peers, owner, writer, owner, owner, writer)
			host := newLocalKeyHost(t, state, keys[3], genesis)
			if removed, err := RemoveSOParticipant(t.Context(), host.SOHost, peers[0].GetPeerID().String(), keys[3], nil); err != nil || !removed {
				t.Fatalf("removal: %v, %v", removed, err)
			}

			// The other owner raises the writer.
			raised := peers[1].GetPeerID().String()
			if err := tc.raise(t.Context(), host.SOHost, keys, raised); err != nil {
				t.Fatal(err)
			}
			cfg := host.states.GetValue().GetConfig()
			if !isConfigOwner(cfg, raised) || cfg.Checkpointer() != peers[2].GetPeerID().String() {
				t.Fatalf("role %v, checkpointer %s", cfg.GetParticipantRole(raised), cfg.Checkpointer())
			}

			// The checkpointer returns it to the roster, which hands over.
			if changed, err := SetSORoster(t.Context(), host.SOHost, nil, keys[2]); err != nil || !changed {
				t.Fatalf("return to the roster: %v, %v", changed, err)
			}
			if got := host.states.GetValue().GetConfig().Checkpointer(); got != raised {
				t.Fatalf("checkpointer %s after the return", got)
			}
		})
	}
}

// TestMergeKeepsCheckpointer checks that a merge of a promotion with the
// checkpointer's return of the same writer to the roster leaves the
// checkpoints with the checkpointer, whichever branch wins. Neither branch
// moves them alone, and the owner that signs the merge cannot consent for the
// checkpointer.
func TestMergeKeepsCheckpointer(t *testing.T) {
	for _, tc := range []struct {
		name string
		// promotionWins makes the branch of the promoting owner the longer one.
		promotionWins bool
	}{{name: "return wins"}, {name: "promotion wins", promotionWins: true}} {
		t.Run(tc.name, func(t *testing.T) {
			// The first owner is gone. C checkpoints ahead of owner O and has
			// dropped writer W, which is listed first.
			peers := createMockPeers(t, 5)
			keys := mustPrivKeys(t, peers)
			owner, writer := SOParticipantRole_SOParticipantRole_OWNER, SOParticipantRole_SOParticipantRole_WRITER
			state, genesis := newTestSOState(t, peers, owner, writer, owner, owner, writer)
			ids := make([]string, len(peers))
			for i, p := range peers {
				ids[i] = p.GetPeerID().String()
			}
			w, c, o := 1, 2, 3
			checkpointer := newLocalKeyHost(t, state, keys[c], genesis)
			if _, err := RemoveSOParticipant(t.Context(), checkpointer.SOHost, ids[0], keys[c], nil); err != nil {
				t.Fatal(err)
			}
			if _, err := SetSORoster(t.Context(), checkpointer.SOHost, ids[w:w+1], keys[c]); err != nil {
				t.Fatal(err)
			}
			fork := checkpointer.states.GetValue()
			forkHash := fork.GetConfig().GetConfigChainHash()
			shared, err := checkpointer.ReadConfigHistory(t.Context(), genesisHash(t, genesis), forkHash)
			if err != nil {
				t.Fatal(err)
			}
			shared = append([]*SOConfigChange{genesis}, shared...)
			promoter := newLocalKeyHost(t, fork, keys[o], shared...)

			// Apart, O raises W while C returns W to the roster, and one of
			// them also removes the last writer.
			if err := PromoteSOOwner(t.Context(), promoter.SOHost, keys[o], ids[w]); err != nil {
				t.Fatal(err)
			}
			if _, err := SetSORoster(t.Context(), checkpointer.SOHost, nil, keys[c]); err != nil {
				t.Fatal(err)
			}
			winner, merger, signer, mergerKey := checkpointer, promoter, keys[c], keys[o]
			if tc.promotionWins {
				winner, merger, signer, mergerKey = promoter, checkpointer, keys[o], keys[c]
			}
			if _, err := RemoveSOParticipant(t.Context(), winner.SOHost, ids[4], signer, nil); err != nil {
				t.Fatal(err)
			}

			// The owner whose branch lost merges.
			branch, err := winner.ReadConfigHistory(t.Context(), forkHash, winner.states.GetValue().GetConfig().GetConfigChainHash())
			if err != nil {
				t.Fatal(err)
			}
			if err := merger.MergePeerBranch(t.Context(), winner.states.GetValue(), forkHash, branch, mergerKey, nil); err != nil {
				t.Fatal(err)
			}
			merge := merger.record(t)
			if merge.GetChangeType() != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE {
				t.Fatalf("head is a %v; want a merge", merge.GetChangeType())
			}
			merged := merger.states.GetValue().GetConfig()
			if !isConfigOwner(merged, ids[w]) || merged.Checkpointer() != ids[c] {
				t.Fatalf("W has role %v and %s checkpoints; want an owner beside C", merged.GetParticipantRole(ids[w]), merged.Checkpointer())
			}

			// The other owner adopts it, and only C can hand the checkpoints over.
			if err := winner.ImportPeerSnapshot(t.Context(), merger.states.GetValue(), []*SOConfigChange{merge}, merger.peerID(t, mergerKey), nil); err != nil {
				t.Fatal(err)
			}
			if _, err := SetSORoster(t.Context(), promoter.SOHost, nil, keys[o]); !errors.Is(err, ErrRosterTakeover) {
				t.Fatalf("handover signed by O: %v", err)
			}
			if _, err := SetSORoster(t.Context(), checkpointer.SOHost, nil, keys[c]); err != nil {
				t.Fatal(err)
			}
			if got := checkpointer.states.GetValue().GetConfig().Checkpointer(); got != ids[w] {
				t.Fatalf("%s checkpoints after C handed over; want W", got)
			}
		})
	}
}
