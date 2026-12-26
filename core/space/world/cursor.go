package space_world

import (
	"context"
	"slices"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/kvtx"
)

// ReplayCursorStoreID is the local state store holding the saved replay, at
// the key ReadReplayCursor reads.
const ReplayCursorStoreID = "space-world-replay"

// replayCursorKey is the key of the saved replay in its store.
var replayCursorKey = []byte("cursor")

// replayCursorOperations is how many positions the saved replay may fall
// behind the last one, past the stable positions a checkpoint covers, before
// the adapter saves it again. It bounds what a restart replays while no
// checkpoint lands. While checkpoints land, the positions above the installed
// one are the next checkpoint's stable operations and the unstable ones after
// them, so a bound of fewer than MinCheckpointOperations positions would store
// a World between every two checkpoints.
const replayCursorOperations = sobject.MinCheckpointOperations + 32

// ClosingCursorEnv turns off the replay cursor save of a closing run when set
// to "off" before opening the adapter. The next run then replays every
// operation after the last cursor or checkpoint, as it does after a crash.
const ClosingCursorEnv = "SPACEWAVE_WORLD_CLOSING_CURSOR"

// closingCursorTimeout bounds the replay cursor save of a closing run.
const closingCursorTimeout = 2 * time.Second

// maybeSaveCursor saves the replay cursor when it fell replayCursorOperations
// behind the last position, when the kept pages near their bound, or when
// the Space has no saved cursor and its World has a root. A first save that
// fails leaves the Space without one, so the next position or install tries
// again. A save over the bound also drops from memory the pages of every
// World but the last, which replay computes again from the checkpoint if it
// needs them. The driver goroutine calls it after each applied position and
// each installed checkpoint.
func (a *Adapter) maybeSaveCursor(ctx context.Context) error {
	// Wait for enough positions or pages, or, with no saved cursor, for a
	// World with a root. A transient replay saves nothing.
	r := a.replay
	full := a.pages.Full()
	if a.opts.transient {
		return nil
	}
	due := len(r.positions) != 0 && (full || len(r.positions)-r.saved >= replayCursorOperations)
	if !due && !r.stored.Load() {
		head, _ := r.head()
		due = namesWorld(head.GetHeadRef())
	}
	if !due {
		return nil
	}

	// Wait while the last position is below the floor: its World left memory
	// unstored, so the cursor root cannot hold it.
	if len(r.positions) != 0 && len(r.positions) <= r.floor {
		return nil
	}
	if err := a.saveCursor(ctx); err != nil {
		return err
	}

	// Drop the earlier Worlds' pages over the bound.
	if full && len(r.positions) != 0 {
		r.floor = len(r.positions) - 1
		a.sweep()
	}
	return nil
}

// saveCursor holds the payloads above the checkpoint and encodes the replay
// cursor, then, beside the driver's apply loop, adds the World after the last
// position to the replay cursor root and writes the cursor record, so the
// record never references an unheld World and the driver keeps applying while
// the World's pages store. It starts the next epoch of the replay stage, and
// ends the earlier ones once the record lands: until then they hold the pages
// of the World it saves. When one of them stored a page, the Worlds before the
// saved one may reference a page only that epoch held, so the floor moves up
// to the saved World as the save starts. The Space has a stored cursor once
// the record lands. One save runs at a time. A save due while another runs
// waits for the next position. The driver goroutine calls it.
func (a *Adapter) saveCursor(ctx context.Context) error {
	// Skip while a save runs.
	if !a.cursorSaving.CompareAndSwap(false, true) {
		return nil
	}
	started := false
	defer func() {
		if !started {
			a.cursorSaving.Store(false)
		}
	}()

	// Hold the payloads, then encode the positions.
	r := a.replay
	if err := a.resetPayloads(ctx, false); err != nil {
		return err
	}
	root, data, err := a.encodeCursor()
	if err != nil {
		return err
	}

	// Hold the head World. A run that ended saves nothing more and opens no
	// epoch, since it ends the stage once its background stores ended.
	done, ok := a.startBackground(root)
	if !ok {
		return nil
	}
	epochs, stored := r.stage.rotate()
	r.saved = len(r.positions)
	if stored {
		r.floor = max(r.floor, r.saved-1)
	}

	// Write the record in the background.
	started = true
	go func() {
		// Write it, then let the next save start before signaling waitBackground.
		defer done()
		defer a.cursorSaving.Store(false)
		ctx, cancel := a.backgroundContext(ctx)
		defer cancel()
		err := a.writeCursor(ctx, root, data)

		// End the saved epochs once the cursor root holds their World, or
		// keep them for the next save, which retries.
		if err == nil {
			r.stored.Store(true)
			endEpochs(epochs)
		} else {
			r.stage.keep(epochs)
		}
		if err != nil && ctx.Err() == nil {
			a.le.WithError(err).Warn("replay cursor not saved")
		}
	}()
	return nil
}

