package space_world

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	store_kvtx "github.com/s4wave/spacewave/db/store/kvtx"
	volume_controller "github.com/s4wave/spacewave/db/volume/controller"
	volume_kvtxinmem "github.com/s4wave/spacewave/db/volume/kvtxinmem"
)

// retainedGateStore is the bucket the backfill copy reads and moves its root
// on. It holds a read of a chosen block until the test releases it, and
// reports each move of the backfill root, so a test waits on the copy instead
// of polling.
type retainedGateStore struct {
	block.StoreOps
	block.LeasedRoots
	block.RootProofs
	// mtx guards gates.
	mtx sync.Mutex
	// gates holds the reads of a ref, by its string form, until its channel
	// closes.
	gates map[string]chan struct{}
	// entered receives the string form of a ref whose read reached its gate.
	entered chan string
	// moved receives each move of the backfill root.
	moved chan struct{}
}

// newRetainedGateStore wraps s, which holds roots and proofs.
func newRetainedGateStore(t *testing.T, s block.StoreOps) *retainedGateStore {
	// Take the roots and proofs the store holds.
	roots, ok := s.(block.LeasedRoots)
	proofs, pok := s.(block.RootProofs)
	if !ok || !pok {
		t.Fatal("the store holds no roots or proofs")
	}

	// Gate and report over the store.
	return &retainedGateStore{
		StoreOps:    s,
		LeasedRoots: roots,
		RootProofs:  proofs,
		gates:       make(map[string]chan struct{}),
		entered:     make(chan string, 16),
		moved:       make(chan struct{}, 64),
	}
}

// gate holds every read of ref from now on until the returned function runs.
func (s *retainedGateStore) gate(ref *block.BlockRef) (open func()) {
	// Register the gate.
	ch := make(chan struct{})
	s.mtx.Lock()
	s.gates[ref.MarshalString()] = ch
	s.mtx.Unlock()

	// Open it once.
	var once sync.Once
	return func() { once.Do(func() { close(ch) }) }
}

// wait holds the read of the refs at their gate, when one is set.
func (s *retainedGateStore) wait(ctx context.Context, refs ...*block.BlockRef) error {
	for _, ref := range refs {
		key := ref.MarshalString()
		s.mtx.Lock()
		ch := s.gates[key]
		s.mtx.Unlock()
		if ch == nil {
			continue
		}
		select {
		case s.entered <- key:
		default:
		}
		select {
		case <-ch:
		case <-ctx.Done():
			return context.Cause(ctx)
		}
	}
	return nil
}

// GetBlock reads a block, after its gate.
func (s *retainedGateStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	if err := s.wait(ctx, ref); err != nil {
		return nil, false, err
	}
	return s.StoreOps.GetBlock(ctx, ref)
}

// GetStoredBlock reads a block with its refs, after its gate.
func (s *retainedGateStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	if err := s.wait(ctx, ref); err != nil {
		return nil, err
	}
	return s.StoreOps.GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch reads a batch, after the gates of its refs.
func (s *retainedGateStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	if err := s.wait(ctx, refs...); err != nil {
		return err
	}
	return block.GetStoredBlockBatch(ctx, s.StoreOps, refs, fn)
}

// SetRoots moves roots and reports a move of the backfill root.
func (s *retainedGateStore) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	if err := s.StoreOps.SetRoots(ctx, entries, roots); err != nil {
		return err
	}
	for _, root := range roots {
		if root.Name == RootBackfill {
			select {
			case s.moved <- struct{}{}:
			default:
			}
		}
	}
	return nil
}

// retainedRig is an adapter whose installed head retains roots, with a
// backfill copying it over a Volume that frees every unheld block at once.
type retainedRig struct {
	t       *testing.T
	a       *Adapter
	b       *spaceBackfill
	store   *retainedGateStore
	collect func()
	// base is the installed World before any retained root.
	base *InnerState
	// head is the World root backfill copies.
	head *block.BlockRef
}

