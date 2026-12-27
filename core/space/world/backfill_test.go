package space_world

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/block"
	volume_kvtxinmem "github.com/s4wave/spacewave/db/volume/kvtxinmem"
	"github.com/s4wave/spacewave/db/world"
)

// TestBackfillYieldsToWrites runs the backfill copy over a World with a block
// no store holds, as a replica successor follows the head. Every store write
// of the copy is background work, so a waiting World write goes first, except
// the move of the backfill root, which holds the root mutex World writes wait
// on. A copy that left holes pauses the next one: a new head waits out the
// pause, an unchanged World is copied again once it ends, and a recheck runs
// at once.
func TestBackfillYieldsToWrites(t *testing.T) {
	// Build an adapter whose writes are logged with their class.
	ctx := t.Context()
	log := &classLog{staged: make(chan time.Time, 8)}
	a, _ := newVolumeAdapterOn(t, 1<<20, &volume_kvtxinmem.Config{}, func(s block.StoreOps) block.StoreOps {
		return newClassStore(t, s, log)
	})

	// keepHoled keeps a World page whose child no store holds.
	keepHoled := func(name string) *block.BlockRef {
		t.Helper()
		lost, err := block.BuildBlockRef([]byte(name+" lost"), nil)
		if err != nil {
			t.Fatal(err)
		}
		data := []byte(name + lost.MarshalString())
		ref, err := block.BuildBlockRef(data, nil)
		if err != nil {
			t.Fatal(err)
		}
		e := &block.PutBatchEntry{Ref: ref, Data: data, Refs: []*block.BlockRef{lost}, RefsKnown: true}
		if _, err := a.pages.PutBlockBatch(ctx, []*block.PutBatchEntry{e}); err != nil {
			t.Fatal(err)
		}
		return ref
	}

	// setHead installs root as the head at seqno.
	setHead := func(root *block.BlockRef, seqno uint64) {
		a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
			a.head = world.Head{Root: root, Seqno: seqno, Durable: true}
			broadcast()
		})
	}

	// started waits for a copy to start, and returns when it did.
	started := func() time.Time {
		t.Helper()
		select {
		case at := <-log.staged:
			return at
		case <-time.After(10 * time.Second):
			t.Fatal("no copy started")
			return time.Time{}
		}
	}

	// Copy the head while following it.
	b := newSpaceBackfill(a)
	setHead(keepHoled("head 1"), 1)
	log.take()
	b.followHead = true
	b.choice.SetValue(true)
	b.routine.SetContext(ctx, false)
	b.routine.SetState(true)
	defer b.routine.SetState(false)

	// Wait for the first copy to end.
	firstAt := started()
	if _, err := b.state.WaitValueWithValidator(ctx, func(st *BackfillState) (bool, error) { return st != nil, nil }, nil); err != nil {
		t.Fatal(err)
	}

	// Only the root move ran in the foreground.
	var moved bool
	for _, w := range log.take() {
		switch {
		case w.op == "SetRoots" && w.root == RootBackfill:
			moved = true
			if w.background {
				t.Error("the backfill root moved as background work, behind every queued write")
			}
		case !w.background:
			t.Errorf("the copy wrote %s in the foreground, ahead of waiting World writes", w.op)
		}
	}
	if !moved {
		t.Fatal("the copy did not move the backfill root")
	}
	if st := b.state.GetValue(); st.GetHoles() != 1 || st.GetSeqno() != 1 {
		t.Fatalf("the copy reported %d holes at seqno %d, want 1 at 1", st.GetHoles(), st.GetSeqno())
	}

	// The unchanged World is copied again once the pause ends. The pause begins
	// after the first copy, so the two starts are at least the pause apart.
	if waited := started().Sub(firstAt); waited < backfillPaceMin {
		t.Fatalf("the copy retried the holes after %v, inside the %v pause", waited, backfillPaceMin)
	}

	// A new head waits out the pause, and a recheck does not.
	setHead(keepHoled("head 2"), 2)
	select {
	case <-log.staged:
		t.Fatal("a new head was copied inside the pause")
	case <-time.After(backfillPaceMin / 4):
	}
	recheckAt := time.Now()
	if err := b.RecheckBackfill(ctx); err != nil {
		t.Fatal(err)
	}
	if waited := started().Sub(recheckAt); waited >= backfillPaceMin {
		t.Fatalf("the recheck waited %v for the pause", waited)
	}
	st, err := b.state.WaitValueWithValidator(ctx, func(st *BackfillState) (bool, error) { return st != nil, nil }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if st.GetSeqno() != 2 {
		t.Fatalf("the recheck copied seqno %d, want 2", st.GetSeqno())
	}
}

