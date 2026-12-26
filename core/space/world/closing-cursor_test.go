package space_world

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"

	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/world"
	world_block_tx "github.com/s4wave/spacewave/db/world/block/tx"
	world_mock "github.com/s4wave/spacewave/db/world/mock"
)

// countedStore counts the blocks put to a bucket, and refuses each root move
// with refuse while it is set.
type countedStore struct {
	*bucketStore
	// puts counts the blocks.
	puts atomic.Int64
	// refuse is the error of each root move, or nil.
	refuse error
	// hang makes each root move wait for its context to end.
	hang bool
}

// PutBlock counts and puts a block.
func (s *countedStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	s.puts.Add(1)
	return s.bucketStore.PutBlock(ctx, data, opts)
}

// PutBlockBatch counts and puts entries.
func (s *countedStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	s.puts.Add(int64(len(entries)))
	return s.bucketStore.PutBlockBatch(ctx, entries)
}

// SetRoots counts and puts entries and moves roots, unless the store refuses
// or hangs.
func (s *countedStore) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	// Fail as the test asks.
	if s.hang {
		<-ctx.Done()
		return ctx.Err()
	}
	if s.refuse != nil {
		return s.refuse
	}

	// Count and move.
	s.puts.Add(int64(len(entries)))
	return s.bucketStore.SetRoots(ctx, entries, roots)
}

// refusingState is a local state store that refuses each write transaction
// with refuse while it is set.
type refusingState struct {
	kvtx.Store
	// refuse is the error of each write transaction, or nil.
	refuse error
}

// NewTransaction opens a transaction unless the store refuses it.
func (s *refusingState) NewTransaction(ctx context.Context, write bool) (kvtx.Tx, error) {
	if write && s.refuse != nil {
		return nil, s.refuse
	}
	return s.Store.NewTransaction(ctx, write)
}

// close ends the adapter as Execute's shutdown does, once the driver joined,
// under a run context that has already ended, and returns the save's error.
func (w *floorWorld) close() error {
	// End the run's context before the save.
	w.t.Helper()
	ctx, cancel := context.WithCancel(w.t.Context())
	cancel()
	w.a.waitBackground()
	err := w.a.saveClosingCursor(ctx)
	w.end()
	return err
}

// record returns the encoded replay cursor the World saved.
func (w *floorWorld) record() []byte {
	w.t.Helper()
	data, _, err := readLocalState(w.t.Context(), w.so, ReplayCursorStoreID, replayCursorKey)
	if err != nil {
		w.t.Fatal(err)
	}
	return data
}

// reopen opens the World again, applies ops, collects the Volume, and fails
// unless the replay adopted adopted of them and ran every other one no member
// refused, and holds the objects k1 through k<keys>.
func (w *floorWorld) reopen(ops []*sobject.OrderedOperation, adopted, keys int) {
	// Apply every operation the log holds.
	w.t.Helper()
	w.open(1 << 20)
	ran := -adopted
	for i, op := range ops {
		if op.Refused == "" {
			ran++
		}
		if reason, err := w.a.Apply(w.t.Context(), i, op); err != nil || reason != op.Refused {
			w.t.Fatalf("apply %s at %d: %q %v", op.Hash, i, reason, err)
		}
	}
	if r := w.a.replay; r.adopted != adopted || r.ran != ran {
		w.t.Fatalf("the replay adopted %d operations and ran %d, want %d and %d", r.adopted, r.ran, adopted, ran)
	}

	// Read every object once the Volume freed what nothing holds.
	w.collect()
	state, _ := w.a.replay.head()
	w.requireKeys("the reopened World", state, keys+1)
}