// newRetainedRig installs a head with no retained roots and starts a backfill
// that follows it, and returns once the first copy settled.
func newRetainedRig(t *testing.T) *retainedRig {
	// Build an adapter over a Volume that frees an unheld block at once, with
	// the gate store as its bucket.
	r := &retainedRig{t: t}
	a, collect := newVolumeAdapterOn(t, 1<<20, &volume_kvtxinmem.Config{
		VolumeConfig: &volume_controller.Config{GcIntervalDur: "1h"},
		StoreConfig:  &store_kvtx.Config{CollectorFrees: true, CollectorGraceDur: time.Nanosecond.String()},
	}, func(s block.StoreOps) block.StoreOps {
		r.store = newRetainedGateStore(t, s)
		return r.store
	})
	r.a, r.collect = a, collect
	a.retained = newRetainedHold()

	// Store the head World and install it with no retained root.
	r.head = r.put("head")
	r.base = &InnerState{HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{RootRef: r.head}}}
	if err := r.install(r.base); err != nil {
		t.Fatal(err)
	}

	// Start the backfill, following the installed head, and wait for its
	// first copy to move the backfill root.
	r.b = newSpaceBackfill(a)
	r.b.followHead = true
	r.b.choice.SetValue(true)
	r.b.routine.SetContext(t.Context(), false)
	r.b.routine.SetState(true)
	t.Cleanup(func() { r.b.routine.SetState(false) })
	r.waitMoved()
	r.expectBackfill("the initial copy", r.head)
	return r
}

// put stores a leaf block that nothing holds, and returns its ref.
func (r *retainedRig) put(name string, children ...*block.BlockRef) *block.BlockRef {
	r.t.Helper()
	data := []byte(name)
	for _, child := range children {
		data = append(data, child.MarshalString()...)
	}
	ref, err := block.BuildBlockRef(data, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	putUnheld(r.t, r.a.pages.StoreOps, &block.PutBatchEntry{Ref: ref, Data: data, Refs: children, RefsKnown: true})
	return ref
}

// retainedWorld stores a retained World of a root over one leaf, and returns
// the root and the leaf.
func (r *retainedRig) retainedWorld(name string) (root, leaf *block.BlockRef) {
	r.t.Helper()
	leaf = r.put(name + " leaf")
	return r.put(name+" root", leaf), leaf
}

// install installs state as the head through installHead.
func (r *retainedRig) install(state *InnerState) error {
	r.a.replay = &spaceReplay{a: r.a, stage: newReplayStage(r.a.pages), base: state}
	return r.a.installHead(r.t.Context())
}

// retain returns the World that keeps root under the name "retained" and
// leaves the main World as it is, as the SetRetainedRootOp applies it.
func (r *retainedRig) retain(root *block.BlockRef) *InnerState {
	r.t.Helper()
	next, reason := applySetRetainedRoot(&SetRetainedRootOp{Name: "retained", RootRef: root}, r.base)
	if next == nil {
		r.t.Fatalf("the retained-root operation was refused: %s", reason)
	}
	return next
}

// waitMoved waits for the backfill root to move.
func (r *retainedRig) waitMoved() {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	select {
	case <-r.store.moved:
	case <-ctx.Done():
		r.t.Fatal("the backfill root did not move")
	}
}

// waitEntered waits for a read to reach its gate, and returns its ref.
func (r *retainedRig) waitEntered() string {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 15*time.Second)
	defer cancel()
	select {
	case key := <-r.store.entered:
		return key
	case <-ctx.Done():
		r.t.Fatal("no copy read reached its gate")
		return ""
	}
}

// backfillRoots returns the roots the backfill root holds.
func (r *retainedRig) backfillRoots() []*block.BlockRef {
	r.t.Helper()
	ctx := r.t.Context()
	ref, err := r.a.pages.GetRoot(ctx, RootBackfill)
	if err != nil {
		r.t.Fatal(err)
	}
	data, found, err := r.a.pages.GetBlock(ctx, ref)
	if err != nil || !found {
		r.t.Fatalf("the backfill root's block is missing: %v, %v", found, err)
	}
	held := &HeldRoots{}
	if err := held.UnmarshalVT(data); err != nil {
		r.t.Fatal(err)
	}
	return held.GetRoots()
}

