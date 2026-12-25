package kvtx

import (
	"context"
	"errors"
	"math"
	"sync"
	"sync/atomic"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
)

// frontProofLimit bounds the front blocks one ProveFront call reads, matching
// listRebuildBatch so each call flushes one full rebuild batch while still
// letting a collection loop return to live netting and frees between bursts.
const frontProofLimit = 4096

// frontWalkSliceBudget bounds how long one Stage 2 online front walk slice
// runs before flushing and yielding back to Collect for live netting and frees.
const frontWalkSliceBudget = 5 * time.Second

// frontWalkContinue is the non-nil FrontProof.Next sentinel signaling that
// Stage 2 online front walking has work pending.
var frontWalkContinue = []byte{1}

// frontProveIdleRecheck bounds how long an exhausted front proof stays idle
// when neither kindFront nor the registered provers change, so a Space that
// rotates its replay cursor key is picked up without spinning on unprovable
// front entries.
const frontProveIdleRecheck = block_gc.DefaultGrace

// frontAbsentWalkRest is how many times its own length a finished Stage 2 walk
// rests before another may look for the same absent blocks. Such a walk reads
// every Space again, and finds something new only if a peer now serves a block
// that none served before, so it takes at most a ninth of the time.
const frontAbsentWalkRest = 8

// frontAbsentTracked bounds the absent blocks a pass remembers. Past it, every
// absent block counts as one the last walk did not look for.
const frontAbsentTracked = 1 << 16

// frontAbsentSample bounds the absent blocks a pass names.
const frontAbsentSample = 8

