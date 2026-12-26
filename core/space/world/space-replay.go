package space_world

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/sobject"
	"github.com/s4wave/spacewave/core/space/world/cursorcodec"
	"github.com/s4wave/spacewave/db/block"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/db/world"
	world_block "github.com/s4wave/spacewave/db/world/block"
	"github.com/s4wave/spacewave/net/peer"
)

// maxRetainedRoots is the most retained roots a World holds. The roots live in
// the checkpoint's state data, which has a small size limit.
const maxRetainedRoots = 16

// maxRetainedRootNameLen is the longest retained root name in bytes.
const maxRetainedRootNameLen = 64

// maxGraphSettingsStep bounds GraphSettingsStepOp.max, keeping one replayed
// step's commit short for every member.
const maxGraphSettingsStep = 65536

// spacePosition is one operation applied above the installed checkpoint and
// the World after it.
type spacePosition struct {
	// op is the operation.
	op *sobject.OrderedOperation
	// reason is why replay refused the operation, or empty when it applied.
	reason string
	// state is the World after the operation.
	state *InnerState
	// seqno is the World seqno at state.
	seqno uint64
	// payloads are the roots of the operation's payload, which replay reads
	// again while the operation is above the checkpoint.
	payloads []*block.BlockRef
	// handlers identifies the handlers that identified payloads, or is nil
	// when payloads are not known to be the roots those handlers identify.
	handlers *PayloadHandlers
	// redecide is set on a restored position whose refusal may be a fact about
	// the device that saved it, so replay decides the operation again.
	redecide bool
}

// spaceReplay computes the Worlds of the positions above the installed
// checkpoint on a replay engine: a db/world/block Engine with no Authority
// over the adapter's PendingStore, through the replay stage on a serving
// adapter, bound to the World before the position it applies, whose commits
// stay in memory until they outgrow it. It keeps the World after every
// position, so a reorder resumes after the longest prefix the new order
// shares. The driver's goroutine owns it.
type spaceReplay struct {
	// a is the adapter.
	a *Adapter
	// base is the World of the installed checkpoint.
	base *InnerState
	// baseSeqno is the World seqno at base.
	baseSeqno uint64
	// height is the height of the installed checkpoint.
	height uint64
	// positions are the applied operations above the checkpoint, in order.
	positions []spacePosition
	// saved is how many positions the saved cursor records.
	saved int
	// stored is whether the Space has a saved cursor: one the adapter read
	// and accepted at open, or one a save this run wrote. A Space without one
	// saves a cursor at its first installed World, and again at each later
	// position or install until a save lands, so every Space whose World holds
	// roots stores its World transform where a reader without the Space's
	// keys finds it, such as the collector's front prover and the audit walk.
	// The background save sets it, so it is atomic.
	stored atomic.Bool
	// floor is how many leading positions may have Worlds whose pages left
	// memory unstored, or lost the epoch that held them. Replay computes them
	// again from base before it runs an operation on one of them.
	floor int
	// restored are the positions a saved cursor recorded, which an Apply of
	// the same operation at the same place adopts.
	restored []spacePosition
	// restoredFrom is the World the restored positions start from.
	restoredFrom *InnerState
	// adopted and ran count the operations taken from the restored positions
	// and those run, until the replay first catches up.
	adopted, ran int
	// caughtUp is set once the replay first caught up.
	caughtUp bool
	// engine is the replay engine, bound to bound, or nil.
	engine *world_block.Engine
	// cursor is the engine's root cursor.
	cursor *bucket_lookup.Cursor
	// bound is the World the engine serves.
	bound *bucket.ObjectRef
	// stage holds what the replay stores: for a serving adapter until a
	// cursor save lands, and for a transient replay in its one epoch until its
	// caller releases it. It is set before the replay runs.
	stage *replayStage
}

// store returns the store the replay writes through.
func (r *spaceReplay) store() block.StoreOps {
	return r.stage
}

// stateBefore returns the World before the position at index and its seqno.
func (r *spaceReplay) stateBefore(index int) (*InnerState, uint64) {
	if index == 0 {
		return r.base, r.baseSeqno
	}
	pos := r.positions[index-1]
	return pos.state, pos.seqno
}

// head returns the World after the last position and its seqno.
func (r *spaceReplay) head() (*InnerState, uint64) {
	return r.stateBefore(len(r.positions))
}