// classWrite is a write through a classStore.
type classWrite struct {
	// op names the store method.
	op string
	// root is the first root a SetRoots moved.
	root string
	// background is set when the write was background work.
	background bool
}

// classLog collects the writes of classStores.
type classLog struct {
	mtx    sync.Mutex
	writes []classWrite
	// staged, when set, receives the time each stage opened.
	staged chan time.Time
}

// add logs a write.
func (l *classLog) add(ctx context.Context, op, root string) {
	l.mtx.Lock()
	defer l.mtx.Unlock()
	l.writes = append(l.writes, classWrite{op: op, root: root, background: block.IsBackground(ctx)})
	if op == "OpenStage" && l.staged != nil {
		l.staged <- time.Now()
	}
}

// take returns the logged writes and drops them.
func (l *classLog) take() []classWrite {
	l.mtx.Lock()
	defer l.mtx.Unlock()
	writes := l.writes
	l.writes = nil
	return writes
}

// classStore logs whether each write through it, or through a stage opened on
// it, is background work.
type classStore struct {
	block.StoreOps
	block.LeasedRoots
	block.RootProofs
	t   *testing.T
	log *classLog
}

// newClassStore wraps s, which holds roots and proofs.
func newClassStore(t *testing.T, s block.StoreOps, log *classLog) *classStore {
	roots, ok := s.(block.LeasedRoots)
	proofs, pok := s.(block.RootProofs)
	if !ok || !pok {
		t.Fatal("the store holds no roots or proofs")
	}
	return &classStore{StoreOps: s, LeasedRoots: roots, RootProofs: proofs, t: t, log: log}
}

// PutBlock logs and writes a block.
func (s *classStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	s.log.add(ctx, "PutBlock", "")
	return s.StoreOps.PutBlock(ctx, data, opts)
}

// PutBlockBatch logs and writes a batch.
func (s *classStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	s.log.add(ctx, "PutBlockBatch", "")
	return s.StoreOps.PutBlockBatch(ctx, entries)
}

// SetRoots logs and moves roots.
func (s *classStore) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	var root string
	if len(roots) != 0 {
		root = roots[0].Name
	}
	s.log.add(ctx, "SetRoots", root)
	return s.StoreOps.SetRoots(ctx, entries, roots)
}

// OpenStage logs, opens a stage and wraps it.
func (s *classStore) OpenStage(ctx context.Context) (block.StoreOps, func(), error) {
	s.log.add(ctx, "OpenStage", "")
	staged, release, err := s.LeasedRoots.OpenStage(ctx)
	if err != nil {
		return nil, nil, err
	}
	return newClassStore(s.t, staged, s.log), release, nil
}

// ReleaseRoots logs and releases a stage's roots.
func (s *classStore) ReleaseRoots(ctx context.Context, refs []*block.BlockRef) error {
	s.log.add(ctx, "ReleaseRoots", "")
	return s.LeasedRoots.ReleaseRoots(ctx, refs)
}

// MarkRootsComplete logs and records proofs.
func (s *classStore) MarkRootsComplete(ctx context.Context, roots []*block.BlockRef) error {
	s.log.add(ctx, "MarkRootsComplete", "")
	return s.RootProofs.MarkRootsComplete(ctx, roots)
}

// HoldCompleteRoots logs and holds proved roots.
func (s *classStore) HoldCompleteRoots(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	s.log.add(ctx, "HoldCompleteRoots", "")
	return s.RootProofs.HoldCompleteRoots(ctx, refs)
}