// frontProvers holds the provers and fallback walkers of the Volume's settle
// front, where the next proof resumes, and its idle/exhausted state. Each
// registered opener builds a block_gc.ProveFunc for Stage 1 byte-proving, and
// each registered walk opener builds a resumable block_gc.FrontWalkFunc for
// Stage 2 typed graph walking when Stage 1 finishes a pass with zero progress
// while front entries remain.
//
// State machine:
//   - Stage 1 Scanning (len(walkPass) == 0, !exhausted): walks kindFront in
//     frontProofLimit slices, accumulating passProved and passFrontSeen.
//   - Stage 2 Walking (len(walkPass) > 0): runs registered FrontWalkFuncs in
//     frontWalkSliceBudget slices to prove non-AEAD blocks (unencrypted gzip
//     manifests/blobs, plain-proto root blocks, per-object transforms) and
//     demote typed held-only edges on format 13. A walk can take an hour on
//     a large Volume, and the flip waits on every front entry, so while
//     Stage 1 work is pending the walk alternates its slices with slices of
//     an interleaved Stage 1 pass held in pass and next. Stage 1 work is
//     pending while an interleaved pass is mid-flight, or once epoch or
//     proverRev moved since the latest Stage 1 pass began. An interleaved
//     pass proves what a Space key proves, as a main pass does, but leaves
//     the pass totals, the Stage 2 trigger, and idling to the main pass, and
//     the walk's end drops it.
//   - Idle (exhausted == true): entered once Stage 1 (and Stage 2 when front
//     entries remained) finishes with zero blocks proved and neither epoch nor
//     proverRev advanced since pass start. While idle, ProveFront returns a
//     zero result in O(1) until epoch advances, proverRev advances, or
//     frontProveIdleRecheck elapses on the Volume's clock.
//
// Locking: regMtx guards only registration map mutations (held for nanoseconds)
// so AddFrontProver, AddFrontWalker, and release never wait behind a running
// ProveFront slice serialized by runMtx.
type frontProvers struct {
	// epoch increments on every committed write that touches kindFront or moves
	// the generation, waking an idle front prover.
	epoch atomic.Uint64
	// proverRev increments on every AddFrontProver, AddFrontWalker, or release.
	proverRev atomic.Uint64
	// regMtx guards open and walkOpen for O(1) non-blocking registration.
	regMtx sync.Mutex
	// open are the registered Stage 1 byte-prover openers, by registration.
	open map[*frontOpener]struct{}
	// walkOpen are the registered Stage 2 graph-walker openers, by registration.
	walkOpen map[*frontWalkOpener]struct{}
	// runMtx serializes ProveFront executions and guards all pass fields below.
	runMtx sync.Mutex
	// pass are the Stage 1 provers of the pass in progress, built at its start.
	// While walkPass is non-empty the pass in progress is an interleaved one.
	pass []block_gc.ProveFunc
	// next is the front key the Stage 1 pass resumes at, nil at a pass's start.
	next []byte
	// stage1Epoch and stage1ProverRev snapshot epoch and proverRev at the
	// start of the latest Stage 1 pass, main or interleaved, so an active walk
	// starts an interleaved pass only after the front or the provers changed.
	stage1Epoch     uint64
	stage1ProverRev uint64
	// stage1Turn is set after each Stage 2 slice and cleared after each
	// interleaved Stage 1 slice, so neither stage starves the other.
	stage1Turn bool
	// walkPass are the active Stage 2 walkers remaining in the current pass.
	walkPass []block_gc.FrontWalkFunc
	// passEpoch and passProverRev snapshot epoch and proverRev at pass start.
	passEpoch     uint64
	passProverRev uint64
	// passProved accumulates Stage 1 proved blocks across the pass in progress.
	passProved uint64
	// passUnproved accumulates Stage 1 unproved stored blocks across the pass.
	passUnproved uint64
	// passFrontSeen accumulates Stage 1 front entries observed across the pass.
	passFrontSeen uint64
	// passMissing totals the entries of passFrontSeen whose blocks the Volume
	// does not store.
	passMissing block_gc.FrontMissing
	// passAbsent holds the key of each, up to frontAbsentTracked.
	passAbsent map[string]struct{}
	// passNewAbsent is set once the pass met an absent block that the latest
	// walk did not look for.
	passNewAbsent bool
	// walkProved accumulates Stage 2 proved blocks across the walk in progress.
	walkProved uint64
	// stage2Epoch starts at the pass epoch and advances only for the
	// walk's own pushes. Stage 1 still sees those pushes. Stage 2 sleeps
	// only after all walkers finish and no other input has changed.
	stage2Epoch     uint64
	stage2Done      bool
	stage2ProverRev uint64
	stage2At        time.Time
	// stage2Start is when the latest walk opened, on the Volume's clock.
	stage2Start time.Time
	// stage2Absent is passAbsent of the Stage 1 pass that opened that walk:
	// the absent blocks it looked for.
	stage2Absent map[string]struct{}
	// exhausted records that the last complete pass proved zero blocks while
	// neither epoch nor proverRev changed.
	exhausted bool
	// exhaustedEpoch and exhaustedProverRev record the state at exhaustion.
	exhaustedEpoch     uint64
	exhaustedProverRev uint64
	// exhaustedAt is the Volume clock time when the pass exhausted.
	exhaustedAt time.Time
	// stage2Active is true while a Stage 2 online front walk pass is mid-flight,
	// deferring NoteHeldDemoted until the pass ends so each slice's demotion
	// does not trigger an O(N*M) full unrefScan across all child lists.
	stage2Active atomic.Bool
	// pendingHeldDemoted records a held-edge demotion observed while
	// stage2Active was true, flushed to Collector.NoteHeldDemoted on pass end.
	pendingHeldDemoted atomic.Bool
	// statsPassActive, statsWalkers, and statsBacklog hold this Volume's
	// current contributions to stage2Counters gauges, guarded by runMtx.
	statsPassActive bool
	statsWalkers    int64
	statsBacklog    int64
}

// setStage2Gauges updates this Volume's exact contribution to process-wide
// Stage 2 gauges under runMtx so active counts never drift on errors or exits.
func (f *frontProvers) setStage2Gauges(active bool, walkers, backlog int64) {
	// Clamp negative inputs before computing gauge deltas.
	if walkers < 0 {
		walkers = 0
	}
	if backlog < 0 {
		backlog = 0
	}

	// Apply exact deltas to activePasses, remainingWalkers, and frontBacklog.
	if active != f.statsPassActive {
		if active {
			stage2Counters.activePasses.Add(1)
		} else {
			stage2Counters.activePasses.Add(-1)
		}
		f.statsPassActive = active
	}
	if delta := walkers - f.statsWalkers; delta != 0 {
		stage2Counters.remainingWalkers.Add(delta)
		f.statsWalkers = walkers
	}
	if delta := backlog - f.statsBacklog; delta != 0 {
		stage2Counters.frontBacklog.Add(delta)
		f.statsBacklog = backlog
	}
}