// savedPayloads returns the payloads of the restored positions that applied, by
// operation hash, where the handlers that identified them still identify the
// same roots (invariant 6 of the payload hold). A payload depends only on the
// operation and its handlers, so it holds wherever the operation lands in the
// order.
func (r *spaceReplay) savedPayloads() map[string]opHold {
	out := make(map[string]opHold, len(r.restored))
	for _, pos := range r.restored {
		if pos.reason == "" && pos.handlers != nil {
			out[string(pos.op.Hash)] = newOpHold(pos.payloads, pos.handlers)
		}
	}
	return out
}

// restoredAt returns the saved position at index when it records op after the
// same World, or nil. A position whose handlers identify other roots now takes
// the payloads Hold resolved for op, and is nil when Hold did not resolve them.
func (r *spaceReplay) restoredAt(index int, op *sobject.OrderedOperation, prev *InnerState) *spacePosition {
	// The saved position must record op, with an outcome that holds here.
	if index >= len(r.restored) || r.restored[index].redecide || !bytes.Equal(r.restored[index].op.Hash, op.Hash) {
		return nil
	}

	// It must follow the same World.
	before := r.restoredFrom
	if index != 0 {
		before = r.restored[index-1].state
	}
	if !before.EqualVT(prev) {
		return nil
	}
	pos := r.restored[index]
	pos.op = op

	// Take the payloads Hold resolved when the saved ones may be stale, or
	// run op again when Hold did not resolve it.
	if pos.reason == "" && pos.handlers == nil {
		var held opHold
		var ok bool
		if r.a.stateHold != nil {
			held, ok = r.a.stateHold.ops[string(op.Hash)]
		}
		if !ok {
			return nil
		}
		pos.payloads, pos.handlers = held.refs, held.handlers
	}
	return &pos
}

// followsRestored reports whether the restored positions start with exactly the
// replay's positions, on the same base. The saved cursor they came from then
// records everything the replay holds. A run that ends while it still adopts
// them holds fewer. An operation the members refused since that cursor leaves
// another World from there on, so the restored positions end there. Once the
// replay holds every restored position, one it decided again is progress: the
// next cursor records it under the current rule.
func (r *spaceReplay) followsRestored() bool {
	// Both must start from the same World.
	if len(r.positions) > len(r.restored) || !r.restoredFrom.EqualVT(r.base) {
		return false
	}

	// Each position must record the same outcome of the same operation. An
	// adopted one shares its World with the restored position.
	redecided := false
	for i, pos := range r.positions {
		saved := r.restored[i]
		if !bytes.Equal(pos.op.Hash, saved.op.Hash) || pos.reason != saved.reason {
			return false
		}
		if pos.state != saved.state && !pos.state.EqualVT(saved.state) {
			return false
		}
		redecided = redecided || saved.redecide
	}
	return !redecided || len(r.positions) < len(r.restored)
}

// floorAfter returns the floor once the position at index, whose World is state,
// joins the replay without running. The saved cursor stores only its last World,
// so the ones before it are computed again before an operation runs on them. The
// last restored position may be one that leaves the World, such as an
// acknowledgment, and then has the stored World all the same.
func (r *spaceReplay) floorAfter(index int, state *InnerState) int {
	last := len(r.restored) - 1
	if index == last && refEqual(state.GetHeadRef().GetRootRef(), r.restored[last].state.GetHeadRef().GetRootRef()) {
		return index
	}
	return max(r.floor, index+1)
}

// noteCaughtUp logs, the first time the replay catches up, how many operations
// it adopted from the saved cursor and how many it ran.
func (r *spaceReplay) noteCaughtUp() {
	if r.caughtUp || r.a.opts.transient {
		return
	}
	r.caughtUp = true
	r.a.le.WithField("adopted", r.adopted).WithField("ran", r.ran).Info("space world replay caught up")
}

