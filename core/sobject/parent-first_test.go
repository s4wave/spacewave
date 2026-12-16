package sobject

import (
	"testing"
)

// TestMergeAdmitsCrossAuthorParentFirst reproduces the total cap stall of a
// peer merge (PendingByteCap.tla, PendingByteCap-cross.cfg). Four other
// authors hold 14.5 MiB of the receiver's 16 MiB total cap, and a snapshot
// carries author A's operation and author B's operation linking to it, each
// 1 MiB, with B's peer ID sorting first. Admitted per author in nonce order,
// B's operation fills the room and A's is refused, so the receiver holds an
// operation it can never order. Parent first, the merge takes A's operation,
// refuses B's, skips B's next operation and D's operation linking to B's, and
// still takes C's unrelated operation into the room left.
func TestMergeAdmitsCrossAuthorParentFirst(t *testing.T) {
	// Name the receiver, four other authors, and A, B, C and D, with B's
	// peer ID sorting before A's.
	peers := createMockPeers(t, 9)
	keys := mustPrivKeys(t, peers)
	localID := peers[0].GetPeerID()
	aKey, bKey := keys[5], keys[6]
	if peers[6].GetPeerID().String() > peers[5].GetPeerID().String() {
		aKey, bKey = bKey, aKey
	}
	cKey, dKey := keys[7], keys[8]

	// Hold 3.625 MiB pending from each of the four other authors.
	state, _ := newTestSOState(t, peers)
	for _, key := range keys[1:5] {
		fillAuthorPendingBytes(t, state, key, 0, nil, MaxPeerPendingBytes-384<<10)
	}
	host, current := newTestSOHost(t.Context(), state.Clone())

	// Build the snapshot: A's operation, B's chain linking to it, C's
	// unrelated operation, and D's operation linking to B's first.
	const big, small = 1 << 20, 1024
	snapshot := state.Clone()
	a1 := buildSizedTestOp(t, snapshot, aKey, 1, nil, big)
	b1 := buildSizedLinkedTestOp(t, snapshot, bKey, 1, nil, []*SOOperationPosition{opPosition(t, a1)}, big)
	b2 := buildSizedTestOp(t, snapshot, bKey, 2, b1.Hash(), small)
	c1 := buildSizedTestOp(t, snapshot, cKey, 1, nil, small)
	d1 := buildSizedLinkedTestOp(t, snapshot, dKey, 1, nil, []*SOOperationPosition{opPosition(t, b1)}, small)
	for _, op := range []*SOOperation{a1, b1, b2, c1, d1} {
		snapshot.Ops = insertOpSorted(snapshot.Ops, op)
	}

	// Merge: the room takes A's and C's operations and nothing linked to
	// B's refused one.
	if err := host.ImportPeerSnapshot(t.Context(), snapshot, nil, localID, nil); err != nil {
		t.Fatalf("merge: %v", err)
	}
	merged := *current
	for name, want := range map[*SOOperation]bool{a1: true, b1: false, b2: false, c1: true, d1: false} {
		if got := holdsOp(merged, name); got != want {
			t.Errorf("operation by %s at nonce %d: held %v, want %v", mustAuthor(t, name), opPosition(t, name).GetNonce(), got, want)
		}
	}

	// The merged state stays within the caps, and every held operation's
	// links are held.
	if err := merged.Validate(mockSharedObjectID); err != nil {
		t.Fatalf("merged state over the caps: %v", err)
	}
	if err := merged.ValidateStored(mockSharedObjectID); err != nil {
		t.Fatalf("merged state: %v", err)
	}
	set, err := merged.OperationSet(mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	if n, want := len(set.Order()), len(merged.GetOps()); n != want {
		t.Fatalf("receiver can order %d of its %d operations", n, want)
	}

	// Merging the same snapshot again changes nothing.
	if err := host.ImportPeerSnapshot(t.Context(), snapshot, nil, localID, nil); err != nil {
		t.Fatalf("second merge: %v", err)
	}
	if !(*current).EqualVT(merged) {
		t.Fatal("second merge of the same snapshot changed the state")
	}
}

// TestPeerSnapshotDropsChildrenOfTrimmedOperations checks that the sender's
// trim (SOState.PeerSnapshot) drops an operation that links to an operation
// trimmed from the snapshot budget, and keeps one that links to a kept
// operation.
func TestPeerSnapshotDropsChildrenOfTrimmedOperations(t *testing.T) {
	// Hold author A just within SnapshotOpsBytes and one more A operation
	// that no longer fits.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	state, _ := newTestSOState(t, peers)
	nonce, prev := fillAuthorPendingBytes(t, state, keys[0], 0, nil, SnapshotOpsBytes-8192)
	kept := mustOp(t, state, prev)
	over := buildSizedTestOp(t, state, keys[0], nonce+1, prev, 16<<10)
	if _, err := state.AddAcceptedOperation(mockSharedObjectID, over); err != nil {
		t.Fatal(err)
	}

	// B links one operation to A's last kept one and another to the one
	// over the budget.
	toKept := buildSizedLinkedTestOp(t, state, keys[1], 1, nil, []*SOOperationPosition{opPosition(t, kept)}, 1024)
	toOver := buildSizedLinkedTestOp(t, state, keys[1], 2, toKept.Hash(), []*SOOperationPosition{opPosition(t, over)}, 1024)
	for _, op := range []*SOOperation{toKept, toOver} {
		if _, err := state.AddAcceptedOperation(mockSharedObjectID, op); err != nil {
			t.Fatal(err)
		}
	}

	// The snapshot keeps A's prefix and B's first operation only.
	snap, err := state.PeerSnapshot()
	if err != nil {
		t.Fatal(err)
	}
	for op, want := range map[*SOOperation]bool{kept: true, over: false, toKept: true, toOver: false} {
		if got := holdsOp(snap, op); got != want {
			t.Errorf("operation by %s at nonce %d: advertised %v, want %v", mustAuthor(t, op), opPosition(t, op).GetNonce(), got, want)
		}
	}
	if n, want := len(snap.GetOps()), len(state.GetOps())-2; n != want {
		t.Fatalf("snapshot carries %d operations, want %d", n, want)
	}
}

// holdsOp reports whether state holds op.
func holdsOp(state *SOState, op *SOOperation) bool {
	for _, held := range state.GetOps() {
		if held.EqualVT(op) {
			return true
		}
	}
	return false
}

// mustOp returns state's operation with hash h.
func mustOp(t *testing.T, state *SOState, h []byte) *SOOperation {
	// Find the held operation by its hash, failing when none matches.
	t.Helper()
	for _, op := range state.GetOps() {
		if string(op.Hash()) == string(h) {
			return op
		}
	}
	t.Fatal("operation not held")
	return nil
}

// mustAuthor returns op's author peer ID.
func mustAuthor(t *testing.T, op *SOOperation) string {
	t.Helper()
	return opPosition(t, op).GetPeerId()
}