// finishStage2 ends the walk pass: it drops the walkers and any Stage 1 pass
// in progress, which only a reset or an interleaved pass leaves open here, so
// the next ProveFront starts a main pass. It then clears stage2Active, zeros
// this Volume's Stage 2 gauges, and flushes any deferred held-edge demotion
// wake.
func (f *frontProvers) finishStage2(collector *block_gc.Collector) {
	// Drop the walk and any Stage 1 pass so the next call starts afresh.
	f.walkPass, f.pass, f.next = nil, nil, nil

	// Clear gauges and active state before notifying the collector.
	f.setStage2Gauges(false, 0, 0)
	f.stage2Active.Store(false)
	if f.pendingHeldDemoted.Swap(false) && collector != nil {
		collector.NoteHeldDemoted()
	}
}

// noteFrontPush advances the front epoch so an idle prover wakes on the next
// collection pass.
func (f *frontProvers) noteFrontPush() {
	f.epoch.Add(1)
}

// snapshotOpeners returns a copy of the registered Stage 1 and Stage 2 openers
// without blocking on any active ProveFront run.
func (f *frontProvers) snapshotOpeners() ([]*frontOpener, []*frontWalkOpener) {
	// Copy both opener maps under the short registration lock.
	f.regMtx.Lock()
	defer f.regMtx.Unlock()
	openers := make([]*frontOpener, 0, len(f.open))
	for reg := range f.open {
		openers = append(openers, reg)
	}
	walkOpeners := make([]*frontWalkOpener, 0, len(f.walkOpen))
	for reg := range f.walkOpen {
		walkOpeners = append(walkOpeners, reg)
	}
	return openers, walkOpeners
}

// frontOpener is one registration of AddFrontProver.
type frontOpener struct {
	// open builds a prover for one pass over the front.
	open func(ctx context.Context) (block_gc.ProveFunc, error)
}

// frontWalkOpener is one registration of AddFrontWalker.
type frontWalkOpener struct {
	// open builds a resumable walker for one fallback pass over retained graphs.
	open func(ctx context.Context) (block_gc.FrontWalkFunc, error)
}

// AddFrontProver registers open, which builds a prover of the Volume's settle
// front for one pass over it, as block_gc.ProveFunc describes, and returns the
// func that releases it. Each pass opens every registered prover once and
// tries them in turn on each block, so a block a Space's key decodes is
// proven whichever Space registered first. A pass in progress keeps the
// provers it opened until it reaches the front's end.
func (v *Volume) AddFrontProver(open func(ctx context.Context) (block_gc.ProveFunc, error)) (release func()) {
	// Add the registration under regMtx and bump proverRev to wake idle passes.
	reg := &frontOpener{open: open}
	f := &v.fronts
	f.regMtx.Lock()
	if f.open == nil {
		f.open = make(map[*frontOpener]struct{})
	}
	f.open[reg] = struct{}{}
	f.regMtx.Unlock()
	f.proverRev.Add(1)

	// Return a release closure that unregisters reg without blocking on runs.
	return func() {
		// Remove reg under regMtx and advance proverRev.
		f.regMtx.Lock()
		delete(f.open, reg)
		f.regMtx.Unlock()
		f.proverRev.Add(1)
	}
}

// AddFrontWalker registers open, which builds a resumable online graph walker
// for Stage 2 fallback when Stage 1 byte-proving finishes a pass with zero
// progress while front entries remain, and returns the func that releases it.
func (v *Volume) AddFrontWalker(open func(ctx context.Context) (block_gc.FrontWalkFunc, error)) (release func()) {
	// Add the walker registration under regMtx and bump proverRev.
	reg := &frontWalkOpener{open: open}
	f := &v.fronts
	f.regMtx.Lock()
	if f.walkOpen == nil {
		f.walkOpen = make(map[*frontWalkOpener]struct{})
	}
	f.walkOpen[reg] = struct{}{}
	f.regMtx.Unlock()
	f.proverRev.Add(1)

	// Return a release closure that unregisters reg without blocking on runs.
	return func() {
		// Remove reg under regMtx and advance proverRev.
		f.regMtx.Lock()
		delete(f.walkOpen, reg)
		f.regMtx.Unlock()
		f.proverRev.Add(1)
	}
}