// saveClosingCursor saves the replay cursor at the last position of a run that
// ended, so the next run adopts every operation this one applied instead of
// running it again. Execute calls it once the driver and every background store
// returned, so nothing else reads or moves the replay, and before it ends the
// replay stage, whose epochs hold the pages of the World it saves. The run's
// context has ended by then, so the save runs under its own, for at most
// closingCursorTimeout.
//
// A save that fails loses nothing: every operation is in the durable log, and
// the next run replays from the earlier cursor. A process that ends the run, its
// SharedObject's mount and its Volume all at once leaves no storage to save to.
// The save finds that out by reading the local state first, and stores nothing.
// world.EngineReference.Stop ends the run before its storage. A save that
// returned is durable, so it outlasts a process that never closes its Volume.
//
// Cost: one local state read, the pages of one World that no store holds, one
// root move, and one durable write of a record that lists every position above
// the checkpoint.
//
// CloseCursor.tla checks the shutdown.
func (a *Adapter) saveClosingCursor(ctx context.Context) error {
	// Keep the saved cursor when it already records every position, and maybe
	// later ones, or when the last World left memory unstored.
	r := a.replay
	if !a.closingCursor || len(r.positions) == 0 || len(r.positions) <= r.floor || r.followsRestored() {
		return nil
	}

	// Outlive the run's context, within the bound, unless the storage ended.
	started := time.Now()
	ctx, cancel := context.WithTimeout(kvtx.WithOrderedCommitContext(context.WithoutCancel(ctx)), closingCursorTimeout)
	defer cancel()
	if _, _, err := a.readLocal(ctx, ReplayCursorStoreID, replayCursorKey); err != nil {
		a.le.WithError(err).Debug("storage ended with the run, replay cursor not saved at close")
		return nil
	}

	// Hold the payloads and the World, then make the record durable, since
	// the process may end before its Volume flushes an ordered commit.
	if err := a.resetPayloads(ctx, false); err != nil {
		return err
	}
	root, data, err := a.encodeCursor()
	if err != nil {
		return err
	}
	if err := a.writeCursor(kvtx.WithDurableCommitContext(ctx), root, data); err != nil {
		return err
	}

	// Report what the save took, as a server's stop waits for it.
	a.le.WithField("positions", len(r.positions)).
		WithField("elapsed", time.Since(started).Round(time.Microsecond).String()).
		Info("replay cursor saved at close")
	return nil
}

// encodeCursor returns the World after the last position and the encoded
// replay cursor that ends there. The driver goroutine calls it.
func (a *Adapter) encodeCursor() (*block.BlockRef, []byte, error) {
	// Record each position's outcome after the base.
	r := a.replay
	head, _ := r.head()
	cursor := &ReplayCursor{
		Base: r.base, Head: head, Height: r.height,
		RefusalRule: ReplayRefusalRule_REPLAY_REFUSAL_RULE_WAITS_FOR_UPGRADE,
	}
	prev := r.base
	for _, pos := range r.positions {
		outcome := &ReplayCursorOutcome{
			Hash:            pos.op.Hash,
			Reason:          pos.reason,
			World:           pos.state.GetHeadRef().GetRootRef(),
			Payloads:        pos.payloads,
			Seqno:           pos.seqno,
			PayloadHandlers: pos.handlers,
			LastWrite:       recordedWrite(prev, pos.state),
		}
		if ref := pos.state.GetHeadRef(); !sameTransforms(prev.GetHeadRef(), ref) {
			outcome.Transforms = &bucket.ObjectRef{
				TransformConf:         ref.GetTransformConf(),
				TransformConfId:       ref.GetTransformConfId(),
				EarlierTransformConfs: ref.GetEarlierTransformConfs(),
			}
		}
		if !sameRetained(prev, pos.state) {
			outcome.RetainedRootsPresence = &ReplayCursorOutcome_RetainedRoots{
				RetainedRoots: &RetainedRootSet{Roots: pos.state.GetRetainedRoots()},
			}
		}
		cursor.Outcomes = append(cursor.Outcomes, outcome)
		prev = pos.state
	}

	// Encode it.
	data, err := cursor.MarshalVT()
	if err != nil {
		return nil, nil, err
	}
	return head.GetHeadRef().GetRootRef().Clone(), data, nil
}