// TestClosingCursorStoresOneWorld closes a World 1 and 63 operations after its
// saved cursor. The next run adopts every operation, and the close with 63
// stores no more blocks than the one with 1, since it stores only the last
// World.
func TestClosingCursorStoresOneWorld(t *testing.T) {
	stored := make(map[int]int64)
	for _, n := range []int{1, replayCursorOperations - 1} {
		// Save the cursor after the object exists.
		w := newFloorWorld(t)
		counted := &countedStore{bucketStore: w.so.store.(*bucketStore)}
		w.so.store = counted
		w.open(1 << 20)
		ops := w.ops(2)
		for i, op := range ops {
			w.apply(i, op)
		}
		saveCursorLanded(t, w.a)

		// Change the same object n times, so both last Worlds have as many
		// blocks.
		for i := range n {
			op := w.op("increment"+strconv.Itoa(i), &WorldOp{Body: &WorldOp_ApplyTxOp{ApplyTxOp: &ApplyTxOp{Tx: &world_block_tx.Tx{
				TxType:         world_block_tx.TxType_TxType_OBJECT_INC_REV,
				TxObjectIncRev: &world_block_tx.TxObjectIncRev{ObjectKey: "k1"},
			}}}})
			w.apply(len(ops), op)
			ops = append(ops, op)
		}

		// Close, counting the blocks the save stores.
		w.a.waitBackground()
		before := counted.puts.Load()
		if err := w.close(); err != nil {
			t.Fatal(err)
		}
		stored[n] = counted.puts.Load() - before
		w.reopen(ops, len(ops), 1)
	}

	// The operations above the cursor add no block.
	one, many := stored[1], stored[replayCursorOperations-1]
	if one == 0 || many > one {
		t.Fatalf("the close stored %d blocks after %d operations and %d after one", many, replayCursorOperations-1, one)
	}
}

// TestClosingCursorFailureKeepsOperations closes a World whose save fails at
// each step, and as a crash ends it between the World and its record. The next
// run starts from the earlier cursor and still holds every operation.
func TestClosingCursorFailureKeepsOperations(t *testing.T) {
	refused := errors.New("storage refused")
	for _, tc := range []struct {
		name string
		// fail makes the closing save fail.
		fail func(roots *countedStore, state *refusingState)
		// want is the save's error.
		want error
	}{
		{"the root move is refused", func(roots *countedStore, _ *refusingState) { roots.refuse = refused }, refused},
		{"the root move outlasts the bound", func(roots *countedStore, _ *refusingState) { roots.hang = true }, context.DeadlineExceeded},
		{"the record is refused after its World is held", func(_ *countedStore, state *refusingState) { state.refuse = refused }, refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Save the cursor after three of six operations.
			t.Parallel()
			w := newFloorWorld(t)
			roots := &countedStore{bucketStore: w.so.store.(*bucketStore)}
			state := &refusingState{Store: w.so.local}
			w.so.store, w.so.local = roots, state
			w.open(1 << 20)
			ops := w.ops(6)
			for i, op := range ops {
				w.apply(i, op)
				if i == 2 {
					saveCursorLanded(t, w.a)
				}
			}
			before := w.record()

			// Fail the closing save, which leaves the earlier cursor.
			tc.fail(roots, state)
			if err := w.close(); !errors.Is(err, tc.want) {
				t.Fatalf("the closing save = %v, want %v", err, tc.want)
			}
			roots.refuse, roots.hang, state.refuse = nil, false, nil
			if !bytes.Equal(w.record(), before) {
				t.Fatal("a failed save replaced the cursor")
			}

			// The next run adopts the first three and runs the others.
			w.reopen(ops, 3, 5)

			// Its own close saves them all.
			if err := w.close(); err != nil {
				t.Fatal(err)
			}
			w.reopen(ops, len(ops), 5)
		})
	}
}