// openWalkPass opens all registered Stage 2 walkers into f.walkPass at now.
func (f *frontProvers) openWalkPass(ctx context.Context, walkOpeners []*frontWalkOpener, now time.Time) error {
	// Open every registered Stage 2 walker, clearing partial state on error.
	f.walkPass = f.walkPass[:0]
	f.walkProved = 0
	f.stage2Done = false
	f.stage2Epoch = f.passEpoch
	f.stage2Start, f.stage2Absent = now, f.passAbsent
	for _, reg := range walkOpeners {
		walk, err := reg.open(ctx)
		if err != nil {
			f.walkPass = nil
			f.setStage2Gauges(false, 0, 0)
			return err
		}
		if walk != nil {
			f.walkPass = append(f.walkPass, walk)
		}
	}

	// Publish active Stage 2 pass and estimated unproved front backlog gauges.
	// The walk takes the first slice after the Stage 1 pass that opened it.
	f.stage1Turn = false
	if len(f.walkPass) == 0 {
		f.setStage2Gauges(false, 0, 0)
		return nil
	}
	var backlog int64
	if f.passFrontSeen > f.passProved {
		backlog = clampInt64(f.passFrontSeen - f.passProved)
	}
	f.setStage2Gauges(true, int64(len(f.walkPass)), backlog)
	return nil
}

// clampInt64 converts a uint64 counter to int64, saturating at math.MaxInt64.
func clampInt64(v uint64) int64 {
	if v > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(v)
}

// noteWalkPushes discounts front epoch advances committed by the active walk
// so its own pushes do not immediately trigger another graph scan.
func (f *frontProvers) noteWalkPushes(pushes uint64) {
	f.stage2Epoch += pushes
}

// noteAbsent adds the absent blocks of one slice to the pass.
func (f *frontProvers) noteAbsent(refs []*block.BlockRef) {
	for _, ref := range refs {
		// Count the block and name the first few.
		f.passMissing.Count++
		if len(f.passMissing.Sample) < frontAbsentSample {
			f.passMissing.Sample = append(f.passMissing.Sample, ref)
		}

		// Remember it for the next walk, and tell whether the last one
		// looked for it.
		key := ref.MapKey()
		if _, walked := f.stage2Absent[key]; !walked {
			f.passNewAbsent = true
		}
		if len(f.passAbsent) < frontAbsentTracked {
			if f.passAbsent == nil {
				f.passAbsent = make(map[string]struct{})
			}
			f.passAbsent[key] = struct{}{}
		}
	}
}

// onlyAbsent reports whether the Stage 1 pass found entries and the Volume
// stores the block of none it left on the front.
func (f *frontProvers) onlyAbsent() bool {
	return f.passMissing.Count != 0 && f.passUnproved == 0
}

// stage2Wait is the least time from the end of one walk to the start of the
// next while the provers stand. It bounds the delay for changes without a
// front notification, such as a peer making missing bytes available. A walk
// that would look only for absent blocks the last one looked for also rests
// frontAbsentWalkRest times that walk's length.
func (f *frontProvers) stage2Wait() time.Duration {
	if !f.onlyAbsent() || f.passNewAbsent {
		return frontProveIdleRecheck
	}
	return max(frontProveIdleRecheck, frontAbsentWalkRest*f.stage2At.Sub(f.stage2Start))
}

// stage2Due reports whether a walk may open now. A front push opens one early
// only when the front holds a stored block Stage 1 could not prove, because
// live writes push entries many times a minute and a walk seldom helps an
// absent one. This only schedules work: every unverified entry, an absent one
// included, stays on the front and continues to block settlement.
func (f *frontProvers) stage2Due(now time.Time) bool {
	if !f.stage2Done || f.stage2ProverRev != f.passProverRev || now.Sub(f.stage2At) >= f.stage2Wait() {
		return true
	}
	return f.stage2Epoch != f.passEpoch && !f.onlyAbsent()
}