// run computes the position of op after the World before index. adopt, when
// set, is the World a local writer built on that World with op, which the
// position takes without running op again.
func (r *spaceReplay) run(ctx context.Context, index int, op *sobject.OrderedOperation, adopt *spacePosition) (spacePosition, error) {
	// The World before index may have left memory unstored. Only running an
	// operation reads its pages. The other outcomes compare and copy its
	// InnerState, which computing it again leaves the same.
	unstored := index != 0 && index <= r.floor
	prev, prevSeqno := r.stateBefore(index)
	pos := spacePosition{op: op, state: prev, seqno: prevSeqno, reason: op.Refused}

	// An operation every member refuses, or an acknowledgment, leaves the
	// World, so its pages left memory where the World before it lost them.
	if op.Refused != "" || op.Data == nil {
		if unstored {
			r.floor = r.floorAfter(index, pos.state)
		}
		return pos, nil
	}

	// Take a local writer's World, or a saved position, built on this World.
	if adopt != nil {
		adopt.op = op
		return *adopt, nil
	}
	if saved := r.restoredAt(index, op, prev); saved != nil {
		r.floor = r.floorAfter(index, saved.state)
		if !r.caughtUp {
			r.adopted++
		}
		return *saved, nil
	}

	// Compute the World before index again when it left memory unstored, then
	// run the operation on it.
	if unstored {
		if err := r.recompute(ctx); err != nil {
			return spacePosition{}, err
		}
		pos.state, pos.seqno = r.stateBefore(index)
	}
	ctx, task := trace.NewTask(ctx, "space/world/replay/apply")
	defer task.End()
	if !r.caughtUp {
		r.ran++
	}
	return r.apply(ctx, pos, op)
}

// recompute runs every position below the floor again from base, after their
// Worlds left memory unstored, and then clears the floor. It never stops short
// of the floor: a position it skipped would read as computed with its pages
// gone.
func (r *spaceReplay) recompute(ctx context.Context) error {
	for i := range min(r.floor, len(r.positions)) {
		state, seqno := r.stateBefore(i)
		pos, err := r.apply(ctx, spacePosition{op: r.positions[i].op, state: state, seqno: seqno}, r.positions[i].op)
		if err != nil {
			return err
		}
		r.positions[i] = pos
	}
	r.floor = 0
	return nil
}

