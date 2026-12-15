package space_world_test

import (
	"bytes"
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
	"github.com/sirupsen/logrus"
)

// rootSetOp encodes a device's answer to fence with its catalog sequence and
// roots.
func rootSetOp(t *testing.T, fence []byte, seq uint64, roots ...*block.BlockRef) []byte {
	t.Helper()
	op, err := (&space_world.WorldOp{Body: &space_world.WorldOp_RootSet{RootSet: &space_world.RootSetOp{Fence: fence, Roots: roots, CatalogSequence: seq}}}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	return op
}

// testRef returns the reference of a block with data. The fence only collects
// the reference.
func testRef(t *testing.T, data string) *block.BlockRef {
	t.Helper()
	ref, err := block.BuildBlockRef([]byte(data), nil)
	if err != nil {
		t.Fatal(err)
	}
	return ref
}

// waitFence waits for a fence other than skip in so's order and returns its
// hash.
func waitFence(ctx context.Context, t *testing.T, so sobject.SharedObject, skip []byte) []byte {
	t.Helper()
	ctr, rel, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	var fence []byte
	_, err = ctr.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return false, err
		}
		for _, h := range set.Order() {
			data, err := snap.DecodeOperation(ctx, set.Get(h))
			if err != nil || len(data) == 0 || bytes.Equal(h, skip) {
				continue
			}
			op := &space_world.WorldOp{}
			if op.UnmarshalVT(data) == nil && op.GetFence() != nil {
				fence = h
				return true, nil
			}
		}
		return false, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return fence
}

