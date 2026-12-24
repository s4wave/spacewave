package world_block_tx_test

import (
	"context"
	"slices"
	"testing"

	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/testbed"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// TestDeleteObjectsReplay verifies that a recorded batch delete is the same
// TxDeleteObject batch a scalar recorder writes, and that a replica replaying
// its wire form reaches a byte-identical World.
func TestDeleteObjectsReplay(t *testing.T) {
	// Start a testbed with an empty root cursor.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()
	sender := tb.Volume.GetPeerID()

	// Seed and commit a base World with linked objects.
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"obj/a", "obj/b", "obj/c", "keep/x"} {
		obj, err := world_block.BuildMockObject(ctx, ws, key)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range [][3]string{
		{"obj/a", "ref", "obj/b"},
		{"obj/b", "ref", "obj/a"},
		{"obj/c", "ref", "obj/c"},
		{"keep/x", "ref", "obj/a"},
		{"keep/x", "ref", "keep/x"},
	} {
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(q[0], q[1], q[2], "")); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	base := ws.GetRootRef()

	// Record a batch delete with missing, duplicate and unsorted keys.
	keys := []string{"obj/c", "missing/1", "obj/a", "obj/c", "obj/b"}
	leader, rec := openDeleteObjectsRecorder(t, ctx, le, ocs, base)
	deleted, err := rec.DeleteObjects(ctx, keys)
	if err != nil {
		t.Fatal(err)
	}
	if want := []bool{true, false, true, false, true}; !slices.Equal(deleted, want) {
		t.Fatalf("deleted = %v, want %v", deleted, want)
	}
	batch := rec.GetTxBatch().Clone()
	leaderRoot, leaderWalk := commitDeleteObjectsWorld(t, ctx, leader)

	// Record the same deletes one at a time in ascending key order.
	_, scalarRec := openDeleteObjectsRecorder(t, ctx, le, ocs, base)
	for _, key := range world.DeletedObjectKeys(keys, deleted) {
		if _, err := scalarRec.DeleteObject(ctx, key); err != nil {
			t.Fatal(err)
		}
	}
	if !batch.EqualVT(scalarRec.GetTxBatch()) {
		t.Fatalf("batch delete recorded %v, scalar recorded %v", batch.GetTxs(), scalarRec.GetTxBatch().GetTxs())
	}
	if l := len(batch.GetTxs()); l != 3 {
		t.Fatalf("recorded %d txs, want 3", l)
	}

	// Round-trip the recorded batch through its wire encoding.
	wireTx, err := world_block_tx.NewTxBatch(batch)
	if err != nil {
		t.Fatal(err)
	}
	data, err := wireTx.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	replayTx := &world_block_tx.Tx{}
	if err := replayTx.UnmarshalVT(data); err != nil {
		t.Fatal(err)
	}

	// Replay the decoded batch on a replica opened at the base root.
	ocs.SetRootRef(base)
	replica, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	located, err := replayTx.LocateTx()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := located.ExecuteTx(ctx, sender, world_mock.LookupMockOp, replica); err != nil {
		t.Fatal(err)
	}
	replicaRoot, replicaWalk := commitDeleteObjectsWorld(t, ctx, replica)

	// Require the replica to match the leader's World exactly.
	if !slices.Equal(leaderWalk.objects, []string{"keep/x"}) {
		t.Fatalf("leader objects = %v", leaderWalk.objects)
	}
	if !slices.Equal(leaderWalk.quads, []string{`<keep/x> "ref" <keep/x>`}) {
		t.Fatalf("leader quads = %v", leaderWalk.quads)
	}
	if !slices.Equal(leaderWalk.objects, replicaWalk.objects) || !slices.Equal(leaderWalk.quads, replicaWalk.quads) || leaderWalk.seqno != replicaWalk.seqno {
		t.Fatalf("replica walk %+v differs from leader walk %+v", replicaWalk, leaderWalk)
	}
	if !leaderRoot.EqualVT(replicaRoot) {
		t.Fatalf("replica root %s differs from leader root %s", replicaRoot.MarshalString(), leaderRoot.MarshalString())
	}
}

// TestDeleteGraphObjectReplay verifies that a replica replaying a recorded
// DeleteGraphObject reaches a byte-identical World.
func TestDeleteGraphObjectReplay(t *testing.T) {
	// Start a testbed with an empty root cursor.
	ctx := context.Background()
	le := logrus.NewEntry(logrus.New())
	tb, err := testbed.NewTestbed(ctx, le)
	if err != nil {
		t.Fatal(err)
	}
	ocs, err := tb.BuildEmptyCursor(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer ocs.Release()

	// Commit a base World where obj/a has outgoing, incoming and self quads.
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"obj/a", "obj/b"} {
		obj, err := world_block.BuildMockObject(ctx, ws, key)
		world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, q := range [][3]string{
		{"obj/a", "ref", "obj/b"},
		{"obj/b", "ref", "obj/a"},
		{"obj/a", "ref", "obj/a"},
		{"obj/b", "ref", "obj/b"},
	} {
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(q[0], q[1], q[2], "")); err != nil {
			t.Fatal(err)
		}
	}
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	base := ws.GetRootRef()

	// Delete the quads of obj/a through the recorder: three distinct quads.
	leader, rec := openDeleteObjectsRecorder(t, ctx, le, ocs, base)
	if err := rec.DeleteGraphObject(ctx, "obj/a"); err != nil {
		t.Fatal(err)
	}
	batch := rec.GetTxBatch().Clone()
	if l := len(batch.GetTxs()); l != 3 {
		t.Fatalf("recorded %d txs, want 3", l)
	}
	leaderRoot, leaderWalk := commitDeleteObjectsWorld(t, ctx, leader)
	if want := []string{`<obj/b> "ref" <obj/b>`}; !slices.Equal(leaderWalk.quads, want) {
		t.Fatalf("leader quads = %v, want %v", leaderWalk.quads, want)
	}

	// Replay the batch on a replica opened at the base root.
	replayTx, err := world_block_tx.NewTxBatch(batch)
	if err != nil {
		t.Fatal(err)
	}
	located, err := replayTx.LocateTx()
	if err != nil {
		t.Fatal(err)
	}
	ocs.SetRootRef(base)
	replica, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := located.ExecuteTx(ctx, tb.Volume.GetPeerID(), world_mock.LookupMockOp, replica); err != nil {
		t.Fatal(err)
	}
	replicaRoot, replicaWalk := commitDeleteObjectsWorld(t, ctx, replica)
	if !leaderRoot.EqualVT(replicaRoot) {
		t.Fatalf("replica root %s differs from leader root %s: leader %+v, replica %+v", replicaRoot.MarshalString(), leaderRoot.MarshalString(), leaderWalk, replicaWalk)
	}
}

// deleteObjectsReplayWalk is the object, quad and seqno view of a World.
type deleteObjectsReplayWalk struct {
	// objects are the object keys in key order.
	objects []string
	// quads are the graph quads in sorted string form.
	quads []string
	// seqno is the World sequence number.
	seqno uint64
}

// openDeleteObjectsRecorder opens a World at base wrapped in a tx recorder.
func openDeleteObjectsRecorder(
	t *testing.T,
	ctx context.Context,
	le *logrus.Entry,
	ocs *bucket_lookup.Cursor,
	base *block.BlockRef,
) (*world_block.WorldState, *world_block_tx.WorldState) {
	// Open the World at the base root.
	t.Helper()
	ocs.SetRootRef(base)
	ws, err := world_block.BuildMockWorldState(ctx, le, true, ocs, false)
	if err != nil {
		t.Fatal(err)
	}

	// Wrap the World so every write is recorded.
	rec, err := world_block_tx.NewWorldState(ctx, ws, true)
	if err != nil {
		t.Fatal(err)
	}
	return ws, rec
}

// commitDeleteObjectsWorld commits ws and returns its root and walk.
func commitDeleteObjectsWorld(t *testing.T, ctx context.Context, ws *world_block.WorldState) (*block.BlockRef, *deleteObjectsReplayWalk) {
	// Commit the World to its root.
	t.Helper()
	if err := ws.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	walk := &deleteObjectsReplayWalk{}

	// List the object keys in order.
	iter := ws.IterateObjects(ctx, "", false)
	for iter.Next() {
		walk.objects = append(walk.objects, iter.Key())
	}
	err := iter.Err()
	iter.Close()
	if err != nil {
		t.Fatal(err)
	}

	// List every quad in a stable order.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "", "", ""), 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range quads {
		walk.quads = append(walk.quads, q.GetSubject()+" "+q.GetPredicate()+" "+q.GetObj())
	}
	slices.Sort(walk.quads)

	// Read the World sequence number.
	walk.seqno, err = ws.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return ws.GetRootRef(), walk
}
