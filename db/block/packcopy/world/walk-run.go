package packcopy_world

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/packcopy"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/sirupsen/logrus"
)

// Walk reads every block reachable from a pinned World head through a source,
// many reads at a time. A block's type comes from its parent. A block read
// without its refs is decoded by its type for them and, with a Keep store,
// stored with them. The World's trees and their okra pages are read before
// object roots and bodies. The object types are listed between the two, from
// the graph the first stage kept. A hole is recorded and the walk goes on.
//
// With a StatePath, the walk saves its position every PersistEvery, when its
// phase changes and when Run returns: the pin, the phase, the counts, and every
// block it will read with its type and the block that referenced it. Every
// block reachable from the pin that the walk has not read is reachable from the
// saved blocks, since a block stays in flight until it has queued each of its
// children, so ResumeWalk continues from the last save, reading again at most
// what the walk read since the save. A type the save cannot record is not
// saved: the save keeps the path of blocks to it from the nearest block whose
// type the save records, and a resume reads that path again and decodes each
// block by its parent's type.
type Walk struct {
	// le logs the walk's progress.
	le *logrus.Entry
	// conf is the walk's config.
	conf WalkConfig
	// conc is the number of reads kept in flight.
	conc int
	// resume reads the frontier from the state file when Run starts.
	resume bool
	// reg maps the block types a save records to their constructors.
	reg map[string]block.Ctor
	// keeping counts the keeps running.
	keeping atomic.Int32
	// persisted, when set, is called after each save. Tests wait on this
	// call.
	persisted func()
	// persistMtx serializes the saves.
	persistMtx sync.Mutex

	// mtx guards the fields below it.
	mtx sync.Mutex
	// cond wakes workers waiting for a block to read.
	cond *sync.Cond
	// state is the saved header: the pin, the phase, the start and the
	// resumes. Its status is unset. status holds the counts.
	state *WalkState
	// typer types the blocks: the World's trees alone until the objects are
	// listed, then the objects' roots too.
	typer *Typer
	// stacks hold the blocks to read by stage, read last in first out.
	stacks [2][]walkItem
	// retry holds the failed reads for the next retry round.
	retry []walkItem
	// held holds the Objects reached before the listing.
	held []walkItem
	// flying holds the reads running by id.
	flying map[uint64]walkItem
	// nextID numbers the reads.
	nextID uint64
	// visited marks each block reached by this run.
	visited map[walkKey]uint8
	// visitedBefore counts the blocks earlier runs reached, less those this
	// run queued again from the saved position.
	visitedBefore uint64
	// inFlight counts the reads running by stage.
	inFlight [2]int
	// final marks the last retry round, whose failures are holes.
	final bool
	// status is the walk's progress.
	status *WalkStatus
	// rate holds recent samples of the read count, for the read rate.
	rate []walkSample
	// persistTook is how long the last save took.
	persistTook time.Duration
}

// Pin returns the World the walk reads.
func (w *Walk) Pin() *WalkPin {
	return w.state.GetPin()
}

// StartedAt returns when the walk first started, in Unix milliseconds.
func (w *Walk) StartedAt() int64 {
	return w.state.GetStartedAt()
}

// Snapshot returns a copy of the walk's progress.
func (w *Walk) Snapshot() *WalkStatus {
	// Copy the counts and add the queue sizes.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	st := w.status.CloneVT()
	st.Visited = w.visitedBefore + uint64(len(w.visited))
	st.Queued = uint64(len(w.stacks[0]) + len(w.stacks[1]) + len(w.held))
	st.InFlight = uint32(w.inFlight[0] + w.inFlight[1]) //nolint:gosec // bounded by conc.
	st.RetryPending = uint64(len(w.retry))

	// Rate the reads over the samples of the last ten seconds.
	now := time.Now()
	w.rate = append(w.rate, walkSample{at: now, reads: st.Reads})
	for len(w.rate) > 2 && now.Sub(w.rate[1].at) > 10*time.Second {
		w.rate = w.rate[1:]
	}
	if first := w.rate[0]; now.Sub(first.at) > 0 && st.Reads > first.reads {
		st.BlocksPerSec = float64(st.Reads-first.reads) / now.Sub(first.at).Seconds()
	}
	return st
}

