package sobject

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// TestOfflineWriterKeepsEveryWrite checks PendingByteCap.tla NoLostWrite and
// AllPublished on the peer path. A device whose sequencer peer is away
// writes 4000 operations of 2 KiB, about 8 MiB and twice MaxPeerPendingBytes,
// and keeps every one. Once online, the sequencer takes a capped prefix of
// them per merge, orders it, and the device checkpoints the ordered prefix,
// which frees room for the next, until the checkpoint covers every write.
func TestOfflineWriterKeepsEveryWrite(t *testing.T) {
	// Host the writer and its sequencer on separate devices.
	peers := createMockPeers(t, 2)
	keys := mustPrivKeys(t, peers)
	writerID, seqID := peers[0].GetPeerID(), peers[1].GetPeerID()
	state, _ := newTestSOState(t, peers)
	state.Config.Sequencer = &SOSequencer{PeerId: seqID.String()}
	dev := newGroupHost(t.Context(), state.Clone())
	seq := newGroupHost(t.Context(), state.Clone())
	le := logrus.New().WithField("test", t.Name())
	so := &testDriverSharedObject{peerID: writerID}
	driver := NewBodyDriver(le, so, &testBody{hashed: true}, nil, NewBodyCheckpointer(dev.host, keys[0], testStepFactorySet(), 0))

	// Write offline. The device keeps every write though nothing orders one.
	const writes, size = 4000, 2048
	for i := range writes {
		data := bytes.Repeat([]byte{byte(i)}, size)
		if _, _, err := dev.host.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], data); err != nil {
			t.Fatalf("offline write %d of %d: %v", i+1, writes, err)
		}
	}
	if n := len(dev.ctr.GetValue().GetOps()); n != writes {
		t.Fatalf("offline device holds %d operations, want %d", n, writes)
	}

	// Go online: exchange snapshots and checkpoint until the device's
	// checkpoint covers its last write.
	for round := 0; !coversNonce(t, dev.ctr.GetValue(), writerID, writes); round++ {
		if round == 16 {
			t.Fatalf("writes not published after %d rounds: device holds %d operations", round, len(dev.ctr.GetValue().GetOps()))
		}

		// The sequencer merges a capped prefix, which stays within the cap,
		// and orders it.
		if err := seq.host.ImportPeerSnapshot(t.Context(), dev.ctr.GetValue(), nil, seqID, nil); err != nil {
			t.Fatalf("round %d: sequencer merge: %v", round, err)
		}
		if held := authorPendingBytes(t, seq.ctr.GetValue(), writerID); held > MaxPeerPendingBytes {
			t.Fatalf("round %d: sequencer holds %d pending bytes of the writer, over %d", round, held, MaxPeerPendingBytes)
		}
		if err := seq.host.SequenceOperations(t.Context(), keys[1]); err != nil {
			t.Fatalf("round %d: sequence: %v", round, err)
		}

		// The device learns the order and checkpoints the ordered prefix.
		if err := dev.host.ImportPeerSnapshot(t.Context(), seq.ctr.GetValue(), nil, writerID, nil); err != nil {
			t.Fatalf("round %d: device merge: %v", round, err)
		}
		height := mustHeight(t, dev.ctr.GetValue())
		if err := driver.Step(t.Context(), testHandle(t, dev.ctr.GetValue(), keys[0])); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		_, err := dev.waitState(ctx, func(state *SOState) bool { return mustHeight(t, state) > height })
		cancel()
		if err != nil {
			t.Fatalf("round %d: no checkpoint over the ordered prefix: %v", round, err)
		}
	}

	// The sequencer adopts the last checkpoint and holds nothing pending.
	if err := seq.host.ImportPeerSnapshot(t.Context(), dev.ctr.GetValue(), nil, seqID, nil); err != nil {
		t.Fatal(err)
	}
	if !coversNonce(t, seq.ctr.GetValue(), writerID, writes) || len(seq.ctr.GetValue().GetOps()) != 0 {
		t.Fatalf("sequencer holds %d operations after the last checkpoint", len(seq.ctr.GetValue().GetOps()))
	}
}

