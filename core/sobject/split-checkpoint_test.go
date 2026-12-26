package sobject

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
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

// watchedObject is the SharedObject of a localKeyHost, for the loops that watch
// its state and sign roster changes as its key.
type watchedObject struct {
	SharedObject
	host *localKeyHost
	priv crypto.PrivKey
	id   peer.ID
	ctr  *ccontainer.CContainer[SharedObjectStateSnapshot]
}

// watchHost serves the states of host as the snapshots of priv until ctx ends.
func watchHost(ctx context.Context, t *testing.T, host *localKeyHost, priv crypto.PrivKey) *watchedObject {
	// Forward each state of the host.
	t.Helper()
	o := &watchedObject{host: host, priv: priv, id: host.peerID(t, priv), ctr: ccontainer.NewCContainer[SharedObjectStateSnapshot](nil)}
	le := logrus.New().WithField("test", t.Name())
	go func() {
		var held *SOState
		for {
			next, err := host.states.WaitValueChange(ctx, held, nil)
			if err != nil {
				return
			}
			held = next
			o.ctr.SetValue(NewSOStateParticipantHandle(le, testStepFactorySet(), mockSharedObjectID, held, priv, o.id).WithConfigHistory(host.ReadConfigEntry))
		}
	}()
	return o
}

// GetPeerID returns the peer of the key.
func (o *watchedObject) GetPeerID() peer.ID { return o.id }

// AccessSharedObjectState returns the forwarded states.
func (o *watchedObject) AccessSharedObjectState(context.Context, func()) (ccontainer.Watchable[SharedObjectStateSnapshot], func(), error) {
	return o.ctr, func() {}, nil
}

// SetRosterDropped signs the roster change with the key.
func (o *watchedObject) SetRosterDropped(ctx context.Context, dropped []string) (bool, error) {
	return SetSORoster(ctx, o.host.SOHost, dropped, o.priv)
}

// OrdersConfigChanges returns false, as in a local Space.
func (o *watchedObject) OrdersConfigChanges() bool { return false }