// Run walks until every block reachable from the pin is read, ctx ends or the
// gate fails. With a StatePath it saves the position as it goes and once more
// as it returns, whatever stopped the walk. A done walk saves its final counts
// with no frontier.
func (w *Walk) Run(ctx context.Context) error {
	// Type the World's trees, and the objects too when the listing ran.
	if err := w.retype(ctx, w.state.GetPhase() != WalkPhase_WALK_PHASE_WORLD); err != nil {
		return err
	}

	// Queue the saved frontier, or the pinned roots, and save the start.
	if w.resume {
		if err := w.load(ctx); err != nil {
			return errors.Wrap(err, "resume the saved walk")
		}
	} else {
		w.pushRoots()
	}
	if err := w.persist(); err != nil {
		return err
	}

	// Save the position as the walk goes, then once more where it stopped.
	stop := w.persistLoop(ctx)
	err := w.stages(ctx)
	stop()
	if perr := w.persist(); perr != nil && err == nil {
		err = perr
	}
	return err
}

// pushRoots queues the pinned roots so the first is read first.
func (w *Walk) pushRoots() {
	heads := w.state.GetPin().GetHeads()
	for _, head := range slices.Backward(heads) {
		root := head.GetRootRef()
		if root.GetEmpty() {
			continue
		}
		w.push(walkItem{ref: root, typ: w.typer.RootType(root), stage: walkStageWorld})
	}
}

// retype builds the typer of the pinned roots, listing the objects' types
// from the pinned head when listed is set.
func (w *Walk) retype(ctx context.Context, listed bool) error {
	// Build the typer, with the object types once listed.
	roots := RootTypes{}
	if listed {
		roots = w.conf.RootTypes
	}
	typer, err := New(ctx, w.le, w.conf.Store, w.heads(), roots)
	if err != nil {
		return errors.Wrap(err, "type the world")
	}

	// Type the next reads with it.
	w.mtx.Lock()
	w.typer = typer
	w.mtx.Unlock()
	return nil
}

// heads returns the pinned roots.
func (w *Walk) heads() []*bucket.ObjectRef {
	return w.state.GetPin().GetHeads()
}

// stages runs the stages the phase has left.
func (w *Walk) stages(ctx context.Context) error {
	// Settle the world stage, its failed reads included, before typing the
	// objects: the listing reads the graph through the store, so a subtree
	// left behind a failed read would be read there one page at a time.
	w.mtx.Lock()
	phase := w.state.GetPhase()
	w.mtx.Unlock()
	if phase == WalkPhase_WALK_PHASE_WORLD {
		if err := w.settle(ctx); err != nil {
			return err
		}
		if err := w.typeObjects(ctx); err != nil {
			return err
		}
		if err := w.persist(); err != nil {
			return err
		}
	}

	// Read the objects, then record the end.
	if err := w.settle(ctx); err != nil {
		return err
	}
	w.mtx.Lock()
	w.state.Phase = WalkPhase_WALK_PHASE_DONE
	w.status.Stage = "done"
	w.status.DoneAt = time.Now().UnixMilli()
	w.mtx.Unlock()
	return nil
}

// settle reads until the stacks drain, then tries the failed reads again, up
// to walkRetries rounds. The last round's failures are holes.
func (w *Walk) settle(ctx context.Context) error {
	w.mtx.Lock()
	w.final = false
	w.mtx.Unlock()
	for round := 0; ; round++ {
		// Read until the stacks drain.
		if err := w.drain(ctx); err != nil {
			return err
		}

		// Take the failed reads for another round, unless that was the last.
		w.mtx.Lock()
		if len(w.retry) == 0 || w.final {
			w.mtx.Unlock()
			return nil
		}
		w.status.Stage = "retry"
		w.final = round+1 >= walkRetries
		retry := w.retry
		w.retry = nil
		for _, it := range retry {
			w.stacks[it.stage] = append(w.stacks[it.stage], it)
		}
		w.status.Retried += uint64(len(retry))
		w.mtx.Unlock()

		// Wait before reading the failed blocks again. The blocks stay
		// queued, so a save meanwhile keeps them.
		t := time.NewTimer(walkRetryWait * time.Duration(round+1))
		select {
		case <-ctx.Done():
			t.Stop()
			return context.Cause(ctx)
		case <-t.C:
		}
	}
}