// apply runs op on the World of pos and returns the position after it.
//
// Invariants:
//   - Every replica decides an operation's position alike, from the
//     operation and the World before it alone. A refusal is such a decision.
//     A fact about this device, such as a handler it lacks or a body its
//     build cannot read, is not: apply returns an error for it, replay stops
//     before the operation with the World unchanged, and it applies no later
//     operation until that fact changes.
//   - An operation with a WorldOp field this build does not declare
//     (ErrUnreadableOp), beside a body or without one, is never refused,
//     passed or applied: a build that reads it may change the World there,
//     and every later operation is decided on the World after it. Only the
//     owner's skip, a config entry every replica reads, refuses it.
//   - Data that does not decode, a WorldOp with no body and no unknown field,
//     and a removed body read alike on every build, so apply refuses them.
//   - An operation with an ExpectedWrite applies only on a World whose
//     LastWrite of its author is the write it expects, and once applied it is
//     that LastWrite. Another author's operation never moves it, so a Merge
//     order that sorts a concurrent write ahead refuses nothing it applied.
//     ReplayExpectedWrite.tla checks this contract.
//   - An operation with BlockKeys moves the World's block key before its body
//     runs, from the operation and the World alone (see blockKeys).
func (r *spaceReplay) apply(ctx context.Context, pos spacePosition, op *sobject.OrderedOperation) (spacePosition, error) {
	// Refuse an acknowledgment's absence of data or a refusal outright.
	pos.op, pos.reason = op, op.Refused
	if op.Refused != "" || op.Data == nil {
		if op.Refused != "" {
			r.a.le.WithField("reason", reasonCode(op.Refused)).Debug("replay refuses an operation")
		}
		return pos, nil
	}

	// Decode the operation.
	wop := &WorldOp{}
	if err := wop.UnmarshalVT(op.Data); err != nil {
		pos.reason = "invalid operation data: " + err.Error()
		r.a.le.WithField("reason", reasonCode(pos.reason)).Debug("replay refuses an operation")
		return pos, nil
	}
	if reason, err := readUnknownFields(wop); err != nil || reason != "" {
		if reason != "" {
			pos.reason = reason
			r.a.le.WithField("reason", reasonCode(reason)).Debug("replay refuses an operation")
		}
		return pos, err
	}
	peerID, err := op.Inner.ParsePeerID()
	if err != nil {
		return pos, err
	}

	// Refuse a write built after a write of its author that did not apply,
	// before any handler reads it, so the refusal is a verdict on the World.
	author := op.Inner.GetPeerId()
	expected := wop.GetExpectedWrite()
	if !pos.state.expects(author, expected) {
		pos.reason = reasonExpectedWrite
		r.a.le.WithField("reason", reasonCode(pos.reason)).Debug("replay refuses an operation")
		return pos, nil
	}
	ctx = withReplay(withOperationAuthor(ctx, op.Author))

	// Move the World to the block keys the operation needs.
	keys := wop.GetBlockKeys()
	prev, reason, err := pos.state.withBlockKeys(keys, op, r.a.blockKeys.spaceID)
	if err != nil {
		return pos, err
	}
	if reason != "" {
		pos.reason = reason
		r.a.le.WithField("reason", reasonCode(reason)).Debug("replay refuses an operation")
		return pos, nil
	}

	// Apply it by type.
	var next *InnerState
	switch body := wop.GetBody().(type) {
	case *WorldOp_InitWorld:
		next, reason, err = r.applyInit(ctx, body.InitWorld, prev)
	case *WorldOp_ApplyTxOp:
		next, reason, err = r.applyTx(ctx, body.ApplyTxOp, prev, peerID)
		if err == nil && reason == "" {
			pos.payloads, pos.handlers, err = r.a.txPayloads(ctx, op.Hash, body.ApplyTxOp.GetTx())
		}
	case *WorldOp_SetRetainedRoot:
		next, reason = applySetRetainedRoot(body.SetRetainedRoot, prev)
	case *WorldOp_SetTransformConf:
		next, reason = applySetTransformConf(body.SetTransformConf, prev)
	case *WorldOp_GraphSettingsStep:
		next, reason, err = r.applyGraphSettingsStep(ctx, body.GraphSettingsStep, prev)
	case *WorldOp_Fence, *WorldOp_RootSet:
		next = prev
	default:
		// An operation may carry its block keys alone.
		switch {
		case keys == nil:
			reason = "empty operation"
		case prev.GetHeadRef().GetEmpty():
			reason = "world is not initialized"
		default:
			next = prev
		}
	}
	if err != nil {
		return pos, err
	}
	if pos.handlers == nil {
		// An operation without a transaction has no payloads.
		pos.handlers = newPayloadHandlers(nil)
	}

	// Record the outcome, and the seqno of a changed World.
	if reason != "" {
		pos.reason = reason
		r.a.le.WithField("op-type", opTypeOf(wop)).WithField("reason", reasonCode(reason)).Debug("replay refuses an operation")
		return pos, nil
	}
	if expected != nil {
		next = next.withLastWrite(&LastWrite{PeerId: author, OpHash: op.Hash})
	}
	before := pos.state
	pos.state = next
	if !next.GetHeadRef().EqualVT(before.GetHeadRef()) {
		if pos.seqno, err = r.seqno(ctx, next); err != nil {
			return pos, err
		}
	}
	return pos, nil
}

// applyInit initializes an empty World.
func (r *spaceReplay) applyInit(ctx context.Context, initOp *InitWorldOp, prev *InnerState) (*InnerState, string, error) {
	// Refuse to initialize a World twice, or with a transform that does not
	// authenticate.
	if !prev.GetHeadRef().GetEmpty() {
		return nil, "world is already initialized", nil
	}
	next, err := BuildInitialInnerState(initOp)
	if err != nil {
		return nil, "invalid world init: " + err.Error(), nil
	}

	// Its author picked the key, so no key epoch of this Space gave it. A key
	// that claims a late one would hold off every switch.
	if blockKeyEpoch(next.GetHeadRef().GetTransformConf(), r.a.blockKeys.spaceID) != 0 {
		return nil, "invalid world init: block key claims a key epoch", nil
	}

	// Write the World's root.
	rootRef, err := r.writeRoot(ctx, next.GetHeadRef().GetTransformConf(), initOp)
	if err != nil {
		return nil, "", err
	}
	next.GetHeadRef().RootRef = rootRef
	next.LastWrites = prev.GetLastWrites()
	return next, "", nil
}

// writeRoot writes the root of an empty World, in the format and with the
// changelog and graph settings initOp specifies, to the kept pages under the
// World's transform, and returns its reference.
func (r *spaceReplay) writeRoot(ctx context.Context, transformConf *block_transform.Config, initOp *InitWorldOp) (*block.BlockRef, error) {
	// Build the transformer of the World's transform.
	xfrm, err := r.a.cursors.Transformer(transformConf)
	if err != nil {
		return nil, err
	}

	// Write the root to the kept pages.
	btx, bcs := block.NewTransaction(r.store(), xfrm, nil, nil)
	bcs.SetBlock(initOp.NewRoot(), true)
	rootRef, _, err := btx.Write(ctx, true)
	return rootRef, err
}