// TestAdapterStorageFence checks the storage fence against the ways the fence
// could let a pass delete a live block. The fence waits for every writer,
// including writers the trimming roster dropped. An answer to an earlier fence
// does not count. A device that joins after the fence does not hold the pass.
// A writer that never answers fails the pass, so the pass returns no roots.
// An answer without a catalog sequence holds the pass's sequence at zero.
func TestAdapterStorageFence(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()
	busEngine := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	if err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "fenced", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var adapter *space_world.Adapter
	if err := world.AccessEngine(ctx, busEngine, func(_ context.Context, eng world.Engine) error {
		adapter = eng.(*space_world.Engine).GetAdapter()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	so := f.space(t)
	d1, d2 := addDevice(t, so), addDevice(t, so)

	// Run a pass's fence.
	type result struct {
		live []*block.BlockRef
		seq  uint64
		err  error
	}
	done := make(chan result, 1)
	go func() {
		live, seq, err := adapter.ReclaimFence(ctx)
		done <- result{live, seq, err}
	}()
	fence := waitFence(ctx, t, so, nil)
	pending := func(what string) {
		t.Helper()
		select {
		case r := <-done:
			t.Fatalf("fence returned %v, %v %s", r.live, r.err, what)
		case <-time.After(200 * time.Millisecond):
		}
	}

	// One writer's answer, a stale answer from the other, and a device that
	// joined after the fence leave it waiting.
	r1, r2 := testRef(t, "device one root"), testRef(t, "device two root")
	d1.write(t, so, rootSetOp(t, fence, 7, r1), false, false)
	pending("with one writer unanswered")
	d2.write(t, so, rootSetOp(t, testRef(t, "an earlier fence").GetHash().GetHash(), 5, r2), false, false)
	pending("with a stale answer")
	addDevice(t, so)

	// The other writer's answer completes the fence with every writer's
	// roots and this device's own roots. This device's store keeps no pack
	// catalog, so its answer has no sequence and the pass's is zero.
	d2.write(t, so, rootSetOp(t, fence, 5, r2), false, false)
	r := <-done
	if r.err != nil {
		t.Fatal(r.err)
	}
	if r.seq != 0 {
		t.Fatalf("catalog sequence %d with an unknown answer, want 0", r.seq)
	}
	base, err := so.GetBlockStore().GetRoot(ctx, space_world.RootReplayBase)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []*block.BlockRef{r1, r2, base} {
		if !want.GetEmpty() && !slices.ContainsFunc(r.live, want.EqualsRef) {
			t.Fatalf("live roots %v lack %s", r.live, want.MarshalString())
		}
	}

	// A writer that never answers fails the next pass.
	short, cancelShort := context.WithTimeout(ctx, 2*time.Second)
	defer cancelShort()
	go func() {
		live, seq, err := adapter.ReclaimFence(short)
		done <- result{live, seq, err}
	}()
	next := waitFence(ctx, t, so, fence)
	d1.write(t, so, rootSetOp(t, next, 7, r1), false, false)
	if r := <-done; r.err == nil || r.live != nil {
		t.Fatalf("pass with an unanswered writer returned %v, %v; want an error and no roots", r.live, r.err)
	}
}

// probedStore is a Space's block store whose upload dedup probes reached
// seq, and whose stages and pins hold nothing outside its named roots, as a
// store with a pack catalog reports.
type probedStore struct {
	bstore.BlockStore
	// seq is the catalog sequence the probes reached.
	seq uint64
}

// ProbeSequence returns the sequence the probes reached.
func (s probedStore) ProbeSequence() uint64 {
	return s.seq
}

// ListLeasedRoots lists none: the store's stages and pins hold nothing
// outside its named roots.
func (probedStore) ListLeasedRoots(context.Context, func(*block.BlockRef) error) error {
	return nil
}

// TestAdapterFenceFrontierBudget checks the fence answer when the kept pages
// reference more blocks than the stored frontier's walk budget, 1<<17 child
// refs, lets one listing read. The listing cannot name every block the kept
// pages reach, so the answer carries catalog sequence zero and the reclaim
// pass retires no pack, while a listing within the budget carries the
// store's sequence.
func TestAdapterFenceFrontierBudget(t *testing.T) {
	// Start a Space World.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	defer engRef.Release()

	// Write an object, so the pages hold a tree.
	busEngine := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	if err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "fenced", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Find the Adapter, and a store whose probes reached sequence 9.
	var adapter *space_world.Adapter
	if err := world.AccessEngine(ctx, busEngine, func(_ context.Context, eng world.Engine) error {
		adapter = eng.(*space_world.Engine).GetAdapter()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	store := probedStore{BlockStore: f.space(t).GetBlockStore(), seq: 9}

	// Within the budget the answer carries the store's sequence.
	if _, seq, err := adapter.FenceAnswer(ctx, store); err != nil || seq != 9 {
		t.Fatalf("answer within the walk budget carries sequence %d err %v, want 9", seq, err)
	}

	// Keep a pinned page referencing one ref past the budget.
	pages := adapter.KeptPages()
	broad := &block.PutBatchEntry{Data: []byte("fence frontier past the walk budget"), RefsKnown: true}
	ref, err := block.BuildBlockRef(broad.Data, nil)
	if err != nil {
		t.Fatal(err)
	}
	broad.Ref, broad.Refs = ref, slices.Repeat([]*block.BlockRef{testRef(t, "frontier child")}, 1<<17+1)
	if _, err := pages.PutBlockBatch(ctx, []*block.PutBatchEntry{broad}); err != nil {
		t.Fatal(err)
	}
	release, err := pages.PinRoot(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	// Past the budget the answer carries sequence zero.
	if _, seq, err := adapter.FenceAnswer(ctx, store); err != nil || seq != 0 {
		t.Fatalf("answer past the walk budget carries sequence %d err %v, want 0", seq, err)
	}
}

// waitOps waits until so's order holds at least n operations and returns
// that snapshot.
func waitOps(ctx context.Context, t *testing.T, so sobject.SharedObject, n int) sobject.SharedObjectStateSnapshot {
	t.Helper()
	ctr, rel, err := so.AccessSharedObjectState(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer rel()
	snap, err := ctr.WaitValueWithValidator(ctx, func(snap sobject.SharedObjectStateSnapshot) (bool, error) {
		if snap == nil {
			return false, nil
		}
		set, err := snap.GetOperationSet(ctx)
		if err != nil {
			return false, err
		}
		return len(set.Order()) >= n, nil
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return snap
}

// opCount returns the number of operations in so's order now.
func opCount(ctx context.Context, t *testing.T, so sobject.SharedObject) int {
	t.Helper()
	snap, err := so.GetSharedObjectState(ctx)
	if err != nil {
		t.Fatal(err)
	}
	set, err := snap.GetOperationSet(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return len(set.Order())
}

// TestReplayWorldIgnoresFence checks that replay encodes a Space's World to
// the same bytes every time, and after a fence and its answer, which change
// nothing in the World. A transfer identifies the World it moved by the hash of
// those bytes, so a replay that differed would move the Space again, and a
// fence that changed them would keep a moved source from being deleted.
func TestReplayWorldIgnoresFence(t *testing.T) {
	// Write a World object, then retire the engine so nothing else writes.
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	f := newAdapterFixture(t)
	_, engRef := f.start(t)
	busEngine := world.NewBusEngine(ctx, f.tb.Bus, f.engineID)
	if err := world.ExecTransaction(ctx, busEngine, true, func(ctx context.Context, ws world.WorldState) error {
		obj, err := ws.CreateObject(ctx, "replayed", nil)
		world.ReleaseObjectState(obj)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var served *space_world.Engine
	if err := world.AccessEngine(ctx, busEngine, func(_ context.Context, eng world.Engine) error {
		served = eng.(*space_world.Engine)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	engRef.Release()
	if _, err := served.WaitSeqno(ctx, math.MaxUint64); !world.IsSuperseded(err) {
		t.Fatalf("waiting for the released engine to retire: %v", err)
	}
	so := f.space(t)
	replay := func(snap sobject.SharedObjectStateSnapshot) []byte {
		t.Helper()
		state, release, err := space_world.ReplayWorld(ctx, logrus.NewEntry(logrus.StandardLogger()), f.tb.Bus, f.tb.StepFactorySet, so, f.engineID, space_world.OpTypes{Lookup: world_mock.LookupMockOp}, snap)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		data, err := state.MarshalVT()
		if err != nil {
			t.Fatal(err)
		}
		if state.GetHeadRef().GetRootRef().GetEmpty() {
			t.Fatal("replayed World has no root")
		}
		return data
	}

	// Two replays of the same order encode the same World.
	n := opCount(ctx, t, so)
	first := replay(waitOps(ctx, t, so, n))
	if again := replay(waitOps(ctx, t, so, n)); !bytes.Equal(first, again) {
		t.Fatal("two replays of one order encode different Worlds")
	}

	// A fence and a device's answer leave the encoded World unchanged.
	d := addDevice(t, so)
	fenceOp, err := (&space_world.WorldOp{Body: &space_world.WorldOp_Fence{Fence: &space_world.FenceOp{Pass: "replay"}}}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	d.write(t, so, fenceOp, false, false)
	fence := waitFence(ctx, t, so, nil)
	d.write(t, so, rootSetOp(t, fence, 0, testRef(t, "device root")), false, false)
	if after := replay(waitOps(ctx, t, so, n+2)); !bytes.Equal(first, after) {
		t.Fatal("a fence and its answer changed the encoded World")
	}
}