// markExhausted transitions f into idle if neither the front epoch nor the
// prover/walker registrations changed since pass start.
func (f *frontProvers) markExhausted(now time.Time) {
	if f.epoch.Load() == f.passEpoch && f.proverRev.Load() == f.passProverRev {
		f.exhausted = true
		f.exhaustedEpoch = f.passEpoch
		f.exhaustedProverRev = f.passProverRev
		f.exhaustedAt = now
		// A later byte check must not extend a sleeping walk's deadline.
		if !f.stage2Due(now) {
			if due := f.stage2At.Add(f.stage2Wait() - frontProveIdleRecheck); due.Before(now) {
				f.exhaustedAt = due
			}
		}
	}
}

// resetPass starts a main pass's bookkeeping at epoch and proverRev, which
// also mark the latest Stage 1 pass start for interleaving.
func (f *frontProvers) resetPass(epoch, proverRev uint64) {
	// Snapshot the pass start and zero the pass totals.
	f.passEpoch, f.passProverRev = epoch, proverRev
	f.stage1Epoch, f.stage1ProverRev = epoch, proverRev
	f.passProved, f.passUnproved, f.passFrontSeen = 0, 0, 0
	f.passMissing, f.passAbsent, f.passNewAbsent = block_gc.FrontMissing{}, nil, false
	f.walkProved = 0
	f.exhausted = false
}

// openInterleavedPass opens the Stage 1 provers for a pass during a walk when
// one is due: epoch or proverRev moved since the latest Stage 1 pass began.
// It reports whether any prover built, leaving the start unmarked on error.
func (f *frontProvers) openInterleavedPass(ctx context.Context, openers []*frontOpener, proverRev uint64) (bool, error) {
	// Skip when no prover is registered or nothing changed since the last pass.
	epoch := f.epoch.Load()
	if len(openers) == 0 || (epoch == f.stage1Epoch && proverRev == f.stage1ProverRev) {
		return false, nil
	}

	// Open the provers and mark the pass start.
	if err := f.openProvers(ctx, openers); err != nil {
		return false, err
	}
	f.stage1Epoch, f.stage1ProverRev = epoch, proverRev
	return len(f.pass) != 0, nil
}

// endWalkTurn records which stage ran a slice while the walk runs. After a
// Stage 2 slice the next call is Stage 1's turn, and after an interleaved
// Stage 1 slice it is Stage 2's, so neither stage starves the other.
func (f *frontProvers) endWalkTurn(stage1 bool) {
	f.stage1Turn = !stage1
}

// ProveFront proves up to frontProofLimit blocks of the settle front with the
// registered Stage 1 provers, or advances one bounded Stage 2 walk slice once
// Stage 1 completes a pass with zero progress while front entries remain.
// While the walk runs and Stage 1 work is pending, calls alternate between a
// walk slice and an interleaved Stage 1 slice, so an entry a Space key proves
// leaves the front without waiting for the walk to end. It
// returns a zero result when neither provers nor walkers are registered, when
// an adoption counts, when the old generation is not Open, or while idle after
// a full pass proved zero blocks and nothing changed on the front.
func (v *Volume) ProveFront(ctx context.Context) (block_gc.FrontProof, error) {
	// Serialize ProveFront runs and return early when no openers are registered.
	f := &v.fronts
	f.runMtx.Lock()
	defer f.runMtx.Unlock()

	// A registration racing the snapshot must wake the next pass.
	proverRev := f.proverRev.Load()
	openers, walkOpeners := f.snapshotOpeners()
	if !v.atomic || (len(openers) == 0 && len(walkOpeners) == 0) {
		f.exhausted = false
		f.finishStage2(v.collector)
		return block_gc.FrontProof{}, nil
	}

	// Stay idle after an exhausted pass until the front, the registered
	// provers/walkers, or the recheck interval changes.
	starting := f.next == nil && len(f.walkPass) == 0
	if starting {
		epoch := f.epoch.Load()
		if f.exhausted && f.exhaustedEpoch == epoch && f.exhaustedProverRev == proverRev && v.now().Sub(f.exhaustedAt) < frontProveIdleRecheck {
			return block_gc.FrontProof{}, nil
		}
		f.resetPass(epoch, proverRev)
	}

	// Open the rebuild, which refuses a Volume an adoption counts or the
	// settle flipped.
	rebuild, err := v.OpenListRebuild(ctx)
	if errors.Is(err, block_gc.ErrListRebuildAdopting) || errors.Is(err, block_gc.ErrListsVerified) {
		f.exhausted = false
		f.finishStage2(v.collector)
		return block_gc.FrontProof{}, nil
	}
	if err != nil {
		return block_gc.FrontProof{}, err
	}

	// Open Stage 1 provers at a pass's start, or fall straight through to
	// Stage 2 walkers if no Stage 1 prover builds and the front is non-empty.
	if starting {
		if err := f.startPass(ctx, rebuild, openers, walkOpeners, v.now()); err != nil {
			return block_gc.FrontProof{}, err
		}
		if len(f.pass) == 0 && len(f.walkPass) == 0 {
			f.markExhausted(v.now())
			return block_gc.FrontProof{}, nil
		}
	}

	// Stage 2: advance one bounded slice of the active online graph walk, or
	// on Stage 1's turn one slice of an interleaved pass when one is due.
	if len(f.walkPass) != 0 {
		// A resumed walk may have lost its last target between slices.
		// startPass already checked the front for a newly opened walk.
		if !starting {
			hasFront, err := rebuild.HasFront(ctx)
			if err != nil {
				return block_gc.FrontProof{}, err
			}
			if !hasFront {
				f.finishStage2(v.collector)
				return block_gc.FrontProof{}, nil
			}
		}
		if f.stage1Turn {
			res, ran, err := v.runInterleavedStage1Slice(ctx, rebuild, openers, proverRev)
			if ran || err != nil {
				f.endWalkTurn(true)
				return res, err
			}
		}
		f.endWalkTurn(false)
		return v.runStage2Slice(ctx, rebuild)
	}

	// Stage 1: prove one bounded slice of the settle front.
	return v.runStage1Slice(ctx, rebuild)
}