// TestOnlineLargeWriteBurst checks that an online owner taking 40 writes of
// 192 KiB, faster than CheckpointDeadline, keeps every write and checkpoints
// often enough that its pending operations never exceed MaxPeerPendingBytes,
// so no peer or Cloud refuses them (1859ff0e64, CheckpointBytes).
func TestOnlineLargeWriteBurst(t *testing.T) {
	// Host a Space whose owner checkpoints with the provider's deadline.
	peers := createMockPeers(t, 1)
	keys := mustPrivKeys(t, peers)
	ownerID := peers[0].GetPeerID()
	state, _ := newTestSOState(t, peers)
	g := newGroupHost(t.Context(), state)
	le := logrus.New().WithField("test", t.Name())
	so := &testDriverSharedObject{peerID: ownerID}
	driver := NewBodyDriver(le, so, &testBody{hashed: true}, nil, NewBodyCheckpointer(g.host, keys[0], testStepFactorySet(), CheckpointDeadline))

	// Write the burst, stepping the driver after each write.
	const writes, size = 40, 192 << 10
	for i := range writes {
		data := bytes.Repeat([]byte{byte(i)}, size)
		if _, _, err := g.host.AddLocalOperation(t.Context(), le, testStepFactorySet(), keys[0], data); err != nil {
			t.Fatalf("burst write %d of %d: %v", i+1, writes, err)
		}
		if held := authorPendingBytes(t, g.ctr.GetValue(), ownerID); held > MaxPeerPendingBytes {
			t.Fatalf("after write %d the owner holds %d pending bytes, over %d", i+1, held, MaxPeerPendingBytes)
		}
		if err := driver.Step(t.Context(), testHandle(t, g.ctr.GetValue(), keys[0])); err != nil {
			t.Fatal(err)
		}
	}

	// Every write is held or covered by a checkpoint.
	state = g.ctr.GetValue()
	set, err := state.OperationSet(mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	for nonce := uint64(1); nonce <= writes; nonce++ {
		if !coversNonce(t, state, ownerID, nonce) && !holdsNonce(set, ownerID, nonce) {
			t.Fatalf("burst write %d is lost", nonce)
		}
	}
	if mustHeight(t, state) == 0 {
		t.Fatal("the burst signed no checkpoint")
	}
}

// TestImportPeerSnapshotTakesCappedPrefix checks the remote side of the byte
// caps: a peer snapshot whose author exceeds MaxPeerPendingBytes merges the
// author's operations up to the cap, in nonce order, refuses the rest without
// failing the merge, and the receiver's own writes above MaxPendingBytes do
// not refuse another author's operation.
func TestImportPeerSnapshotTakesCappedPrefix(t *testing.T) {
	// Build a snapshot holding author 1 at its cap and three more operations.
	peers := createMockPeers(t, 3)
	keys := mustPrivKeys(t, peers)
	localID, authorID := peers[0].GetPeerID(), peers[1].GetPeerID()
	state, _ := newTestSOState(t, peers)
	host, current := newTestSOHost(t.Context(), state.Clone())
	snapshot := state.Clone()
	nonce, prev := fillAuthorPendingBytes(t, snapshot, keys[1], 0, nil, MaxPeerPendingBytes)
	capped := len(snapshot.GetOps())
	for range 3 {
		nonce++
		op := buildSizedTestOp(t, snapshot, keys[1], nonce, prev, 1024)
		snapshot.Ops = insertOpSorted(snapshot.Ops, op)
		prev = op.Hash()
	}

	// The merge takes the capped prefix and refuses the rest.
	if err := host.ImportPeerSnapshot(t.Context(), snapshot, nil, localID, nil); err != nil {
		t.Fatalf("merge over the author cap: %v", err)
	}
	if n := len((*current).GetOps()); n != capped {
		t.Fatalf("merge holds %d operations, want the %d within the cap", n, capped)
	}
	if held := authorPendingBytes(t, *current, authorID); held != MaxPeerPendingBytes {
		t.Fatalf("merge holds %d pending bytes of the author, want %d", held, MaxPeerPendingBytes)
	}
	set, err := (*current).OperationSet(mockSharedObjectID)
	if err != nil {
		t.Fatal(err)
	}
	for n := uint64(1); n <= nonce-3; n++ {
		if !holdsNonce(set, authorID, n) {
			t.Fatalf("merge skipped nonce %d inside the cap", n)
		}
	}

	// The receiver's own writes over MaxPendingBytes leave room for others.
	own := (*current).Clone()
	ownNonce, ownPrev := uint64(0), []byte(nil)
	for authorPendingBytes(t, own, localID) <= MaxPendingBytes {
		ownNonce++
		op := buildSizedTestOp(t, own, keys[0], ownNonce, ownPrev, 512<<10)
		own.Ops = insertOpSorted(own.Ops, op)
		ownPrev = op.Hash()
	}
	host, current = newTestSOHost(t.Context(), own)
	other := own.Clone()
	other.Ops = insertOpSorted(other.Ops, buildSizedTestOp(t, other, keys[2], 1, nil, 1024))
	if err := host.ImportPeerSnapshot(t.Context(), other, nil, localID, nil); err != nil {
		t.Fatalf("merge beside the receiver's own writes: %v", err)
	}
	if n, want := len((*current).GetOps()), len(own.GetOps())+1; n != want {
		t.Fatalf("merge beside the receiver's own writes holds %d operations, want %d", n, want)
	}
}

// coversNonce reports whether state's checkpoint covers author's operation
// at nonce.
func coversNonce(t *testing.T, state *SOState, author peer.ID, nonce uint64) bool {
	t.Helper()
	inner, err := state.GetCheckpointInner()
	if err != nil {
		t.Fatal(err)
	}
	return NewSOOperationSet(mockSharedObjectID, inner).Covers(author.String(), nonce)
}

// holdsNonce reports whether set holds author's operation at nonce.
func holdsNonce(set *SOOperationSet, author peer.ID, nonce uint64) bool {
	for _, op := range set.ops {
		if op.GetPeerId() == author.String() && op.GetNonce() == nonce {
			return true
		}
	}
	return false
}

// authorPendingBytes sums the encoded sizes of author's operations in state.
func authorPendingBytes(t *testing.T, state *SOState, author peer.ID) int {
	t.Helper()
	var total int
	for _, op := range state.GetOps() {
		id, err := operationPeerID(op)
		if err != nil {
			t.Fatal(err)
		}
		if string(id) == author.String() {
			total += op.SizeVT()
		}
	}
	return total
}