// applyTx runs a World transaction as its signer on the World prev.
func (r *spaceReplay) applyTx(ctx context.Context, txOp *ApplyTxOp, prev *InnerState, peerID peer.ID) (*InnerState, string, error) {
	return r.commitOn(ctx, prev, "transaction apply failed", func(btx *world_block.EngineTx) (bool, error) {
		// Decode the transaction and run it as its signer.
		ttx, err := txOp.GetTx().LocateTx()
		if err != nil {
			return false, err
		}
		_, err = ttx.ExecuteTx(ctx, peerID, waitingLookup(r.a.lookupOp, btx), btx)
		return err == nil, err
	})
}

// applyGraphSettingsStep moves the World prev one step toward the step's
// target graph settings.
func (r *spaceReplay) applyGraphSettingsStep(ctx context.Context, stepOp *GraphSettingsStepOp, prev *InnerState) (*InnerState, string, error) {
	// Refuse a step on no World or out of bounds.
	if prev.GetHeadRef().GetEmpty() {
		return nil, "world is not initialized", nil
	}
	if err := validateGraphSettingsStep(stepOp.GetTarget(), int(stepOp.GetMax())); err != nil {
		return nil, err.Error(), nil
	}

	// Step the World.
	return r.commitOn(ctx, prev, "graph settings step failed", func(btx *world_block.EngineTx) (bool, error) {
		_, changed, err := btx.StepGraphSettings(ctx, stepOp.GetTarget(), int(stepOp.GetMax()))
		return changed, err
	})
}

// commitOn runs change on a write transaction of the replay engine at the
// World prev and commits it when change reports a change. It returns the World
// after the commit, or prev when nothing changed. A failure of change refuses
// the operation with a reason that starts with failed, but a canceled read, a
// missing block or a missing handler stops replay instead: none is a property
// of the operation, so refusing it would split replicas.
func (r *spaceReplay) commitOn(ctx context.Context, prev *InnerState, failed string, change func(*world_block.EngineTx) (bool, error)) (*InnerState, string, error) {
	// A change needs a World.
	if prev.GetHeadRef().GetEmpty() {
		return nil, "world is not initialized", nil
	}

	// Run the change on the World and commit it.
	var next *bucket.ObjectRef
	aerr := func() error {
		// A Space created with a seeded state specifies its World's
		// transform but no root, so its first change writes the root
		// every Space World starts with.
		head := prev.GetHeadRef()
		if head.GetRootRef().GetEmpty() {
			rootRef, err := r.writeRoot(ctx, head.GetTransformConf(), SpaceInitWorldOp())
			if err != nil {
				return err
			}
			head = head.CloneVT()
			head.RootRef = rootRef
		}

		// Open a writer on the World.
		btx, err := r.writer(ctx, head)
		if err != nil {
			return err
		}
		defer btx.Discard()

		// Change it, and commit a change.
		changed, err := change(btx)
		if err != nil || !changed {
			return err
		}
		next, err = btx.CommitBlockTransaction(ctx)
		return err
	}()

	// Stop for a gap, refuse a failed change, and keep an unchanged World.
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if isReplayGap(aerr) {
		return nil, "", aerr
	}
	if aerr != nil {
		// A root set on a moved root is a write that would have replaced
		// another writer's newer root, so name the object and both roots.
		var moved *world.ObjectRootMovedError
		if errors.As(aerr, &moved) {
			r.a.le.WithField("object-key", moved.Key).
				WithField("expected-root", moved.Expected.GetRootRef().MarshalString()).
				WithField("held-root", moved.Held.GetRootRef().MarshalString()).
				Warn("replay refuses a root set on a moved root")
		}
		return nil, failed + ": " + aerr.Error(), nil
	}
	if next == nil {
		return prev, "", nil
	}
	return r.advance(prev, next), "", nil
}