// startPass builds Stage 1 provers for a new pass, falling back to Stage 2
// walkers when no Stage 1 prover builds and kindFront is non-empty.
func (f *frontProvers) startPass(ctx context.Context, rebuild *block_gc.ListRebuild, openers []*frontOpener, walkOpeners []*frontWalkOpener, now time.Time) error {
	// Open every registered Stage 1 byte-prover.
	if err := f.openProvers(ctx, openers); err != nil {
		return err
	}
	if len(f.pass) != 0 || len(walkOpeners) == 0 || !f.stage2Due(now) {
		return nil
	}

	// Only open Stage 2 walkers when the settle front holds at least one entry.
	hasFront, err := rebuild.HasFront(ctx)
	if err != nil || !hasFront {
		return err
	}
	return f.openWalkPass(ctx, walkOpeners, now)
}

// runStage2Slice advances one bounded slice of the active Stage 2 walker pass.
func (v *Volume) runStage2Slice(ctx context.Context, rebuild *block_gc.ListRebuild) (block_gc.FrontProof, error) {
	// Step the current walker within frontWalkSliceBudget.
	f := &v.fronts
	f.stage2Active.Store(true)
	started := time.Now()
	res, err := f.walkPass[0](block.WithBackground(ctx), rebuild, frontWalkSliceBudget)

	// Record process-wide Stage 2 slice progress and duration counters.
	durUs := max(int64(0), time.Since(started).Microseconds())
	stage2Counters.slices.Add(1)
	stage2Counters.eligibleVisits.Add(res.Read)
	stage2Counters.provedBlocks.Add(res.Proved)
	stage2Counters.totalSliceDurationUs.Add(uint64(durUs))

	// Drop the pass and clear gauges on error so no stale frames survive.
	if err != nil {
		f.finishStage2(v.collector)
		return res, err
	}

	// Advance to the next walker or finish Stage 2 and record completion.
	if rebuild != nil {
		f.noteWalkPushes(rebuild.FrontPushes())
	}
	f.walkProved += res.Proved
	backlog := max(int64(0), f.statsBacklog-clampInt64(res.Proved))
	if res.Next == nil {
		f.walkPass = f.walkPass[1:]
		if len(f.walkPass) != 0 {
			res.Next = frontWalkContinue
			f.setStage2Gauges(true, int64(len(f.walkPass)), backlog)
		} else {
			f.finishStage2(v.collector)
			now := v.now()
			f.stage2Done = true
			f.stage2ProverRev = f.passProverRev
			f.stage2At = now
			if f.walkProved == 0 {
				f.markExhausted(now)
			}
		}
		return res, nil
	}

	// Keep active gauges updated while the current walker has more slices.
	f.setStage2Gauges(true, int64(len(f.walkPass)), backlog)
	return res, nil
}