// writeCursor adds root to the replay cursor root, then writes data as the
// saved cursor. It fails, saving nothing, when no source serves root or no
// store holds it, as the flush reports, so a cursor never names a lost World.
func (a *Adapter) writeCursor(ctx context.Context, root *block.BlockRef, data []byte) error {
	// Hold the head World beside the earlier cursor Worlds.
	a.cursors.CountStoredPages(ctx, a.pages, root)
	release, unavailable, absent, err := a.lockRootsServed(ctx, []*block.BlockRef{root})
	if err != nil {
		return err
	}
	if len(unavailable) != 0 {
		release()
		return unavailableRootErr(unavailable)
	}
	if len(absent) != 0 {
		release()
		return errors.Wrap(block.ErrNotFound, "replay cursor World "+root.MarshalString())
	}
	err = a.addRoot(ctx, &a.cursorWorlds, root)
	release()
	if err != nil {
		return err
	}

	// Write the record.
	return a.writeLocal(ctx, ReplayCursorStoreID, replayCursorKey, data)
}

// loadCursor reads the saved cursor whose head World the replay cursor root
// holds into the replay's restored positions. A cursor whose World the root
// does not hold or no store holds, or whose outcomes do not lead to its head,
// is ignored and leaves the Space without a stored cursor, so the next save
// replaces it. Checking the World costs one existence read per load.
// Loading preserves every position, World and payload hold.
// It marks an old-rule refused position, so replay decides it again.
// The stored cursor stays unchanged until an ordinary save of computed positions.
func (a *Adapter) loadCursor(ctx context.Context) error {
	// Read the saved cursor.
	cursor, err := readSavedCursor(ctx, a.so)
	if cursor == nil {
		return err
	}

	// Require the cursor root to hold its head, and a store to hold its
	// World, so replay starts from a World that exists.
	head := cursor.GetHead()
	world := head.GetHeadRef().GetRootRef()
	if !a.cursorWorlds.holds(world) {
		return nil
	}
	if !world.GetEmpty() {
		exists, err := a.pages.GetBlockExists(ctx, world)
		if err != nil {
			return err
		}
		if !exists {
			a.le.Warn("saved replay names a World no store holds, replaying from the checkpoint")
			return nil
		}
	}

	// Restore the World after each outcome.
	states, ok := cursor.states()
	if !ok {
		a.le.Warn("saved replay does not lead to its head, replaying from the checkpoint")
		return nil
	}

	// Keep each outcome's payloads as known only while its handlers declare
	// the same roots (invariant 6 of the payload hold).
	positions := make([]spacePosition, len(states))
	for i, outcome := range cursor.GetOutcomes() {
		positions[i] = spacePosition{
			op:       &sobject.OrderedOperation{Hash: outcome.GetHash()},
			reason:   outcome.GetReason(),
			state:    states[i],
			seqno:    outcome.GetSeqno(),
			payloads: outcome.GetPayloads(),
			redecide: cursor.GetRefusalRule().redecides(outcome.GetReason()),
		}
		if a.handlersCurrent(ctx, outcome.GetPayloadHandlers()) {
			positions[i].handlers = outcome.GetPayloadHandlers()
		}
	}
	a.replay.restored = positions
	a.replay.restoredFrom = cursor.GetBase()
	a.replay.stored.Store(true)
	return nil
}

// readSavedCursor reads the replay cursor the Adapter of so saved, or nil
// when none is saved.
func readSavedCursor(ctx context.Context, so sobject.SharedObject) (*ReplayCursor, error) {
	store, release, err := so.AccessLocalStateStore(ctx, ReplayCursorStoreID, nil)
	if err != nil {
		return nil, err
	}
	defer release()
	return ReadReplayCursor(ctx, store)
}

// ReadReplayCursor reads the replay cursor an Adapter saved in store, its
// SharedObject's local state store ReplayCursorStoreID, or nil when none is
// saved. A reader that has no mounted SharedObject, such as its provider's
// collector, opens the store from the provider's own layout.
func ReadReplayCursor(ctx context.Context, store kvtx.Store) (*ReplayCursor, error) {
	// Read a copy of the record, which outlives the transaction.
	tx, err := store.NewTransaction(ctx, false)
	if err != nil {
		return nil, err
	}
	defer tx.Discard()
	data, found, err := tx.Get(ctx, replayCursorKey)
	if err != nil || !found {
		return nil, err
	}

	// Decode the record.
	cursor := &ReplayCursor{}
	if err := cursor.UnmarshalVT(data); err != nil {
		return nil, err
	}
	return cursor, nil
}

