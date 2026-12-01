package sobject

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/pkg/errors"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/sirupsen/logrus"
)

// appendOps is a processor that appends each operation's data to the state,
// and refuses an operation whose data is "refuse".
func appendOps(_ context.Context, _ SharedObjectStateSnapshot, cur []byte, ops []*SOOperationInner) (*[]byte, []*SOOperationResult, error) {
	op := ops[0]
	if string(op.GetOpData()) == "refuse" {
		return nil, []*SOOperationResult{
			BuildSOOperationResult(op.GetPeerId(), op.GetNonce(), false, &SOOperationRejectionErrorDetails{ErrorMsg: "refused"}),
		}, nil
	}
	next := append(slices.Clone(cur), op.GetOpData()...)
	return &next, nil, nil
}

// foldTest folds snap through appendOps.
func foldTest(t *testing.T, snap SharedObjectStateSnapshot) *FoldResult {
	t.Helper()
	res, err := Fold(t.Context(), snap, appendOps)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestFoldOutcomes checks that the fold applies decodable operations from
// writers and reports why it skipped the others.
func TestFoldOutcomes(t *testing.T) {
	// Hold an owner, a writer and a reader.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers,
		SOParticipantRole_SOParticipantRole_OWNER,
		SOParticipantRole_SOParticipantRole_WRITER,
		SOParticipantRole_SOParticipantRole_READER,
	)

	// The owner and writer write, the writer acknowledges, the writer's
	// processor refuses one, and the reader writes, once encrypted and once
	// in plain text.
	applied := []*SOOperation{
		writeTestOp(t, state, keys[0], "a"),
		writeTestOp(t, state, keys[1], "b"),
		writeTestOp(t, state, keys[1], ""),
	}
	refused := writeTestOp(t, state, keys[1], "refuse")
	reader := writeTestOp(t, state, keys[2], "c")
	plain, err := BuildSOOperation(mockSharedObjectID, keys[0], []byte("plain"), linkAt(state, keys[0], 2), NewSOOperationLocalID())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := state.AddOperation(mockSharedObjectID, plain); err != nil {
		t.Fatal(err)
	}

	// Each operation has its outcome and only the applied ones change the state.
	res := foldTest(t, testHandle(t, state, keys[2]))
	if len(res.Outcomes) != 6 {
		t.Fatalf("placed %d operations; want 6", len(res.Outcomes))
	}
	want := map[string]string{
		string(refused.Hash()): "refused",
		string(reader.Hash()):  "its author could not write to the shared object",
		string(plain.Hash()):   "its data could not be decoded",
	}
	for _, op := range applied {
		want[string(op.Hash())] = ""
	}
	for _, outcome := range res.Outcomes {
		if got := outcome.Reason; got != want[string(outcome.Hash)] {
			t.Fatalf("operation %x: reason %q; want %q", outcome.Hash, got, want[string(outcome.Hash)])
		}
	}
	if len(res.StateData) != 2 || !bytes.ContainsRune(res.StateData, 'a') || !bytes.ContainsRune(res.StateData, 'b') {
		t.Fatalf("folded state %q; want a and b", res.StateData)
	}

	// A member whose own grant does not open refuses nothing: the fold stops
	// with an error replay retries, rather than recording every operation as
	// refused and folding an empty state.
	broken := state.CloneVT()
	grant := broken.CurrentKeyEpoch().FindGrant(peers[2].GetPeerID().String())
	grant.InnerData[len(grant.InnerData)-1] ^= 1
	_, err = Fold(t.Context(), testHandle(t, broken, keys[2]), appendOps)
	if !errors.Is(err, ErrKeyEpochUnreadable) {
		t.Fatalf("fold with an unopened grant: %v; want ErrKeyEpochUnreadable", err)
	}

	// A build that lacks the epoch's transform step holds the same way, since
	// a later build reads what this one cannot.
	peerID := peers[2].GetPeerID()
	lacking := NewSOStateParticipantHandle(logrus.New().WithField("test", t.Name()), block_transform.NewStepFactorySet(), mockSharedObjectID, state, keys[2], peerID)
	_, err = Fold(t.Context(), lacking, appendOps)
	if !errors.Is(err, ErrKeyEpochUnreadable) {
		t.Fatalf("fold without the epoch's transform step: %v; want ErrKeyEpochUnreadable", err)
	}
	if health, ok := GetSharedObjectHealthFromError(err); !ok ||
		health.GetCommonReason() != SharedObjectHealthCommonReason_SHARED_OBJECT_HEALTH_COMMON_REASON_TRANSFORM_UNSUPPORTED {
		t.Fatalf("health of a missing transform step = %v; want TRANSFORM_UNSUPPORTED", health)
	}
}