// expectBackfill checks that the backfill root holds exactly want.
func (r *retainedRig) expectBackfill(step string, want ...*block.BlockRef) {
	r.t.Helper()
	got := r.backfillRoots()
	if len(got) != len(want) {
		r.t.Fatalf("%s: the backfill root holds %d roots, want %d", step, len(got), len(want))
	}
	for i := range want {
		if !got[i].EqualsRef(want[i]) {
			r.t.Fatalf("%s: the backfill root's root %d is %s, want %s", step, i, got[i].MarshalString(), want[i].MarshalString())
		}
	}
}

// stored reports whether the Volume stores ref.
func (r *retainedRig) stored(ref *block.BlockRef) bool {
	r.t.Helper()
	found, err := r.a.pages.StoreOps.GetBlockExists(r.t.Context(), ref)
	if err != nil {
		r.t.Fatal(err)
	}
	return found
}

// TestBackfillWakesOnRetainedOnlyChange settles a backfill on a head with no
// retained root, then retains a root with the head's World unchanged, through
// the same install path a SetRetainedRootOp takes. The backfill wakes, copies
// the retained World, and holds it under the backfill root.
func TestBackfillWakesOnRetainedOnlyChange(t *testing.T) {
	// Settle a backfill on the head, then store a World to retain.
	r := newRetainedRig(t)
	root, leaf := r.retainedWorld("A")

	// Retain it and nothing else.
	if err := r.install(r.retain(root)); err != nil {
		t.Fatal(err)
	}

	// The copy wakes and moves the backfill root to hold the head and the
	// retained World.
	r.waitMoved()
	r.expectBackfill("after the retained-only change", r.head, root)

	// The retained World's blocks survive a collection, and the outcome is
	// complete.
	r.collect()
	if !r.stored(root) || !r.stored(leaf) {
		t.Fatal("the collection freed a block of the retained World the backfill copied")
	}
	if st := r.b.state.GetValue(); st.GetHoles() != 0 || !st.GetRoot().EqualsRef(r.head) {
		t.Fatalf("the backfill outcome is %v, want the head's World with no holes", st)
	}
}

// TestBackfillKeepsRetainedRootAcrossReplacement holds the copy of a retained
// World R1 mid-read and replaces R1 with R2 in the retained set. The
// replacement never waits on the held copy. R1, which the copy captured and
// no longer retained by the World, stays stored until the copy ends. Once the
// copy is released, backfill converges on R2 and R1 is free again.
func TestBackfillKeepsRetainedRootAcrossReplacement(t *testing.T) {
	// Settle a backfill, then store two Worlds to retain.
	r := newRetainedRig(t)
	root1, leaf1 := r.retainedWorld("R1")
	root2, leaf2 := r.retainedWorld("R2")

	// Hold the read of R1's leaf, then retain R1: the copy reads R1's root and
	// waits for its leaf.
	open := r.store.gate(leaf1)
	defer open()
	if err := r.install(r.retain(root1)); err != nil {
		t.Fatal(err)
	}
	if key := r.waitEntered(); key != leaf1.MarshalString() {
		t.Fatalf("the held read is of %s, want R1's leaf", key)
	}

	// Replace R1 with R2 while the copy is held: the install must return
	// with the copy still held.
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- r.install(r.retain(root2)) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("replacing the retained root waited on the held backfill copy")
	}

	// A collection while the copy is held frees nothing of R1, which the copy
	// still reads.
	r.collect()
	if !r.stored(root1) || !r.stored(leaf1) {
		t.Fatal("the collection freed the retained World R1 while its copy was reading it")
	}

	// Release the copy, and wait for the backfill root to hold R2.
	open()
	for {
		r.waitMoved()
		if got := r.backfillRoots(); len(got) == 2 && got[1].EqualsRef(root2) {
			break
		}
	}
	r.expectBackfill("after the replacement", r.head, root2)

	// Stop the backfill, which ends every pin it took, then collect: R2 stays
	// under the backfill root and R1, released by the replacement, is free.
	exited, _, _, _ := r.b.routine.SetState(false)
	select {
	case <-exited:
	case <-ctx.Done():
		t.Fatal("the backfill did not stop")
	}
	r.collect()
	if !r.stored(root2) || !r.stored(leaf2) {
		t.Fatal("the collection freed a block of R2 the backfill holds")
	}
	if r.stored(root1) || r.stored(leaf1) {
		t.Fatal("R1 stayed stored after the replacement and the end of its copy")
	}
}
