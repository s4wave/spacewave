package space_world

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/s4wave/spacewave/core/bstore"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
)

// ReplayCursorOperations is how many positions the saved replay may fall
// behind the last position before the Adapter saves it again.
const ReplayCursorOperations = replayCursorOperations

// HeadTransforms returns the installed World head, which lists the World's
// transforms.
func (a *Adapter) HeadTransforms() *bucket.ObjectRef {
	var ref *bucket.ObjectRef
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		ref = a.headState.GetHeadRef().CloneVT()
	})
	return ref
}

// EpochTransform returns the World transform of a key epoch, as replay derives
// it from the epoch's body key.
var EpochTransform = epochTransform

// WaitCursorSaved waits until the Adapter has a saved replay cursor and every
// background store ended. A quiet Space's first cursor save starts on the
// driver once its World has a root, after the engine may already serve, and
// lands every queued root move without the landing hook: in resetPayloads on
// the driver, before the save registers its background store, and again in
// that store. A test that pauses a landing waits for it first, since waiting
// only for the registered stores misses a save the driver has not reached.
func (a *Adapter) WaitCursorSaved(ctx context.Context) error {
	return a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return a.replay.stored.Load() && len(a.storing) == 0, nil
	})
}

// ReadSavedCursor returns the replay cursor the Adapter of so saved, or nil.
func ReadSavedCursor(ctx context.Context, so sobject.SharedObject) (*ReplayCursor, error) {
	return readSavedCursor(ctx, so)
}

// DeleteSavedCursor deletes the replay cursor the Adapter of so saved.
func DeleteSavedCursor(ctx context.Context, so sobject.SharedObject) error {
	return writeLocalState(ctx, so, ReplayCursorStoreID, replayCursorKey, nil)
}

// WriteSavedCursor saves cursor as the replay cursor of the Adapter of so.
func WriteSavedCursor(ctx context.Context, so sobject.SharedObject, cursor *ReplayCursor) error {
	data, err := cursor.MarshalVT()
	if err != nil {
		return err
	}
	return writeLocalState(ctx, so, ReplayCursorStoreID, replayCursorKey, data)
}

// SeededWorldHeads runs change on a World seeded with only its transform, as a
// cloud Space is created, once as replay runs an operation and once as the
// engine serve opens runs a local write, and returns both heads. lookupOp
// resolves the operations change applies.
func SeededWorldHeads(t *testing.T, lookupOp world.LookupOp, change func(context.Context, world.WorldState) error) (replayed, local world.Head) {
	t.Helper()
	ctx := t.Context()
	r, start := newWorldReplay(t)
	r.a.lookupOp = lookupOp
	seeded := &InnerState{
		HeadRefPresence: &InnerState_HeadRef{HeadRef: &bucket.ObjectRef{TransformConf: start.GetHeadRef().GetTransformConf()}},
	}

	// Replay the change.
	next, reason, err := r.commitOn(ctx, seeded, "change failed", func(btx *world_block.EngineTx) (bool, error) {
		err := change(ctx, btx)
		return err == nil, err
	})
	if err != nil || reason != "" {
		t.Fatal(reason, err)
	}
	seqno, err := r.seqno(ctx, next)
	if err != nil {
		t.Fatal(err)
	}
	replayed = world.Head{Root: next.GetHeadRef().GetRootRef(), Seqno: seqno}

	// Write the change on the engine serve opens at the seeded head.
	cursor, err := r.a.newCursor(ctx, r.a.pages, seeded.GetHeadRef())
	if err != nil {
		t.Fatal(err)
	}
	defer cursor.Release()
	eng, err := world_block.NewEngine(ctx, r.a.le, cursor, lookupOp, nil, false, r.a.engineOptions()...)
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	tx, err := eng.NewBlockEngineTransaction(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := change(ctx, tx); err != nil {
		tx.Discard()
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	seqno, err = eng.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return replayed, world.Head{Root: eng.GetRootRef().GetRootRef(), Seqno: seqno}
}

// FenceAnswer returns the roots and catalog sequence the Adapter answers a
// storage fence with when its Space's block store is store.
func (a *Adapter) FenceAnswer(ctx context.Context, store bstore.BlockStore) ([]*block.BlockRef, uint64, error) {
	return a.fenceAnswer(ctx, store)
}

// KeptPages returns the PendingStore that keeps the Adapter's World pages.
func (a *Adapter) KeptPages() *block.PendingStore {
	return a.pages
}

// SetAdmittedHook makes fn see each candidate an Adapter keeps until the
// returned func clears it.
func SetAdmittedHook(fn func(world.Candidate)) func() {
	admittedHook.Store(&fn)
	return func() { admittedHook.Store(nil) }
}

// SetHeldHook makes fn run after each hold an Adapter takes for an admitted
// write, with whether the hold was ordered, failing the admission with its
// error, until the returned func clears it.
func SetHeldHook(fn func(ordered bool) error) func() {
	heldHook.Store(&fn)
	return func() { heldHook.Store(nil) }
}

// SetHeadReportHook makes fn run before each head an Adapter's WatchHead
// reports, until the returned func clears it. A blocking fn stalls the
// engine's head watch on that head.
func SetHeadReportHook(fn func(world.Head)) func() {
	headReportHook.Store(&fn)
	return func() { headReportHook.Store(nil) }
}

// WaitWritesDecided waits until eng's Space World holds no undecided write.
// A decision publishes no event, so it checks the pending writes each
// millisecond.
func WaitWritesDecided(ctx context.Context, eng *Engine) error {
	a := eng.a
	for {
		// Look for a pending admission that carries a candidate.
		var undecided bool
		a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			undecided = slices.ContainsFunc(a.pending, func(adm *spaceAdmission) bool {
				return adm.getCandidate() != nil
			})
		})
		if !undecided {
			return nil
		}

		// Look again shortly.
		select {
		case <-ctx.Done():
			return context.Cause(ctx)
		case <-time.After(time.Millisecond):
		}
	}
}