// openProvers opens every registered Stage 1 byte-prover into f.pass, leaving
// f.pass empty on error.
func (f *frontProvers) openProvers(ctx context.Context, openers []*frontOpener) error {
	// Open each prover in registration order, skipping openers that build none.
	f.pass = f.pass[:0]
	for _, reg := range openers {
		prove, err := reg.open(ctx)
		if err != nil {
			f.pass = nil
			return err
		}
		if prove != nil {
			f.pass = append(f.pass, prove)
		}
	}
	return nil
}

// proveStage1Slice proves up to frontProofLimit blocks on kindFront from next
// with the pass's provers and advances next to where the pass resumes, nil at
// the front's end.
func (v *Volume) proveStage1Slice(ctx context.Context, rebuild *block_gc.ListRebuild) (block_gc.FrontProof, error) {
	// Try each opened Stage 1 prover in turn for each block in the slice.
	f := &v.fronts
	provers := f.pass
	prove := func(ctx context.Context, ref *block.BlockRef, data []byte, listed []*block.BlockRef, hasList bool) ([]*block.BlockRef, bool, error) {
		for _, p := range provers {
			refs, ok, err := p(ctx, ref, data, listed, hasList)
			if err != nil || ok {
				return refs, ok, err
			}
		}
		return nil, false, nil
	}
	res, err := rebuild.ProveFront(block.WithBackground(ctx), v, prove, f.next, frontProofLimit)
	if err != nil {
		return res, err
	}
	f.next = res.Next
	return res, nil
}

// runInterleavedStage1Slice proves one Stage 1 slice between Stage 2 slices
// and reports whether it ran. A pass is due while one is mid-flight, or when
// epoch or proverRev moved since the latest Stage 1 pass began; it does not
// run when none is due or no prover builds. Its result keeps Next set, as the
// walk still has work, and its end only drops the provers, so the walk keeps
// the Stage 2 trigger and idling to the main pass.
func (v *Volume) runInterleavedStage1Slice(
	ctx context.Context, rebuild *block_gc.ListRebuild, openers []*frontOpener, proverRev uint64,
) (block_gc.FrontProof, bool, error) {
	// Start a pass only after the front or the registered provers changed.
	f := &v.fronts
	if f.next == nil {
		ready, err := f.openInterleavedPass(ctx, openers, proverRev)
		if err != nil || !ready {
			return block_gc.FrontProof{}, false, err
		}
	}

	// Prove one slice, dropping the provers at the front's end.
	res, err := v.proveStage1Slice(ctx, rebuild)
	if err != nil {
		return res, true, err
	}
	if f.next == nil {
		f.pass = nil
	}
	res.Next = frontWalkContinue
	return res, true, nil
}

// runStage1Slice proves up to frontProofLimit blocks on kindFront and starts
// Stage 2 when unresolved entries dominate and a walk is due.
func (v *Volume) runStage1Slice(ctx context.Context, rebuild *block_gc.ListRebuild) (block_gc.FrontProof, error) {
	// Prove one slice of the main pass.
	f := &v.fronts
	res, err := v.proveStage1Slice(ctx, rebuild)
	if err != nil {
		return res, err
	}

	// Accumulate pass totals and either resume Stage 1, transition to Stage 2,
	// or enter idle exhaustion.
	f.passProved += res.Proved
	f.passUnproved += res.Unproved
	f.passFrontSeen += res.Read + res.Absent
	f.noteAbsent(res.AbsentRefs)
	if f.next != nil {
		return res, nil
	}
	f.pass = nil
	missing := f.passMissing
	res.Missing = &missing

	// Recheck the residual front cheaply even after a productive walk.
	now := v.now()
	_, walkOpeners := f.snapshotOpeners()
	wantStage2 := len(walkOpeners) != 0 && f.passFrontSeen != 0 && (f.passProved == 0 || f.passUnproved > f.passProved)
	if wantStage2 && f.stage2Due(now) {
		if err := f.openWalkPass(ctx, walkOpeners, now); err != nil {
			return res, err
		}
		if len(f.walkPass) != 0 {
			res.Next = frontWalkContinue
			return res, nil
		}
	}
	if f.passProved == 0 {
		f.markExhausted(now)
	}
	return res, nil
}