// advance returns prev with its head at next, without a bucket ID.
func (r *spaceReplay) advance(prev *InnerState, next *bucket.ObjectRef) *InnerState {
	out := prev.CloneVT()
	headRef := next.CloneVT()
	if headRef != nil {
		headRef.BucketId = ""
		out.HeadRefPresence = &InnerState_HeadRef{HeadRef: headRef}
	} else {
		out.HeadRefPresence = nil
	}
	return out
}

// writer opens a write transaction of the replay engine at head.
func (r *spaceReplay) writer(ctx context.Context, head *bucket.ObjectRef) (*world_block.EngineTx, error) {
	engine, err := r.bind(ctx, head)
	if err != nil {
		return nil, err
	}
	return engine.NewBlockEngineTransaction(ctx, true)
}

// seqno returns the World seqno at state.
func (r *spaceReplay) seqno(ctx context.Context, state *InnerState) (uint64, error) {
	if state.GetHeadRef().GetRootRef().GetEmpty() {
		return 0, nil
	}
	engine, err := r.bind(ctx, state.GetHeadRef())
	if err != nil {
		return 0, err
	}
	return engine.GetSeqno(ctx)
}

// bind returns the replay engine at head. An engine at another World with the
// same transforms moves to head, as after an adopted own candidate. An engine
// with other transforms, or one that cannot move, is rebuilt.
func (r *spaceReplay) bind(ctx context.Context, head *bucket.ObjectRef) (*world_block.Engine, error) {
	// Reuse the engine at head, or move it there.
	if r.engine != nil {
		ref := cursorcodec.Bind(head, r.a.bucketID)
		if r.engine.GetRootRef().EqualsRef(ref) {
			return r.engine, nil
		}
		if sameTransforms(r.bound, head) {
			err := r.engine.SetRootRef(ctx, ref)
			if err == nil {
				r.bound = head.CloneVT()
				return r.engine, nil
			}
			if ctx.Err() != nil {
				return nil, err
			}
		}
		r.close()
	}

	// Build an engine at head whose commits stay in memory.
	cursor, err := r.a.newCursor(ctx, r.store(), head)
	if err != nil {
		return nil, err
	}
	engine, err := world_block.NewEngine(ctx, r.a.le, cursor, r.a.lookupOp, nil, false, world_block.WithDeferredDurability())
	if err != nil {
		cursor.Release()
		return nil, err
	}
	r.engine, r.cursor, r.bound = engine, cursor, head.CloneVT()

	// Log the World's layout once per built engine, so the log tells which
	// Worlds still run an older format.
	built := r.a.le
	if format, ok := engine.GetFormat(); ok {
		built = built.WithField("world-format", format.String())
	}
	built.Info("space world engine built")
	return engine, nil
}

// close releases the replay engine.
func (r *spaceReplay) close() {
	if r.engine == nil {
		return
	}
	_ = r.engine.Close()
	r.cursor.Release()
	r.engine, r.cursor, r.bound = nil, nil, nil
}

// payloads returns the payload roots of the positions above the checkpoint.
func (r *spaceReplay) payloads() []*block.BlockRef {
	var out []*block.BlockRef
	for _, pos := range r.positions {
		out = append(out, pos.payloads...)
	}
	return out
}

// applySetRetainedRoot sets or releases one retained root of prev.
func applySetRetainedRoot(setOp *SetRetainedRootOp, prev *InnerState) (*InnerState, string) {
	// Check the name.
	if err := validateRetainedRootName(setOp.GetName()); err != nil {
		return nil, err.Error()
	}

	// Replace, add, or remove the entry, keeping the list sorted by name.
	roots := slices.Clone(prev.GetRetainedRoots())
	idx, found := slices.BinarySearchFunc(roots, setOp.GetName(), func(root *RetainedRoot, name string) int {
		return strings.Compare(root.GetName(), name)
	})
	switch {
	case setOp.GetRootRef().GetEmpty() && found:
		roots = slices.Delete(roots, idx, idx+1)
	case setOp.GetRootRef().GetEmpty():
	case found:
		roots[idx] = &RetainedRoot{Name: setOp.GetName(), RootRef: setOp.GetRootRef()}
	case len(roots) >= maxRetainedRoots:
		return nil, "too many retained roots"
	default:
		roots = slices.Insert(roots, idx, &RetainedRoot{Name: setOp.GetName(), RootRef: setOp.GetRootRef()})
	}

	// Accept it.
	next := prev.CloneVT()
	next.RetainedRoots = roots
	return next, ""
}