// ForceOrderedHolds orders the holds of each Adapter opened until the returned
// func ends it, even on a SharedObject that does not report ordering its block
// store's writes.
func ForceOrderedHolds() func() {
	forceOrderedHolds.Store(true)
	return func() { forceOrderedHolds.Store(false) }
}

// SetLandHook makes fn run before each admission's queued root moves land,
// with whether it queued one, until the returned func clears it. An error
// from fn drops every queued move unstored, as a crash before the durable
// step loses them, and fails the admission with it.
func SetLandHook(fn func(queued bool) error) func() {
	landHook.Store(&fn)
	return func() { landHook.Store(nil) }
}

// SetCheckpointStoreHook sets fn until the returned function clears it.
func SetCheckpointStoreHook(fn func(context.Context)) func() {
	checkpointStoreHook.Store(&fn)
	return func() { checkpointStoreHook.Store(nil) }
}

// WaitSigned waits until a write of eng's Space World is inside its
// QueueOperation with its operation signed, and returns the operation's hash.
// The signer publishes no event, so it checks the settle set each millisecond.
func WaitSigned(ctx context.Context, eng *Engine) ([]byte, error) {
	set := eng.a.settles
	for {
		// Find an undecided sent write whose receipt names its operation.
		var hash []byte
		set.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
			for _, ent := range set.entries {
				if !ent.told && !ent.resolved && len(ent.receipt.OpHash()) != 0 {
					hash = ent.receipt.OpHash()
					return
				}
			}
		})
		if hash != nil {
			return hash, nil
		}

		// Look again shortly.
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-time.After(time.Millisecond):
		}
	}
}

// WaitReplayStart waits until the Adapter's replay caught up and returns how
// many operations it adopted from the saved cursor and how many it ran.
func (a *Adapter) WaitReplayStart(ctx context.Context) (adopted, ran int, err error) {
	err = a.bcast.Wait(ctx, func(_ func(), _ func() <-chan struct{}) (bool, error) {
		return a.replayState.GetCaughtUp() != nil, nil
	})
	return a.replay.adopted, a.replay.ran, err
}

// ReplaceWorldUnserved counts a World replacement as installHead does, without
// waking the serving loop, so engine stays published behind the installed World
// until the returned function wakes it.
func (a *Adapter) ReplaceWorldUnserved() func() {
	a.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		a.worldGen++
	})
	return func() {
		a.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) { broadcast() })
	}
}