// TestPromotedOwnerReturns checks that an owner a promotion dropped from the
// roster takes the checkpoints over while its Device is online, although the
// checkpointer alone is on the roster and covered its own edits before the new
// owner could answer them. Both Devices run the loops a mounted Space runs.
func TestPromotedOwnerReturns(t *testing.T) {
	for _, tc := range []struct {
		name string
		// sequencer appoints the checkpointer as the sequencer, under which
		// writers acknowledge nothing else.
		sequencer bool
	}{{name: "merge"}, {name: "sequencer", sequencer: true}} {
		t.Run(tc.name, func(t *testing.T) {
			// C checkpoints on a Device that also holds the first owner's key.
			// Writer W is listed before C.
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			var loops sync.WaitGroup
			defer loops.Wait()
			defer cancel()
			peers := createMockPeers(t, 3)
			keys := mustPrivKeys(t, peers)
			owner, writer := SOParticipantRole_SOParticipantRole_OWNER, SOParticipantRole_SOParticipantRole_WRITER
			state, genesis := newTestSOState(t, peers, owner, writer, owner)
			w, c := peers[1].GetPeerID().String(), peers[2].GetPeerID().String()
			first := newLocalKeyHost(t, state, keys[2], genesis)
			if _, err := DropFromSORoster(ctx, first.SOHost, []string{peers[0].GetPeerID().String()}, keys[2], keys[0]); err != nil {
				t.Fatal(err)
			}
			if tc.sequencer {
				if _, err := SetSOSequencer(ctx, first.SOHost, c, keys[2]); err != nil {
					t.Fatal(err)
				}
			}

			// The other key raises W, which leaves the roster to C alone.
			if err := PromoteSOOwner(ctx, first.SOHost, keys[0], w); err != nil {
				t.Fatal(err)
			}
			if roster := first.states.GetValue().GetConfig().TrimRoster(); !slices.Equal(roster, []string{c}) {
				t.Fatalf("roster %v after the promotion; want C", roster)
			}

			// C writes, and its checkpoint covers the edit before W sees it.
			le := logrus.New().WithField("test", t.Name())
			write := func(host *localKeyHost, key crypto.PrivKey, data string) {
				t.Helper()
				if _, _, err := host.AddLocalOperation(ctx, le, testStepFactorySet(), key, []byte(data)); err != nil {
					t.Fatal(err)
				}
			}
			write(first, keys[2], "edit")
			if !tc.sequencer {
				checkpointed := first.states.GetValue().Clone()
				advanceTestCheckpoint(t, checkpointed, keys[2])
				if err := first.UpdateSOState(ctx, func(next *SOState) error {
					next.Checkpoint, next.Ops = checkpointed.Checkpoint, checkpointed.Ops
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				if held := first.states.GetValue(); mustHeight(t, held) != 1 || len(held.GetOps()) != 0 {
					t.Fatalf("height %d with %d operations; want C's edit covered", mustHeight(t, held), len(held.GetOps()))
				}
			}

			// W comes online from C's state. Run its acknowledger and C's roster.
			records, err := first.ReadConfigHistory(ctx, genesisHash(t, genesis), first.states.GetValue().GetConfig().GetConfigChainHash())
			if err != nil {
				t.Fatal(err)
			}
			second := newLocalKeyHost(t, first.states.GetValue(), keys[1], append([]*SOConfigChange{genesis}, records...)...)
			run := func(what string, loop func() error) {
				loops.Go(func() {
					if err := loop(); err != nil && ctx.Err() == nil {
						t.Errorf("%s ended with %v", what, err)
					}
				})
			}
			firstObject, secondObject := watchHost(ctx, t, first, keys[2]), watchHost(ctx, t, second, keys[1])
			run("the roster", func() error { return MaintainRoster(ctx, firstObject, firstObject) })
			run("the acknowledger", func() error {
				return Acknowledge(ctx, secondObject, func(ctx context.Context) error {
					_, _, err := second.AddLocalOperation(ctx, le, testStepFactorySet(), keys[1], nil)
					return err
				})
			})

			// W answers the config that dropped it, and C hands over.
			answered, err := second.states.WaitValueWithValidator(ctx, func(held *SOState) (bool, error) {
				set, err := held.OperationSet(mockSharedObjectID)
				return err == nil && set.WroteUnder(w, held.GetConfig().GetConfigChainHash()), err
			}, nil)
			if err != nil {
				t.Fatalf("W did not answer: %v", err)
			}
			if err := first.ImportPeerSnapshot(ctx, answered, nil, first.peerID(t, keys[2]), nil); err != nil {
				t.Fatal(err)
			}
			if _, err := first.states.WaitValueWithValidator(ctx, func(held *SOState) (bool, error) {
				return held.GetConfig().Checkpointer() == w, nil
			}, nil); err != nil {
				t.Fatalf("C did not return W: %v", err)
			}
			if _, signer, err := first.record(t).GetSignatures()[0].Signer(); err != nil || signer.String() != c {
				t.Fatalf("the handover is signed by %s, %v; want C", signer, err)
			}
		})
	}
}

// meet has the owner of key at to take in the state of from as sync does: it
// adopts a chain that holds its config head, and otherwise merges its own
// branch when the other one wins. fork is a config head both hold.
func meet(t *testing.T, to, from *localKeyHost, key crypto.PrivKey, fork []byte) {
	// Adopt a chain that follows or absorbs the held head.
	t.Helper()
	ctx := t.Context()
	state := from.states.GetValue()
	head := state.GetConfig().GetConfigChainHash()
	suffix, err := ReadConfigSuffix(ctx, to.states.GetValue().GetConfig().GetConfigChainHash(), head, from.ReadConfigEntry)
	if err == nil {
		if err := to.ImportPeerSnapshot(ctx, state, suffix, to.peerID(t, key), nil); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !errors.Is(err, ErrConfigHistoryUnavailable) {
		t.Fatal(err)
	}

	// Merge the held branch.
	branch, err := from.ReadConfigHistory(ctx, fork, head)
	if err != nil {
		t.Fatal(err)
	}
	if err := to.MergePeerBranch(ctx, state, fork, branch, key, nil); err != nil {
		t.Fatal(err)
	}
}

// ownersApart is one local Space on the Devices of several owners, listed in
// index order, that sync only when a test has them meet.
type ownersApart struct {
	t     *testing.T
	hosts []*localKeyHost
	keys  []crypto.PrivKey
	ids   []string
	// fork is the config head every Device starts from.
	fork []byte
}

// newOwnersApart starts n owners from one config. The roster drops those listed
// before the owner at checkpointer.
func newOwnersApart(t *testing.T, n, checkpointer int) *ownersApart {
	// List every peer as an owner.
	t.Helper()
	peers := createMockPeers(t, uint64(n))
	d := &ownersApart{t: t, keys: mustPrivKeys(t, peers)}
	roles := make([]SOParticipantRole, n)
	for i, p := range peers {
		roles[i] = SOParticipantRole_SOParticipantRole_OWNER
		d.ids = append(d.ids, p.GetPeerID().String())
	}
	state, genesis := newTestSOState(t, peers, roles...)
	records := []*SOConfigChange{genesis}

	// Name the checkpointer, and give each Device the config that does.
	if checkpointer != 0 {
		root := newLocalKeyHost(t, state, d.keys[0], genesis)
		if _, err := SetSORoster(t.Context(), root.SOHost, d.ids[:checkpointer], d.keys[0]); err != nil {
			t.Fatal(err)
		}
		state, records = root.states.GetValue(), append(records, root.record(t))
	}
	d.fork = state.GetConfig().GetConfigChainHash()
	for _, key := range d.keys {
		d.hosts = append(d.hosts, newLocalKeyHost(t, state, key, records...))
	}
	return d
}

// config returns the config Device i holds.
func (d *ownersApart) config(i int) *SharedObjectConfig {
	return d.hosts[i].states.GetValue().GetConfig()
}

// give has owner i, the checkpointer, hand the checkpoints to owner to through
// the product's own call.
func (d *ownersApart) give(i, to int) {
	d.t.Helper()
	if _, err := SetSORoster(d.t.Context(), d.hosts[i].SOHost, d.ids[:to], d.keys[i]); err != nil {
		d.t.Fatal(err)
	}
	if got := d.config(i).Checkpointer(); got != d.ids[to] {
		d.t.Fatalf("%s checkpoints after the move; want owner %d", got, to)
	}
}

// touch has owner i change a setting n times.
func (d *ownersApart) touch(i, n int) {
	d.t.Helper()
	for range n {
		next := d.ids[len(d.ids)-1]
		if d.config(i).GetSequencer().GetPeerId() == next {
			next = d.ids[len(d.ids)-2]
		}
		if _, err := SetSOSequencer(d.t.Context(), d.hosts[i].SOHost, next, d.keys[i]); err != nil {
			d.t.Fatal(err)
		}
	}
}

// meet has Device to take in the state of Device from.
func (d *ownersApart) meet(to, from int) {
	d.t.Helper()
	meet(d.t, d.hosts[to], d.hosts[from], d.keys[to], d.fork)
}

// merged returns the head of Device i, a merge that owner i signed.
func (d *ownersApart) merged(i int) *SOConfigChange {
	d.t.Helper()
	merge := d.hosts[i].record(d.t)
	if merge.GetChangeType() != SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_MERGE || !signedByPeer(merge, d.ids[i]) {
		d.t.Fatalf("head of owner %d is a %v; want its merge", i, merge.GetChangeType())
	}
	return merge
}

// agree checks that the Devices in devices hold one config that leaves the
// checkpoints with owner want.
func (d *ownersApart) agree(want int, devices ...int) {
	d.t.Helper()
	for _, i := range devices {
		if got := d.config(i).Checkpointer(); got != d.ids[want] {
			d.t.Fatalf("device %d: %s checkpoints; want owner %d", i, got, want)
		}
		if !EqualSOConfigs(d.config(i), d.config(devices[0])) {
			d.t.Fatalf("devices %d and %d hold different configs", i, devices[0])
		}
	}
}

// TestMergeFollowsNewestHandover checks that a merge leaves the checkpoints
// with the owner the newest handover named. The checkpointer hands them to W
// and W gives them back. An owner that still holds the handover, or the only
// one that holds the return, then merges.
func TestMergeFollowsNewestHandover(t *testing.T) {
	// W is listed before C and O but is off the roster, so C checkpoints.
	const w, c, o = 0, 1, 2
	for _, tc := range []struct {
		name string
		// run leaves O holding a branch that C's chain wins over.
		run func(d *ownersApart)
		// absorbed is how many records the merge of O absorbs.
		absorbed int
	}{
		{"old handover", func(d *ownersApart) {
			// O changes a setting on the handover. C absorbs the handover in a
			// merge onto W's chain, and W gives the checkpoints back on that.
			d.give(c, w)
			d.meet(o, c)
			d.touch(o, 1)
			d.touch(w, 2)
			d.meet(c, w)
			d.meet(w, c)
			d.give(w, c)
			d.meet(c, w)
		}, 3},
		{"new return", func(d *ownersApart) {
			// W absorbs both moves in a merge onto O's chain. C holds only its
			// own handover, on a longer chain.
			d.give(c, w)
			d.touch(o, 3)
			d.meet(w, c)
			d.give(w, c)
			d.meet(w, o)
			d.meet(o, w)
			d.touch(c, 4)
		}, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// O merges its branch onto C's chain.
			d := newOwnersApart(t, 3, c)
			tc.run(d)
			d.meet(o, c)
			if got := len(d.merged(o).GetMerge().GetBranch()); got != tc.absorbed {
				t.Fatalf("merge absorbs %d records; want %d", got, tc.absorbed)
			}

			// Every Device adopts the merge and names C, without W on the roster.
			d.meet(c, o)
			d.meet(w, o)
			d.agree(c, w, c, o)
			if dropped := d.config(o).GetRosterDroppedPeerIds(); !slices.Equal(dropped, d.ids[:1]) {
				t.Fatalf("the roster drops %v; want W", dropped)
			}

			// Only C can sign the next handover.
			if _, err := SetSORoster(t.Context(), d.hosts[o].SOHost, nil, d.keys[o]); !errors.Is(err, ErrRosterTakeover) {
				t.Fatalf("handover signed by O: %v", err)
			}
			d.give(c, w)
		})
	}
}

// TestMergeKeepsHandoverCycle checks that the checkpoints stay with C after
// they went from C to O, to W and back to C. O still holds its handover to W
// when it meets a chain that names O. The roster changes that would keep W there
// include one that O signs as the checkpointer, which reads as a handover newer
// than the return W signed. O would then name W while C checkpoints.
func TestMergeKeepsHandoverCycle(t *testing.T) {
	// C absorbs its handover to O in a merge onto W's chain. O hands the
	// checkpoints to W, absorbs both moves in a merge of its own, and W gives
	// the checkpoints back to C on that.
	const w, c, o = 0, 1, 2
	d := newOwnersApart(t, 3, c)
	d.touch(w, 3)
	d.give(c, o)
	d.meet(o, c)
	d.meet(c, w)
	d.merged(c)
	d.give(o, w)
	d.meet(o, w)
	apart := d.merged(o)
	d.meet(w, o)
	d.give(w, c)

	// C's chain wins over the one of O and still names O. O leaves the merge.
	d.touch(c, 1)
	d.meet(o, c)
	if got := d.hosts[o].record(t); !got.EqualVT(apart) {
		t.Fatalf("O signed a %v; want it to leave the merge", got.GetChangeType())
	}
	d.agree(w, o)

	// O meets the return, and C merges onto it. Each Device names C.
	d.touch(w, 2)
	d.meet(o, w)
	d.agree(c, o, w)
	d.meet(c, w)
	d.merged(c)
	d.meet(o, c)
	d.meet(w, c)
	d.agree(c, w, c, o)
}

// TestMergeKeepsCheckpointerPastRemovedOwner checks that a merge leaves the
// checkpoints with owner A when both branches name it. On one branch A handed
// them to B and B gave them back. The other branch removed B, so the merge drops
// the return B signed, and the merge rule alone names the next owner. That
// owner cannot sign the change that names A again without handing the
// checkpoints over, so it leaves the merge until its own branch wins.
func TestMergeKeepsCheckpointerPastRemovedOwner(t *testing.T) {
	const a, b, x, y = 0, 1, 2, 3
	for _, tc := range []struct {
		name            string
		remover, merger int
		// leaves makes the merger leave the merge to the remover.
		leaves bool
	}{
		{"last owner merges", x, y, false},
		{"next owner leaves the merge", y, x, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The merger holds the handover and the return.
			d := newOwnersApart(t, 4, a)
			d.give(a, b)
			d.meet(b, a)
			d.give(b, a)
			d.meet(a, b)
			d.meet(tc.merger, b)

			// Apart, another owner removes B on a longer chain.
			if removed, err := RemoveSOParticipant(t.Context(), d.hosts[tc.remover].SOHost, d.ids[b], d.keys[tc.remover], nil); err != nil || !removed {
				t.Fatalf("removal: %v, %v", removed, err)
			}
			d.touch(tc.remover, 3)
			held := d.hosts[tc.merger].record(t)
			d.meet(tc.merger, tc.remover)
			signer := tc.merger
			if tc.leaves {
				if got := d.hosts[tc.merger].record(t); !got.EqualVT(held) {
					t.Fatalf("the next owner signed a %v; want it to leave the merge", got.GetChangeType())
				}
				d.touch(tc.merger, 4)
				signer = tc.remover
				d.meet(signer, tc.merger)
			}
			d.merged(signer)

			// Each Device that is left adopts the merge and names A.
			for _, i := range []int{a, x, y} {
				if i != signer {
					d.meet(i, signer)
				}
			}
			d.agree(a, a, x, y)
			if isConfigOwner(d.config(a), d.ids[b]) {
				t.Fatal("the merge returned the removed owner")
			}
		})
	}
}