// applySetTransformConf changes the transform of the World prev.
func applySetTransformConf(setOp *SetTransformConfOp, prev *InnerState) (*InnerState, string) {
	// The World must exist and the new transform must read its blocks.
	if prev.GetHeadRef().GetEmpty() {
		return nil, "world is not initialized"
	}
	if err := validateTransformSuccessor(prev.GetHeadRef().GetTransformConf(), setOp.GetTransformConf()); err != nil {
		return nil, err.Error()
	}

	// Accept it.
	next := prev.CloneVT()
	next.GetHeadRef().TransformConf = setOp.GetTransformConf().CloneVT()
	return next, ""
}

// validateRetainedRootName checks a retained root name.
func validateRetainedRootName(name string) error {
	if name == "" || len(name) > maxRetainedRootNameLen {
		return errors.Errorf("retained root name must be 1 to %d bytes", maxRetainedRootNameLen)
	}
	return nil
}

// validateGraphSettingsStep checks a step's target and bound.
func validateGraphSettingsStep(target *world_block.GraphSettings, max int) error {
	if max < 1 || max > maxGraphSettingsStep {
		return errors.Errorf("graph settings step max must be 1 to %d", maxGraphSettingsStep)
	}
	return target.ValidateInitial()
}

// replayKey is the context key of the replay mark. Its type is unexported and
// spaceReplay.apply is the only caller of withReplay, so no plugin, handle or
// other package can mark a context.
type replayKey struct{}

// withReplay marks ctx as applying an operation from the Space's ordered log.
func withReplay(ctx context.Context) context.Context {
	return context.WithValue(ctx, replayKey{}, struct{}{})
}

// IsReplay reports whether ctx applies an operation the Space replays from its
// ordered log. Every transaction in the log was admitted by its author's own
// run, so a check that refuses at admission records on replay instead: a
// replay that refused what the author admitted would build another World.
func IsReplay(ctx context.Context) bool {
	return ctx.Value(replayKey{}) != nil
}

// withOperationAuthor binds the person a participant's operation runs as and
// whether the participant owns the Space.
func withOperationAuthor(ctx context.Context, participant *sobject.SOParticipantConfig) context.Context {
	// An operation without an author runs as no one.
	if participant == nil {
		return ctx
	}
	ctx = world.WithOperationPerson(ctx, operationPerson(participant))
	return world.WithOperationOwner(ctx, sobject.IsOwner(participant.GetRole()))
}

// operationPerson returns the person a participant's operations run as: its
// entity, or the device for a participant without one.
func operationPerson(participant *sobject.SOParticipantConfig) string {
	if person := participant.GetEntityId(); person != "" {
		return person
	}
	return participant.GetPeerId()
}

// opTypeOf returns the operation type of wop a log line records: the World or
// object operation type of a transaction that applies one, the transaction type
// of another transaction, or the kind of World operation.
func opTypeOf(wop *WorldOp) string {
	switch tx := wop.GetApplyTxOp().GetTx(); {
	case tx.GetTxApplyWorldOp().SizeVT() != 0:
		return tx.GetTxApplyWorldOp().GetOperationTypeId()
	case tx.GetTxApplyObjectOp().SizeVT() != 0:
		return tx.GetTxApplyObjectOp().GetOperationTypeId()
	case tx != nil:
		return tx.GetTxType().String()
	}
	switch wop.GetBody().(type) {
	case *WorldOp_InitWorld:
		return "init-world"
	case *WorldOp_SetRetainedRoot:
		return "set-retained-root"
	case *WorldOp_SetTransformConf:
		return "set-transform-conf"
	case *WorldOp_GraphSettingsStep:
		return "graph-settings-step"
	}
	if wop.GetBlockKeysPresence() != nil {
		return "block-keys"
	}
	return "unknown"
}

// reasonCode returns the fixed phrase a refusal reason of replay starts with,
// or "other" for any other reason, such as a validation error or a refusal
// another device recorded. A log line never carries the reason's text past
// the phrase, which may quote operation data.
func reasonCode(reason string) string {
	code, _, _ := strings.Cut(reason, ": ")
	switch code {
	case "world is already initialized",
		"invalid world init",
		"world is not initialized",
		"transaction apply failed",
		"graph settings step failed",
		"invalid operation data",
		"empty operation",
		"invalid block keys",
		reasonRemovedOp,
		"too many retained roots":
		return code
	}
	return "other"
}