// TestClosingCursorKeepsFurtherCursor closes a World while it still adopts its
// saved cursor. The close keeps that cursor, which records more operations than
// the run applied, also when the first of them is a refusal, which leaves no
// position below the floor. A close after a run applied no new operation writes
// nothing.
func TestClosingCursorKeepsFurtherCursor(t *testing.T) {
	// Save a cursor whose first operation every member refused.
	w := newFloorWorld(t)
	w.open(1 << 20)
	refused := w.createOp("refused")
	refused.Refused = "member verdict"
	ops := slices.Concat([]*sobject.OrderedOperation{refused}, w.ops(5))
	for i, op := range ops {
		if reason, err := w.a.Apply(t.Context(), i, op); err != nil || reason != op.Refused {
			t.Fatalf("apply %s: %q %v", op.Hash, reason, err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	saved := w.record()

	// Close after adopting none, some and all of the operations.
	for n := range len(ops) + 1 {
		w.open(1 << 20)
		for i, op := range ops[:n] {
			if _, err := w.a.Apply(t.Context(), i, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.close(); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(w.record(), saved) {
			t.Fatalf("a close after %d of %d operations replaced the cursor", n, len(ops))
		}
	}
	w.reopen(ops, len(ops)-1, 4)
}

// TestClosingCursorReplacesChangedOutcome skips an operation after a cursor
// recorded its outcome. The run that first sees the skip runs the operations
// after it again, and its close records them, so the run after that runs none.
func TestClosingCursorReplacesChangedOutcome(t *testing.T) {
	// Save five operations, then skip the second.
	w := newFloorWorld(t)
	ops := w.ops(5)
	for _, want := range []struct {
		// adopted and ran are what the run takes and runs.
		adopted, ran int
	}{{0, 5}, {1, 3}, {4, 0}} {
		// Apply every operation and close.
		w.open(1 << 20)
		for i, op := range ops {
			if reason, err := w.a.Apply(t.Context(), i, op); err != nil || reason != op.Refused {
				t.Fatalf("apply %s: %q %v", op.Hash, reason, err)
			}
		}
		if r := w.a.replay; r.adopted != want.adopted || r.ran != want.ran {
			t.Fatalf("the replay adopted %d operations and ran %d, want %d and %d", r.adopted, r.ran, want.adopted, want.ran)
		}
		if err := w.close(); err != nil {
			t.Fatal(err)
		}
		ops[1].Refused = sobject.ReasonSkipped
	}
}

// TestClosingCursorEndsWithoutWrite closes a World whose last operation leaves
// it, and then writes to the World the next run adopted. The write runs on the
// saved World, which the cursor stores, so the replay computes no adopted
// operation again.
func TestClosingCursorEndsWithoutWrite(t *testing.T) {
	for _, tc := range []struct {
		name string
		// op is the last operation before the close.
		op *sobject.OrderedOperation
	}{
		{"an acknowledgment", &sobject.OrderedOperation{Hash: []byte("ack"), Inner: &sobject.SOOperationInner{}}},
		{"a refusal", &sobject.OrderedOperation{Hash: []byte("refused"), Refused: "member verdict"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Close after four writes and the operation.
			t.Parallel()
			w := newFloorWorld(t)
			ops := append(w.ops(4), tc.op)
			for range 2 {
				// The second run adopts what the first one applied.
				w.open(1 << 20)
				for i, op := range ops {
					if reason, err := w.a.Apply(t.Context(), i, op); err != nil || reason != op.Refused {
						t.Fatalf("apply %s: %q %v", op.Hash, reason, err)
					}
				}
				if w.a.replay.adopted == 0 {
					if err := w.close(); err != nil {
						t.Fatal(err)
					}
				}
			}

			// Write above it. Computing the adopted Worlds again would clear
			// the floor.
			r := w.a.replay
			if r.adopted != 4 || r.floor != 4 {
				t.Fatalf("the run adopted %d operations with the floor at %d, want 4 and 4", r.adopted, r.floor)
			}
			w.apply(len(ops), w.createOp("above"))
			if r.floor != 4 {
				t.Fatal("the first write ran the adopted operations again")
			}
			w.collect()
			state, _ := r.head()
			w.requireKeys("the World after the write", state, 4, "above")
		})
	}
}

// TestClosingCursorKeepsOldRuleCursor closes a World while it adopts a cursor
// that an older build saved, whose refusal the run decides again. The close
// keeps that cursor until the run holds every operation in it, and then saves
// the decision under the current rule.
func TestClosingCursorKeepsOldRuleCursor(t *testing.T) {
	// Save a cursor that starts with a refusal.
	w := newFloorWorld(t)
	w.open(1 << 20)
	refused := w.createOp("refused")
	refused.Refused = "member verdict"
	ops := slices.Concat([]*sobject.OrderedOperation{refused}, w.ops(4))
	for i, op := range ops {
		if reason, err := w.a.Apply(t.Context(), i, op); err != nil || reason != op.Refused {
			t.Fatalf("apply %s: %q %v", op.Hash, reason, err)
		}
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	current := w.record()

	// Record it under the older rule.
	cursor := &ReplayCursor{}
	if err := cursor.UnmarshalVT(current); err != nil {
		t.Fatal(err)
	}
	cursor.RefusalRule = ReplayRefusalRule_REPLAY_REFUSAL_RULE_REFUSES_MISSING_HANDLER
	old, err := cursor.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeLocalState(t.Context(), w.so, ReplayCursorStoreID, replayCursorKey, old); err != nil {
		t.Fatal(err)
	}

	// Close after some and then all of the operations.
	for n := 1; n <= len(ops); n++ {
		w.open(1 << 20)
		for i, op := range ops[:n] {
			if _, err := w.a.Apply(t.Context(), i, op); err != nil {
				t.Fatal(err)
			}
		}
		if err := w.close(); err != nil {
			t.Fatal(err)
		}
		want := old
		if n == len(ops) {
			want = current
		}
		if !bytes.Equal(w.record(), want) {
			t.Fatalf("a close after %d of %d operations saved another cursor", n, len(ops))
		}
	}
}

// TestClosingCursorOutlivesHandler closes a World whose last operation is a
// plugin's, then opens it where the plugin is missing, as a rollback to an older
// build does. The run adopts the operation and accepts writes of the types it
// has. Only a new operation of the plugin waits for its handler.
func TestClosingCursorOutlivesHandler(t *testing.T) {
	// Apply the plugin's operation last, and close.
	ctx := t.Context()
	w := newFloorWorld(t)
	w.open(1 << 20)
	release, err := w.tb.Bus.AddController(ctx, world.NewLookupOpController("test-plugin", "", world_mock.LookupMockOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	ops := append(w.ops(2), w.pluginOp("plugin"))
	for i, op := range ops {
		w.apply(i, op)
	}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	release()

	// Adopt every operation without the handler, then write.
	w.open(1 << 20)
	w.a.runCtx = ctx
	defer func() { w.a.endHandlerWait() }()
	for i, op := range append(ops, w.createOp("after")) {
		w.apply(i, op)
	}
	if r := w.a.replay; r.adopted != len(ops) || r.ran != 1 {
		t.Fatalf("the replay adopted %d operations and ran %d, want %d and 1", r.adopted, r.ran, len(ops))
	}
	head, _ := w.a.replay.head()
	if got := hasKeys(ctx, t, w.a.replay, head, "k1", "plugin", "after"); !slices.Equal(got, []bool{true, true, true}) {
		t.Fatalf("the World holds k1, plugin and after = %v", got)
	}

	// Wait for the handler of a new plugin operation.
	var wait *sobject.BodyWait
	if reason, err := w.a.Apply(ctx, len(ops)+1, w.pluginOp("later")); reason != "" || !errors.As(err, &wait) {
		t.Fatalf("a new plugin operation = %q, %v, want a typed wait", reason, err)
	}
}

// endedMount is a SharedObject whose mount ended, so it opens no local state.
type endedMount struct {
	*floorSpace
}

// AccessLocalStateStore reports the ended mount.
func (s *endedMount) AccessLocalStateStore(context.Context, string, func()) (kvtx.Store, func(), error) {
	return nil, nil, context.Canceled
}

// TestClosingCursorSkipsEndedMount closes a World whose mount ended with the
// run, as when a process cancels its bus. The save stores no block, since no
// record could name the World.
func TestClosingCursorSkipsEndedMount(t *testing.T) {
	// Apply operations above the saved cursor.
	w := newFloorWorld(t)
	counted := &countedStore{bucketStore: w.so.store.(*bucketStore)}
	w.so.store = counted
	w.open(1 << 20)
	for i, op := range w.ops(4) {
		w.apply(i, op)
	}
	w.a.waitBackground()

	// Close on the ended mount.
	before := counted.puts.Load()
	w.a.so = &endedMount{floorSpace: w.so}
	if err := w.close(); err != nil {
		t.Fatal(err)
	}
	if stored := counted.puts.Load() - before; stored != 0 {
		t.Fatalf("the close stored %d blocks no record names", stored)
	}
}