// TestFoldOfflineMembersConverge checks that two members who write while
// offline from each other each see their own write at once and reach the same
// state after exchanging operations.
func TestFoldOfflineMembersConverge(t *testing.T) {
	// Both members start from the same genesis.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	genesis, _ := newTestSOState(t, peers)
	states := []*SOState{genesis.CloneVT(), genesis.CloneVT()}

	// Each writes twice offline and sees its own writes.
	var written [2][]*SOOperation
	for i, state := range states {
		for _, data := range []string{"x", "y"} {
			written[i] = append(written[i], writeTestOp(t, state, keys[i], string(rune('a'+i))+data))
		}
		res := foldTest(t, testHandle(t, state, keys[i]))
		if len(res.Outcomes) != 2 || res.Outcomes[0].Reason != "" || res.Outcomes[1].Reason != "" {
			t.Fatalf("member %d does not see its own writes: %+v", i, res.Outcomes)
		}
	}

	// Each receives the other's operations, in the order the other wrote them.
	for i, state := range states {
		for _, op := range written[1-i] {
			if _, err := state.AddOperation(mockSharedObjectID, op); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Both hold the same set and fold it to the same state and outcomes.
	if !states[0].EqualVT(states[1]) {
		t.Fatal("members hold different states after the exchange")
	}
	res := [2]*FoldResult{}
	for i, state := range states {
		res[i] = foldTest(t, testHandle(t, state, keys[i]))
	}
	if !bytes.Equal(res[0].StateData, res[1].StateData) || len(res[0].StateData) != 8 {
		t.Fatalf("members folded %q and %q", res[0].StateData, res[1].StateData)
	}
	if !slices.EqualFunc(res[0].Outcomes, res[1].Outcomes, func(a, b FoldOutcome) bool {
		return bytes.Equal(a.Hash, b.Hash) && a.Reason == b.Reason
	}) {
		t.Fatal("members placed the operations differently")
	}
}

// TestFoldPinsRemovedMember checks that replay applies a removed member's
// operations up to the one the removal pinned and skips the later ones, even
// though each is signed under a config that listed the member.
func TestFoldPinsRemovedMember(t *testing.T) {
	// The writer writes under the genesis config before the owner removes
	// the writer.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	state, genesis := newTestSOState(t, peers)
	removedID := peers[1].GetPeerID().String()
	early := writeTestOp(t, state, keys[1], "early")
	kept := writeTestOp(t, state, keys[0], "kept")

	// The owner signs the removal from the operations it holds.
	next := state.GetConfig().CloneVT()
	next.Participants = next.Participants[:1]
	if err := pinRemovedAuthors(mockSharedObjectID, state, next, []string{removedID}, nil); err != nil {
		t.Fatal(err)
	}
	removal, err := BuildSOConfigChange(mockSharedObjectID, state.GetConfig(), next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, keys[0], nil)
	if err != nil {
		t.Fatal(err)
	}

	// The writer, still offline, writes again under the genesis config.
	late := writeTestOp(t, state, keys[1], "late")
	state.Config, err = VerifyConfigChange(mockSharedObjectID, state.GetConfig(), removal)
	if err != nil {
		t.Fatal(err)
	}
	if err := pruneRemovedParticipants(mockSharedObjectID, state, map[string]struct{}{removedID: {}}, keys[0]); err != nil {
		t.Fatal(err)
	}

	// Replay applies the pinned and the owner's operations and skips the late one.
	res := foldTest(t, testHandle(t, state, keys[0], genesis))
	for _, tc := range []struct {
		peerID string
		op     *SOOperation
		reason string
	}{
		{removedID, early, ""},
		{peers[0].GetPeerID().String(), kept, ""},
		{removedID, late, ReasonRemoved},
	} {
		got := res.Outcome(tc.peerID, mustInner(t, tc.op).GetLocalId())
		if got == nil || got.Reason != tc.reason {
			t.Fatalf("operation outcome %+v; want reason %q", got, tc.reason)
		}
	}
}

// TestFoldCutsRemovedMember checks a removal that admits the removed member's
// operations only through a chosen nonce: replay rejects every later one, even
// one the members already held, while the other members' operations apply. A
// cut above the member's latest operation is refused, and a zero cut admits
// none of its operations.
func TestFoldCutsRemovedMember(t *testing.T) {
	// The writer writes three operations, the owner one, before the removal.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	removedID := peers[1].GetPeerID().String()
	ownerID := peers[0].GetPeerID().String()
	for _, tc := range []struct {
		name    string
		through uint64
		applied []string
	}{
		{"mid", 1, []string{"w1"}},
		{"zero", 0, nil},
		{"head", 3, []string{"w1", "w2", "w3"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, genesis := newTestSOState(t, peers)
			writes := map[string]*SOOperation{}
			for _, data := range []string{"w1", "w2", "w3"} {
				writes[data] = writeTestOp(t, state, keys[1], data)
			}
			kept := writeTestOp(t, state, keys[0], "kept")

			// A cut above the writer's latest operation is refused.
			above := state.GetConfig().CloneVT()
			above.Participants = above.Participants[:1]
			if err := pinRemovedAuthors(mockSharedObjectID, state, above, []string{removedID}, map[string]uint64{removedID: 4}); err == nil {
				t.Fatal("cut above the writer's head was accepted")
			}

			// The owner removes the writer through the chosen nonce.
			next := state.GetConfig().CloneVT()
			next.Participants = next.Participants[:1]
			if err := pinRemovedAuthors(mockSharedObjectID, state, next, []string{removedID}, map[string]uint64{removedID: tc.through}); err != nil {
				t.Fatal(err)
			}
			removal, err := BuildSOConfigChange(mockSharedObjectID, state.GetConfig(), next, SOConfigChangeType_SO_CONFIG_CHANGE_TYPE_REMOVE_PARTICIPANT, keys[0], nil)
			if err != nil {
				t.Fatal(err)
			}

			// The writer, still offline, writes again, but that
			// write never applies.
			writes["late"] = writeTestOp(t, state, keys[1], "late")
			state.Config, err = VerifyConfigChange(mockSharedObjectID, state.GetConfig(), removal)
			if err != nil {
				t.Fatal(err)
			}
			if err := pruneRemovedParticipants(mockSharedObjectID, state, map[string]struct{}{removedID: {}}, keys[0]); err != nil {
				t.Fatal(err)
			}

			// Replay applies the writer's operations through the cut and the
			// owner's operation, and rejects every other write of the writer.
			res := foldTest(t, testHandle(t, state, keys[0], genesis))
			if got := res.Outcome(ownerID, mustInner(t, kept).GetLocalId()); got == nil || got.Reason != "" {
				t.Fatalf("owner operation outcome %+v; want applied", got)
			}
			for data, op := range writes {
				want := ReasonRemoved
				if slices.Contains(tc.applied, data) {
					want = ""
				}
				got := res.Outcome(removedID, mustInner(t, op).GetLocalId())
				if got == nil || got.Reason != want {
					t.Fatalf("write %s outcome %+v; want reason %q", data, got, want)
				}
			}
		})
	}
}

// mustInner returns the verified body of op.
func mustInner(t *testing.T, op *SOOperation) *SOOperationInner {
	t.Helper()
	inner, err := op.UnmarshalInner()
	if err != nil {
		t.Fatal(err)
	}
	return inner
}