// typeObjects lists the World's object types and queues the Objects held
// back until then. The caller runs no workers.
func (w *Walk) typeObjects(ctx context.Context) error {
	// List the types from the pinned head.
	w.mtx.Lock()
	w.status.Stage = "types"
	w.mtx.Unlock()
	w.le.Info("World block walk: reading the object types")
	if err := w.retype(ctx, true); err != nil {
		return err
	}

	// Queue the held Objects for the objects stage.
	w.mtx.Lock()
	w.state.Phase = WalkPhase_WALK_PHASE_OBJECTS
	w.status.Stage = "objects"
	w.stacks[walkStageObjects] = append(w.stacks[walkStageObjects], w.held...)
	w.le.WithField("objects", len(w.held)).Info("World block walk: the objects are typed")
	w.held = nil
	w.mtx.Unlock()
	return nil
}

// drain runs the workers until the stacks are empty and no read runs.
func (w *Walk) drain(ctx context.Context) error {
	// Wake the workers when ctx ends.
	stop := context.AfterFunc(ctx, func() {
		w.mtx.Lock()
		w.cond.Broadcast()
		w.mtx.Unlock()
	})
	defer stop()

	// Run the workers.
	var wg sync.WaitGroup
	var gateErr atomic.Pointer[error]
	for range w.conc {
		wg.Go(func() {
			for n := 0; ; n++ {
				if w.conf.Gate != nil && n%walkAdmitEvery == 0 {
					if err := w.conf.Gate(ctx); err != nil {
						gateErr.CompareAndSwap(nil, &err)
						w.mtx.Lock()
						w.cond.Broadcast()
						w.mtx.Unlock()
						return
					}
				}
				id, it, ok := w.next(ctx, &gateErr)
				if !ok {
					return
				}
				w.done(id, it, !w.visit(ctx, it))
			}
		})
	}
	wg.Wait()

	// Report why the workers stopped.
	if errp := gateErr.Load(); errp != nil {
		return *errp
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return nil
}

// next pops the next block to read, the world stage first, waiting while
// reads run that may queue more. It reports false when the walk is drained,
// ctx ended or the gate failed.
func (w *Walk) next(ctx context.Context, gateErr *atomic.Pointer[error]) (uint64, walkItem, bool) {
	w.mtx.Lock()
	defer w.mtx.Unlock()
	for {
		if ctx.Err() != nil || gateErr.Load() != nil {
			return 0, walkItem{}, false
		}
		for stage := range w.stacks {
			s := w.stacks[stage]
			if n := len(s); n != 0 {
				it := s[n-1]
				s[n-1] = walkItem{}
				w.stacks[stage] = s[:n-1]
				w.inFlight[stage]++
				w.nextID++
				w.flying[w.nextID] = it
				return w.nextID, it, true
			}
		}
		if w.inFlight[0]+w.inFlight[1] == 0 {
			w.cond.Broadcast()
			return 0, walkItem{}, false
		}
		w.cond.Wait()
	}
}

// done ends a read, queueing its block again when requeue is set, and marks
// the end of the world stage the first time it drains.
func (w *Walk) done(id uint64, it walkItem, requeue bool) {
	// End the read, queueing its block again when asked.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	delete(w.flying, id)
	w.inFlight[it.stage]--
	if requeue {
		w.stacks[it.stage] = append(w.stacks[it.stage], it)
	}

	// Mark the end of the world stage, and wake the workers.
	if w.status.GetWorldDoneAt() == 0 && len(w.stacks[walkStageWorld]) == 0 && w.inFlight[walkStageWorld] == 0 && w.state.GetPhase() == WalkPhase_WALK_PHASE_WORLD {
		w.status.WorldDoneAt = time.Now().UnixMilli()
		if w.status.GetStage() == "world" {
			w.status.Stage = "objects"
		}
		w.le.WithFields(WalkFields(w.status)).Info("World block walk: the world stage is done")
	}
	w.cond.Broadcast()
}

// push queues it unless the walk reached it before. A block read untyped
// without its refs is queued again when a typed parent references the block.
// An Object reached before the listing waits for the listing.
func (w *Walk) push(it walkItem) {
	// Skip a block reached before, unless a typed parent now references a
	// block read untyped.
	k := keyOf(it.ref)
	w.mtx.Lock()
	defer w.mtx.Unlock()
	switch w.visited[k] {
	case walkSeen:
		return
	case walkUntyped:
		if it.typ == nil {
			return
		}
		w.status.Untyped--
	}

	// Queue it, or hold an Object for the listing.
	w.visited[k] = walkSeen
	if w.state.GetPhase() == WalkPhase_WALK_PHASE_WORLD && it.typ != nil && w.typer.Kind(it.typ) == KindObject {
		it.stage = walkStageObjects
		w.held = append(w.held, it)
		return
	}
	w.stacks[it.stage] = append(w.stacks[it.stage], it)
	w.cond.Signal()
}

// visit reads one block, counts it, and queues its children. It reports
// false when ctx ended before the block's children were queued, so the
// block goes back on its stack and a save keeps it.
func (w *Walk) visit(ctx context.Context, it walkItem) bool {
	// Read the block, bounding a read that waits on a slow source.
	rctx, cancel := context.WithTimeout(ctx, w.conf.ReadTimeout)
	stored, err := w.conf.Source.GetStoredBlock(rctx, it.ref)
	cancel()
	if ctx.Err() != nil {
		return false
	}
	switch {
	case errors.Is(err, block.ErrNotFound) || (err == nil && stored == nil):
		w.hole(it, HoleMissing, "")
		return true
	case err != nil:
		w.mtx.Lock()
		final := w.final
		if !final {
			w.retry = append(w.retry, it)
		}
		w.mtx.Unlock()
		if final {
			w.hole(it, HoleError, err.Error())
		}
		return true
	}

	// Learn the block's children: by its type when it has one, else from
	// the refs its store knows.
	w.mtx.Lock()
	typer := w.typer
	w.mtx.Unlock()
	kind := typer.Kind(it.typ)
	var dec packcopy.Decoded
	if it.typ != nil {
		typed, ok, derr := typer.Decode(ctx, it.typ, it.ref, stored.Data)
		switch {
		case derr == nil && ok:
			dec = typed
			if !stored.RefsSource.Recorded() && !w.keepDecoded(ctx, it, stored.Data, typed) {
				return false
			}
		case !stored.RefsSource.Recorded():
			w.count(it, kind, stored)
			reason := ""
			if derr != nil {
				reason = derr.Error()
			}
			w.hole(it, HoleUndecodable, reason)
			return true
		}
	} else if !stored.RefsSource.Recorded() {
		w.count(it, kind, stored)
		w.mtx.Lock()
		w.visited[keyOf(it.ref)] = walkUntyped
		w.mtx.Unlock()
		w.hole(it, HoleUntyped, "")
		return true
	}
	if stored.RefsSource.Recorded() {
		dec.Refs = mergeStoredRefs(dec.Refs, stored.Refs)
		if w.conf.KeepAll && !w.keepDecoded(ctx, it, stored.Data, dec) {
			return false
		}
	}
	w.count(it, kind, stored)

	// Queue the children. An object's root starts the objects stage.
	node := &walkNode{ref: it.ref, typ: it.typ, stage: it.stage}
	if !savableType(w.reg, it.typ) {
		node.parent = it.parent
	}
	for _, kid := range dec.Refs {
		if kid.Ref.GetEmpty() {
			continue
		}
		stage := it.stage
		kidKind := typer.Kind(kid.Type)
		if kidKind == KindObjectRoot {
			stage = walkStageObjects
		}
		w.push(walkItem{
			ref:       kid.Ref,
			parent:    node,
			typ:       kid.Type,
			stage:     stage,
			okraValue: treePageKind(kind) && !treePageKind(kidKind),
		})
	}
	return true
}

// count counts a block read by its kind.
func (w *Walk) count(it walkItem, kind string, stored *block.StoredBlock) {
	// Count the read and its bytes.
	w.mtx.Lock()
	defer w.mtx.Unlock()
	st := w.status
	st.Reads++
	st.Bytes += uint64(len(stored.Data))

	// Count it by its kind.
	switch kind {
	case KindOkraRoot, KindPageTreeRoot:
		st.OkraRoots++
	case KindOkraPage, KindPageTreePage:
		st.OkraPages++
	case KindObject:
		st.Objects++
	}
	if it.okraValue && !treePageKind(kind) {
		st.OkraValues++
	}
	if !stored.RefsSource.Recorded() {
		st.RefsUnknown++
	}
}

// keepDecoded stores a block read without its refs with the refs its type
// decoded, so the local store keeps it. It skips a block the World's packs
// hold, and defers one when every keep slot is busy, so the keeps take only
// the writer time the World leaves. It reports false when ctx ended before
// the keep finished, so the block is read again.
func (w *Walk) keepDecoded(ctx context.Context, it walkItem, data []byte, dec packcopy.Decoded) bool {
	// Keep nothing without a store.
	if w.conf.Keep == nil {
		return true
	}

	// Skip a block the World's packs hold. A failed lookup keeps the block.
	if w.conf.Locate != nil {
		held, err := w.conf.Locate(ctx, []*block.BlockRef{it.ref})
		if err == nil && len(held) == 1 && held[0] {
			w.mtx.Lock()
			w.status.KeepHeld++
			w.mtx.Unlock()
			return true
		}
	}

	// Take a keep slot, or leave the block for the next walk.
	if w.conf.KeepSlots > 0 {
		if w.keeping.Add(1) > w.conf.KeepSlots {
			w.keeping.Add(-1)
			w.mtx.Lock()
			w.status.KeepDeferred++
			w.mtx.Unlock()
			return true
		}
		defer w.keeping.Add(-1)
	}

	// Store the block with its decoded refs.
	err := w.conf.Keep.StoreDecodedRefs(ctx, block.IdentityRef(it.ref), data, dec.IdentityEdges())
	if err != nil && ctx.Err() != nil {
		return false
	}

	// Count the keep, logging a failure.
	w.mtx.Lock()
	if err != nil {
		w.status.KeepFailed++
	} else {
		w.status.KeptDecoded++
	}
	w.mtx.Unlock()
	if err != nil {
		w.le.WithError(err).WithField("ref", it.ref.MarshalString()).Debug("World block walk: store decoded refs")
	}
	return true
}

// hole records a block the walk could not read or learn the refs of.
func (w *Walk) hole(it walkItem, reason, detail string) {
	// Get the parent block's ref.
	var parent *block.BlockRef
	if it.parent != nil {
		parent = it.parent.ref
	}

	// Count it by its reason.
	w.mtx.Lock()
	st := w.status
	switch reason {
	case HoleMissing:
		st.Missing++
	case HoleError:
		st.Errors++
	case HoleUntyped:
		st.Untyped++
	case HoleUndecodable:
		st.Undecodable++
	}

	// List it in the status.
	text := reason + " " + it.ref.MarshalString()
	if parent != nil {
		text += " parent " + parent.MarshalString()
	}
	if detail != "" {
		text += ": " + detail
	}
	if len(st.FirstHoles) < walkFirstHoles {
		st.FirstHoles = append(st.FirstHoles, text)
	}
	w.mtx.Unlock()

	// Report it.
	if w.conf.Holes != nil {
		w.conf.Holes(WalkHole{Ref: it.ref, Parent: parent, Reason: reason, Detail: detail})
	}
}