// namesWorld reports whether ref names a stored World root and, inline, the
// transform its blocks decode with, the one the front prover reads. A Space
// World carries its transform inline: the init and transform change
// operations write it there, and commits keep it.
func namesWorld(ref *bucket.ObjectRef) bool {
	return !ref.GetTransformConf().GetEmpty() && !ref.GetRootRef().GetEmpty()
}

// World returns the World the cursor last replayed to, or its base when it
// has replayed nothing.
func (c *ReplayCursor) World() *bucket.ObjectRef {
	state := c.GetHead()
	if state == nil {
		state = c.GetBase()
	}
	return state.GetHeadRef()
}

// states returns the World after each outcome of the cursor, and whether the
// last is its head, as a cursor that is not corrupt leads.
func (c *ReplayCursor) states() ([]*InnerState, bool) {
	// Follow the outcomes from the base.
	head := c.GetHead()
	states := make([]*InnerState, len(c.GetOutcomes()))
	state := c.GetBase()
	for i, outcome := range c.GetOutcomes() {
		state = restoredState(state, head, outcome)
		states[i] = state
	}
	return states, state.EqualVT(head)
}

// restoredState returns the World after the saved outcome of the operation
// that followed prev. A World after the base differs from head only in its
// root, transforms, retained roots and LastWrites, whose changes the outcome
// records. A cursor of a build that recorded no transforms leads to its head
// only when they never changed after the World was initialized.
func restoredState(prev, head *InnerState, outcome *ReplayCursorOutcome) *InnerState {
	// Record a changed root under the transforms the outcome leaves, or under
	// the head's when the outcome of an older build initialized the World.
	ref := prev.GetHeadRef()
	initializes := ref.GetEmpty() && outcome.GetReason() == "" && !head.GetHeadRef().GetEmpty()
	changed := outcome.GetTransforms()
	switch {
	case !changed.GetEmpty():
		ref = changed.CloneVT()
		ref.RootRef = outcome.GetWorld()
	case initializes || ref.GetEmpty() && !refEqual(outcome.GetWorld(), ref.GetRootRef()):
		ref = head.GetHeadRef().CloneVT()
		ref.RootRef = outcome.GetWorld()
	case !refEqual(outcome.GetWorld(), ref.GetRootRef()):
		ref = ref.CloneVT()
		ref.RootRef = outcome.GetWorld()
	}

	// Keep an unchanged World, and record the write the operation recorded.
	roots := prev.GetRetainedRoots()
	write := outcome.GetLastWrite()
	if set := outcome.GetRetainedRoots(); set != nil {
		roots = set.GetRoots()
	} else if ref == prev.GetHeadRef() && write == nil {
		return prev
	}
	var headRefPresence isInnerState_HeadRefPresence
	if ref != nil {
		headRefPresence = &InnerState_HeadRef{HeadRef: ref}
	}
	state := &InnerState{HeadRefPresence: headRefPresence, RetainedRoots: roots, LastWrites: prev.GetLastWrites()}
	if write != nil {
		state = state.withLastWrite(write)
	}
	return state
}

// sameRetained reports whether a and b retain the same roots.
func sameRetained(a, b *InnerState) bool {
	return slices.EqualFunc(a.GetRetainedRoots(), b.GetRetainedRoots(), (*RetainedRoot).EqualVT)
}

// reasonUnknownOperationType is the reason refusal rules before
// WAITS_FOR_UPGRADE gave a WorldOp body those rules did not declare.
const reasonUnknownOperationType = "unknown operation type"

// redecides reports whether a refusal saved for reason under rule may be a
// fact about the device that saved it, which replay decides again instead of
// following: any refusal under a rule that refused a missing handler, and an
// unknown operation type under one that refused a field it did not declare.
func (rule ReplayRefusalRule) redecides(reason string) bool {
	switch rule {
	case ReplayRefusalRule_REPLAY_REFUSAL_RULE_REFUSES_MISSING_HANDLER:
		return reason != ""
	case ReplayRefusalRule_REPLAY_REFUSAL_RULE_WAITS_FOR_HANDLER:
		return reason == reasonUnknownOperationType
	default:
		return false
	}
}
