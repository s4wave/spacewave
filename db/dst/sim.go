package dst

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"slices"
	"strconv"
	"time"

	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/s4db"
	"github.com/s4wave/spacewave/db/volume/device"
)

// BugInjection selects an optional deliberate defect injected into the
// simulator to prove that DST, -tags=dst_assert, and the everystate trace check catch
// real retention and durability bugs deterministically from a single seed.
type BugInjection int

const (
	// BugNone runs the honest production s4db + block_gc stack.
	BugNone BugInjection = iota
	// BugReclaimPinned deletes a pinned block's bytes and GC list during a run,
	// violating PinnedAlwaysLive / PinnedNeverReclaimed.
	BugReclaimPinned
	// BugDropDurableOnCrash reports an unflushed ordered block as durable before
	// an injected crash so power loss drops a block that was promised durable.
	BugDropDurableOnCrash
)

// SimConfig configures one single-seed deterministic simulation run.
type SimConfig struct {
	// Seed drives every PRNG decision, payload, fault injection, and power-loss tear.
	Seed uint64
	// Steps is the number of simulation steps to run (defaults to 60).
	Steps int
	// Grace is the virtual-clock GC grace period (defaults to 15 minutes).
	Grace time.Duration
	// Trace receives streaming JSONL states for the everystate trace check (optional).
	Trace io.Writer
	// InjectBug optionally injects a deliberate defect for replay-proof tests.
	InjectBug BugInjection
}

// simRunner holds the deterministic state of one RunSimulation invocation.
type simRunner struct {
	cfg      SimConfig
	rng      *rand.Rand
	clock    *VirtualClock
	dev      *FaultDevice
	db       *s4db.DB
	store    *s4dbGCStore
	col      *block_gc.Collector
	trace    *TraceWriter
	dbOpts   s4db.Options
	res      SimResult
	state    TraceState
	putEpoch uint64
	rootSeq  int
	knownID  map[int]*knownBlock
	knownK   map[string]*knownBlock
	roots    map[string]int
}

// dstDBFileName is the file name used inside FaultDevice.
const dstDBFileName = "dst-volume.s4wave"

// RunSimulation executes one reproducible single-seed deterministic simulation
// over production s4db.OpenDevice + block_gc.Land + block_gc.Collector +
// block_gc.Audit with virtual time, fault injection, power-loss recovery, and
// streaming JSONL trace emission matching DSTDurability.tla.
//
// Because db/dst makes zero edits to production db/s4db (whose Options.memtable
// field is unexported at default 64 MiB), this harness exercises single-chunk
// s4db WAL durability, ordered/durable commits, torn writes, ENOSPC, failed
// fsync, and full block_gc liveness/audit recovery; low-memtable flush/merge/clean
// rollover is exercised directly in db/s4db/device_test.go.
func RunSimulation(ctx context.Context, cfg SimConfig) (SimResult, error) {
	// Apply defaults and initialize isolated deterministic PRNGs, clock, and fault device.
	if cfg.Steps <= 0 {
		cfg.Steps = 60
	}
	if cfg.Grace <= 0 {
		cfg.Grace = block_gc.DefaultGrace
	}
	rng := rand.New(rand.NewPCG(cfg.Seed, 0x9e3779b97f4a7c15)) // #nosec G404 -- deterministic simulation PRNG
	devSeedLo, devSeedHi := rng.Uint64(), rng.Uint64()
	runner := &simRunner{
		cfg:     cfg,
		rng:     rng,
		clock:   NewVirtualClock(DefaultEpoch),
		dev:     NewFaultDevice(devSeedLo, devSeedHi),
		trace:   NewTraceWriter(cfg.Trace),
		dbOpts:  s4db.Options{CacheBytes: 4 << 20},
		res:     SimResult{Seed: cfg.Seed, FailureStep: -1},
		knownID: make(map[int]*knownBlock),
		knownK:  make(map[string]*knownBlock),
		roots:   make(map[string]int),
	}

	// Open the fresh database, adopt GC state, and emit the Init trace state.
	if err := runner.openFresh(ctx); err != nil {
		return runner.finish(err)
	}
	defer runner.closeDB()
	if err := runner.trace.Emit(runner.state); err != nil {
		return runner.finish(err)
	}

	// Execute deterministic workload and fault-injection steps.
	for step := 1; step <= cfg.Steps; step++ {
		if err := runner.runStep(ctx, step); err != nil {
			runner.res.FailureStep = step
			return runner.finish(err)
		}
		runner.res.StepsCompleted = step
	}

	// Perform a final clean reopen and full GC audit before returning.
	if err := runner.cleanReopenAndVerify(ctx, cfg.Steps+1); err != nil {
		runner.res.FailureStep = cfg.Steps + 1
		return runner.finish(err)
	}
	return runner.finish(nil)
}

// openFresh opens s4db on the fault device and initializes adopted GC state.
func (r *simRunner) openFresh(ctx context.Context) error {
	// Open s4db and wire the GC store and virtual-clock collector.
	db, err := s4db.OpenDevice(ctx, r.dev, dstDBFileName, r.dbOpts)
	if err != nil {
		return fmt.Errorf("seed %d: open fresh s4db: %w", r.cfg.Seed, err)
	}
	r.bindDB(db)

	// Bootstrap the adopted, settled, frees-enabled GC liveness state.
	if err := r.store.InitAdopted(ctx); err != nil {
		return fmt.Errorf("seed %d: init adopted GC state: %w", r.cfg.Seed, err)
	}
	return nil
}

// bindDB attaches an open s4db handle to a fresh GC store and collector.
func (r *simRunner) bindDB(db *s4db.DB) {
	r.db = db
	r.store = newS4DBGCStore(db)
	r.col = block_gc.NewCollector(r.store, block_gc.CollectorOptions{
		Frees: true,
		Grace: r.cfg.Grace,
		Now:   r.clock.Now,
	})
}

// closeDB closes the active s4db handle if open.
func (r *simRunner) closeDB() {
	if r.db != nil {
		_ = r.db.Close()
		r.db = nil
		r.store = nil
		r.col = nil
	}
}

// finish finalizes statistics and returns the SimResult with err.
func (r *simRunner) finish(err error) (SimResult, error) {
	r.res.Faults = r.dev.Stats()
	r.res.TraceStates = r.trace.Count()
	if err != nil && r.res.FailureMessage == "" {
		r.res.FailureMessage = err.Error()
	}
	return r.res, err
}

// runStep selects and runs one deterministic operation for step.
func (r *simRunner) runStep(ctx context.Context, step int) error {
	// Trigger deliberate bug injections deterministically once state is populated.
	if r.cfg.InjectBug == BugReclaimPinned && len(r.state.Pinned) > 0 && step >= 6 {
		return r.stepInjectReclaimPinned(ctx, step)
	}
	if r.cfg.InjectBug == BugDropDurableOnCrash && step >= 6 {
		return r.stepInjectDropDurableOnCrash(ctx, step)
	}

	// Pick one weighted deterministic action from the seeded PRNG.
	roll := r.rng.IntN(100)
	switch {
	case roll < 22:
		return r.stepPut(ctx, step, false, true)
	case roll < 36:
		return r.stepPut(ctx, step, false, false)
	case roll < 52:
		return r.stepPut(ctx, step, true, r.rng.IntN(2) == 0)
	case roll < 62:
		return r.stepPinExisting(ctx, step, r.rng.IntN(2) == 0)
	case roll < 74:
		return r.stepUnpin(ctx, step, r.rng.IntN(2) == 0)
	case roll < 82:
		return r.stepFlush(ctx, step)
	case roll < 91:
		return r.stepCollectGC(ctx, step)
	default:
		return r.stepInjectFaultAndRecover(ctx, step)
	}
}

// stepPut creates a fresh content-addressed block (optionally referencing an
// existing pinned child to test DAG retention) and lands it ordered or durably.
func (r *simRunner) stepPut(ctx context.Context, step int, ordered bool, pin bool) error {
	// Build the deterministic block payload and optional pinned child edge.
	kb, err := r.buildNextBlock(pin)
	if err != nil {
		return err
	}
	entry := &block.PutBatchEntry{
		Ref:       kb.Ref,
		Data:      kb.Payload,
		RefsKnown: true,
	}
	for _, childID := range kb.Children {
		entry.Refs = append(entry.Refs, r.knownID[childID].Ref)
	}

	// Prepare optional named root move when pinning this block.
	var moves []block_gc.BucketRoots
	if pin {
		r.rootSeq++
		rootName := "root-" + strconv.Itoa(r.rootSeq)
		moves = []block_gc.BucketRoots{{
			BucketID: dstBucketID,
			Roots:    []block.NamedRoot{{Name: rootName, Ref: kb.Ref}},
		}}
	}

	// Commit through production block_gc.Land on s4db.
	puts := block_gc.PutHold{Mode: block_gc.HeldOff}
	if err := r.store.LandTx(ctx, ordered, r.clock.Now(), []*block.PutBatchEntry{entry}, puts, moves...); err != nil {
		return fmt.Errorf("seed %d step %d: LandTx put block %d: %w", r.cfg.Seed, step, kb.ID, err)
	}
	r.res.BlocksCreated++

	// Advance abstract state from actual s4db inspection and emit trace state.
	r.state.Seq = kb.ID
	if err := r.syncObservedAndCheck(ctx, step, !ordered); err != nil {
		return err
	}
	return r.trace.Emit(r.state)
}

// stepPinExisting pins an existing live, unpinned block under a new named root.
func (r *simRunner) stepPinExisting(ctx context.Context, step int, ordered bool) error {
	// Find deterministic candidate blocks that are live and currently unpinned.
	candidates := diffInts(r.state.Live, r.state.Pinned)
	if len(candidates) == 0 {
		return nil
	}
	targetID := candidates[r.rng.IntN(len(candidates))]
	kb := r.knownID[targetID]

	// Move a fresh named root onto the target block.
	r.rootSeq++
	rootName := "root-" + strconv.Itoa(r.rootSeq)
	move := block_gc.BucketRoots{
		BucketID: dstBucketID,
		Roots:    []block.NamedRoot{{Name: rootName, Ref: kb.Ref}},
	}
	if err := r.store.LandTx(ctx, ordered, r.clock.Now(), nil, block_gc.PutHold{Mode: block_gc.HeldOff}, move); err != nil {
		return fmt.Errorf("seed %d step %d: LandTx pin block %d: %w", r.cfg.Seed, step, targetID, err)
	}

	// Refresh ground-truth state and emit the transition.
	if err := r.syncObservedAndCheck(ctx, step, !ordered); err != nil {
		return err
	}
	return r.trace.Emit(r.state)
}

// stepUnpin releases one deterministically selected named root.
func (r *simRunner) stepUnpin(ctx context.Context, step int, ordered bool) error {
	// Select a root in deterministic sorted order.
	if len(r.roots) == 0 {
		return nil
	}
	names := make([]string, 0, len(r.roots))
	for name := range r.roots {
		names = append(names, name)
	}
	slices.Sort(names)
	name := names[r.rng.IntN(len(names))]
	prevKB := r.knownID[r.roots[name]]

	// Release the root through production block_gc.Land.
	move := block_gc.BucketRoots{
		BucketID: dstBucketID,
		Roots:    []block.NamedRoot{{Name: name, Previous: prevKB.Ref}},
	}
	if err := r.store.LandTx(ctx, ordered, r.clock.Now(), nil, block_gc.PutHold{Mode: block_gc.HeldOff}, move); err != nil {
		return fmt.Errorf("seed %d step %d: LandTx unpin root %s: %w", r.cfg.Seed, step, name, err)
	}

	// Refresh ground-truth state and emit the transition.
	if err := r.syncObservedAndCheck(ctx, step, !ordered); err != nil {
		return err
	}
	return r.trace.Emit(r.state)
}

// stepFlush calls s4db.Sync to flush every pending ordered commit durably.
func (r *simRunner) stepFlush(ctx context.Context, step int) error {
	// Skip when durable state already matches the current live and pinned sets.
	if r.state.Durable == r.state.Seq &&
		slices.Equal(r.state.DurableBlocks, r.state.Live) &&
		slices.Equal(r.state.MustKeepPinned, r.state.Pinned) &&
		slices.Equal(r.state.MayBePinned, r.state.Pinned) {
		return nil
	}
	if err := r.db.Sync(ctx); err != nil {
		return fmt.Errorf("seed %d step %d: s4db Sync: %w", r.cfg.Seed, step, err)
	}
	if err := r.syncObservedAndCheck(ctx, step, true); err != nil {
		return err
	}
	return r.trace.Emit(r.state)
}

// stepCollectGC advances the virtual clock past Grace and runs Collector.Collect
// until quiescent, then verifies retention and runs production block_gc.Audit.
func (r *simRunner) stepCollectGC(ctx context.Context, step int) error {
	// Advance virtual clock beyond Grace so unpinned downs ripen for netting.
	r.clock.Advance(r.cfg.Grace + time.Second)
	prevLive := slices.Clone(r.state.Live)
	prevPinnedSet := makeIntSet(r.state.Pinned)

	// Drain production block_gc.Collector passes until quiescent.
	for range 64 {
		res, err := r.col.Collect(ctx)
		if err != nil {
			return fmt.Errorf("seed %d step %d: Collector.Collect: %w", r.cfg.Seed, step, err)
		}
		if !res.More {
			break
		}
	}

	// Inspect ground-truth s4db state and verify every pinned block survived GC.
	live, pinned, roots, err := r.store.InspectLiveAndPinned(ctx, r.knownID, r.knownK)
	if err != nil {
		return fmt.Errorf("seed %d step %d: inspect after GC: %w", r.cfg.Seed, step, err)
	}
	freed := diffInts(prevLive, live)
	for _, id := range freed {
		if _, wasPinned := prevPinnedSet[id]; wasPinned {
			return r.fail(step, "pinned-reclaimed", fmt.Sprintf("seed %d step %d: GC reclaimed pinned block %d", r.cfg.Seed, step, id))
		}
	}

	// Update state and emit a trace line when GC freed blocks or advanced durability.
	if err := r.recordGCObservation(ctx, step, live, pinned, roots, freed); err != nil {
		return err
	}

	// Run production block_gc.Audit to prove zero undercounts, holes, or unlisted orphans.
	return r.runAudit(ctx, step)
}

// recordGCObservation updates runner state from post-GC inspection and emits
// the corresponding CollectGC or Flush trace transition.
func (r *simRunner) recordGCObservation(
	ctx context.Context,
	step int,
	live []int,
	pinned []int,
	roots map[string]int,
	freed []int,
) error {
	// Update observed roots and live/pinned sets.
	r.roots = roots
	r.state.Live = live
	r.state.Pinned = pinned

	// Emit CollectGC when blocks were freed; otherwise flush any pending ordered commits.
	if len(freed) > 0 {
		r.state.Reclaimed = unionInts(r.state.Reclaimed, freed)
		r.res.BlocksReclaimed += len(freed)
		r.markDurable(live, pinned)
		if err := r.checkInvariants(step); err != nil {
			return err
		}
		return r.trace.Emit(r.state)
	}
	dirty := r.state.Durable < r.state.Seq ||
		!slices.Equal(r.state.DurableBlocks, live) ||
		!slices.Equal(r.state.MustKeepPinned, pinned) ||
		!slices.Equal(r.state.MayBePinned, pinned)
	if dirty {
		if err := r.db.Sync(ctx); err != nil {
			return fmt.Errorf("seed %d step %d: sync after quiescent GC: %w", r.cfg.Seed, step, err)
		}
		r.markDurable(live, pinned)
		if err := r.checkInvariants(step); err != nil {
			return err
		}
		return r.trace.Emit(r.state)
	}
	return nil
}

// stepInjectFaultAndRecover injects one deterministic data-bearing disk fault
// (CrashAfter, ENOSPC with torn prefix, or failed fsync with torn prefix)
// during either a commit or a GC sweep, seals the device crashed so closeDB
// never flushes pending writes, applies PowerLoss(rng), reopens s4db, and
// verifies complete durability, retention, and GC audit invariants.
func (r *simRunner) stepInjectFaultAndRecover(ctx context.Context, step int) error {
	// Choose fault class and whether to fault during a GC sweep or a commit.
	faultKind := r.rng.IntN(3)
	faultDuringGC := len(diffInts(r.state.Live, r.state.Pinned)) > 0 && r.rng.IntN(3) == 0

	// Arm the selected storage fault on real data-bearing writes.
	switch faultKind {
	case 0:
		r.dev.CrashAfter(r.rng.IntN(2))
	case 1:
		r.dev.ArmNoSpace(r.rng.IntN(2), true)
	default:
		r.dev.ArmFsyncDrop(0, true)
	}

	// Drive real s4db/GC operations and reject any non-fault error immediately.
	if faultDuringGC {
		if err := r.driveGCUnderFault(ctx, step); err != nil {
			return err
		}
	} else {
		if err := r.driveCommitUnderFault(ctx, step); err != nil {
			return err
		}
	}

	// Emit Crash, force the device crashed so closeDB cannot flush, and recover.
	r.state.Crashed = true
	r.state.GCInFlight = faultDuringGC
	if err := r.trace.Emit(r.state); err != nil {
		return err
	}
	r.dev.ForceCrashNow()
	r.closeDB()
	r.dev.PowerLoss(r.rng)
	return r.recoverAndVerify(ctx, step, faultDuringGC)
}

// driveGCUnderFault runs Collector.Collect while a fault is armed, failing
// immediately if an unexpected non-fault error surfaces.
func (r *simRunner) driveGCUnderFault(ctx context.Context, step int) error {
	// Advance past Grace and step Collector until the fault trips or work ends.
	r.clock.Advance(r.cfg.Grace + time.Second)
	for range 8 {
		res, err := r.col.Collect(ctx)
		if err != nil {
			if !isInjectedFault(err) {
				return fmt.Errorf("seed %d step %d: unexpected Collector error under fault: %w", r.cfg.Seed, step, err)
			}
			return nil
		}
		if !res.More {
			return nil
		}
	}
	return nil
}

// driveCommitUnderFault attempts a real LandTx write (ordered or durable) while
// a fault is armed, failing on any non-fault error and recording the candidate
// block so recovery can verify rollback or atomic persistence.
func (r *simRunner) driveCommitUnderFault(ctx context.Context, step int) error {
	// Attempt a new block commit while the fault is armed.
	pin := r.rng.IntN(2) == 0
	kb, err := r.buildNextBlock(pin)
	if err != nil {
		return err
	}
	entry := &block.PutBatchEntry{
		Ref:       kb.Ref,
		Data:      kb.Payload,
		RefsKnown: true,
	}
	for _, childID := range kb.Children {
		entry.Refs = append(entry.Refs, r.knownID[childID].Ref)
	}
	var moves []block_gc.BucketRoots
	if pin {
		r.rootSeq++
		moves = []block_gc.BucketRoots{{
			BucketID: dstBucketID,
			Roots:    []block.NamedRoot{{Name: "root-" + strconv.Itoa(r.rootSeq), Ref: kb.Ref}},
		}}
	}

	// Run the commit and fail immediately on any non-fault error.
	ordered := r.rng.IntN(2) == 0
	commitErr := r.store.LandTx(ctx, ordered, r.clock.Now(), []*block.PutBatchEntry{entry}, block_gc.PutHold{Mode: block_gc.HeldOff}, moves...)
	if commitErr != nil && !isInjectedFault(commitErr) {
		return fmt.Errorf("seed %d step %d: unexpected LandTx error under fault: %w", r.cfg.Seed, step, commitErr)
	}

	// Update volatile pre-crash state (unflushed when ordered or when fault tripped).
	r.res.BlocksCreated++
	r.state.Seq = kb.ID
	r.state.Live = unionInts(r.state.Live, []int{kb.ID})
	if pin {
		r.state.Pinned = unionInts(r.state.Pinned, []int{kb.ID})
		r.state.MayBePinned = unionInts(r.state.MayBePinned, []int{kb.ID})
	}
	if commitErr == nil && !ordered {
		r.markDurable(r.state.Live, r.state.Pinned)
	}

	// Record the pre-crash Put step and trigger a flushing Sync if still armed.
	if err := r.trace.Emit(r.state); err != nil {
		return err
	}
	if commitErr == nil {
		syncErr := r.db.Sync(ctx)
		if syncErr != nil && !isInjectedFault(syncErr) {
			return fmt.Errorf("seed %d step %d: unexpected Sync error under fault: %w", r.cfg.Seed, step, syncErr)
		}
		if syncErr == nil && ordered {
			r.markDurable(r.state.Live, r.state.Pinned)
			if err := r.trace.Emit(r.state); err != nil {
				return err
			}
		}
	}
	return nil
}

// recoverAndVerify reopens s4db after PowerLoss, inspects ground-truth blocks
// and roots, asserts durability and retention invariants, emits Recover, and
// runs production block_gc.Audit.
func (r *simRunner) recoverAndVerify(ctx context.Context, step int, gcInFlight bool) error {
	// Reopen s4db on the post-PowerLoss device image.
	db, err := s4db.OpenDevice(ctx, r.dev, dstDBFileName, r.dbOpts)
	if err != nil {
		return r.fail(step, "recover-open-failed", fmt.Sprintf("seed %d step %d: reopen s4db after PowerLoss: %v", r.cfg.Seed, step, err))
	}
	r.bindDB(db)
	r.res.Recoveries++

	// Read actual recovered live blocks and pinned roots from s4db.
	live, pinned, roots, err := r.store.InspectLiveAndPinned(ctx, r.knownID, r.knownK)
	if err != nil {
		return r.fail(step, "recover-corrupt", fmt.Sprintf("seed %d step %d: corrupt state after recovery: %v", r.cfg.Seed, step, err))
	}

	// Check whether any guaranteed durable block or durable pin disappeared.
	lostDurable, lostPin, illegalPin := r.findRecoveryLosses(live, pinned, gcInFlight)

	// Recompute recovered prefix sequence, drop rolled-back IDs, and emit Recover.
	r.applyRecoveredState(live, pinned, roots, gcInFlight)
	if err := r.trace.Emit(r.state); err != nil {
		return err
	}

	// Fail on any recovery loss or invariant breach before auditing GC metadata.
	if lostDurable != 0 {
		return r.fail(step, "durable-block-lost", fmt.Sprintf("seed %d step %d: durable block %d lost after crash recovery", r.cfg.Seed, step, lostDurable))
	}
	if lostPin != 0 {
		return r.fail(step, "durable-pin-lost", fmt.Sprintf("seed %d step %d: durably pinned block %d lost pin after recovery", r.cfg.Seed, step, lostPin))
	}
	if illegalPin != 0 {
		return r.fail(step, "illegal-pin-recovered", fmt.Sprintf("seed %d step %d: block %d pinned after recovery outside mayBePinned", r.cfg.Seed, step, illegalPin))
	}
	if err := r.checkInvariants(step); err != nil {
		return err
	}
	return r.runAudit(ctx, step)
}

// findRecoveryLosses checks recovered live and pinned sets against pre-crash
// durability and pin bounds using O(1) map lookups.
func (r *simRunner) findRecoveryLosses(live, pinned []int, gcInFlight bool) (int, int, int) {
	// Verify every guaranteed durable block survived crash recovery.
	mustSurvive := r.state.DurableBlocks
	if gcInFlight {
		mustSurvive = intersectInts(r.state.DurableBlocks, r.state.MustKeepPinned)
	}
	lostDurable := findMissingID(mustSurvive, live)

	// Verify mustKeepPinned <= recoveredPinned <= mayBePinned.
	lostPin := findMissingID(r.state.MustKeepPinned, pinned)
	illegalPin := findMissingID(pinned, r.state.MayBePinned)
	return lostDurable, lostPin, illegalPin
}

// applyRecoveredState updates runner metadata and TraceState from the recovered
// s4db prefix after PowerLoss.
func (r *simRunner) applyRecoveredState(live, pinned []int, roots map[string]int, gcInFlight bool) {
	// Compute the exact recovered prefix sequence and prune absent non-reclaimed IDs.
	recoveredSeq := r.state.Durable
	if len(live) > 0 && live[len(live)-1] > recoveredSeq {
		recoveredSeq = live[len(live)-1]
	}
	liveSet := makeIntSet(live)
	reclaimedSet := makeIntSet(r.state.Reclaimed)
	for id, kb := range r.knownID {
		_, isLive := liveSet[id]
		_, isReclaimed := reclaimedSet[id]
		if id > recoveredSeq || (gcInFlight && !isLive && !isReclaimed) {
			delete(r.knownID, id)
			delete(r.knownK, kb.Key)
		}
	}

	// Record any durable unpinned blocks freed by an interrupted GC sweep.
	if gcInFlight {
		reclaimedOnDisk := diffInts(r.state.DurableBlocks, live)
		r.state.Reclaimed = unionInts(r.state.Reclaimed, reclaimedOnDisk)
		r.res.BlocksReclaimed += len(reclaimedOnDisk)
	}

	// Publish the recovered durable state (OpenDevice flushes recovery durable).
	r.roots = roots
	r.state.Seq = recoveredSeq
	r.state.Live = live
	r.state.Pinned = pinned
	r.markDurable(live, pinned)
	r.state.Crashed = false
	r.state.GCInFlight = false
}

// cleanReopenAndVerify performs a graceful close and reopen at the end of a
// simulation run to prove zero data loss across clean restarts.
func (r *simRunner) cleanReopenAndVerify(ctx context.Context, step int) error {
	// Sync pending ordered commits and close the handle cleanly.
	if err := r.stepFlush(ctx, step); err != nil {
		return err
	}
	r.dev.DisarmFaults()
	if err := r.db.Close(); err != nil {
		return fmt.Errorf("seed %d: clean close s4db: %w", r.cfg.Seed, err)
	}
	r.db, r.store, r.col = nil, nil, nil

	// Reopen and attach the fresh handle.
	db, err := s4db.OpenDevice(ctx, r.dev, dstDBFileName, r.dbOpts)
	if err != nil {
		return fmt.Errorf("seed %d: clean reopen s4db: %w", r.cfg.Seed, err)
	}
	r.bindDB(db)

	// Assert exact live/pinned parity with pre-close durable state and run GC audit.
	live, pinned, _, err := r.store.InspectLiveAndPinned(ctx, r.knownID, r.knownK)
	if err != nil {
		return fmt.Errorf("seed %d: inspect after clean reopen: %w", r.cfg.Seed, err)
	}
	if !slices.Equal(live, r.state.DurableBlocks) || !slices.Equal(pinned, r.state.MustKeepPinned) {
		msg := fmt.Sprintf(
			"seed %d: clean reopen mismatch live=%v want=%v pinned=%v want=%v",
			r.cfg.Seed, live, r.state.DurableBlocks, pinned, r.state.MustKeepPinned,
		)
		return r.fail(step, "clean-reopen-mismatch", msg)
	}
	return r.runAudit(ctx, step)
}

// stepInjectReclaimPinned injects BugReclaimPinned by deleting a pinned block's
// bytes and GC list while leaving its pointing root intact, then emitting the
// resulting broken trace state.
func (r *simRunner) stepInjectReclaimPinned(ctx context.Context, step int) error {
	// Delete the first pinned block directly behind GC's back.
	victimID := r.state.Pinned[0]
	victim := r.knownID[victimID]
	if err := r.store.DeleteBlockLikeBuggyGC(ctx, victim.Ref); err != nil {
		return err
	}

	// Inspect the corrupted database state after deleting the pinned block.
	live, pinned, roots, err := r.store.InspectLiveAndPinned(ctx, r.knownID, r.knownK)
	if err != nil {
		return err
	}

	// Emit the broken state so the everystate trace check catches it alongside Go assertions.
	r.roots = roots
	r.state.Live = live
	r.state.Pinned = pinned
	r.state.Reclaimed = unionInts(r.state.Reclaimed, []int{victimID})
	r.markDurable(live, pinned)
	_ = r.trace.Emit(r.state)
	return r.checkInvariants(step)
}

// stepInjectDropDurableOnCrash injects BugDropDurableOnCrash by committing a
// block ordered without flushing, falsely marking it durable, sealing the
// device crashed before closeDB so the unflushed block never persists, and
// verifying that recovery + the everystate trace check catch the lost durable block.
func (r *simRunner) stepInjectDropDurableOnCrash(ctx context.Context, step int) error {
	// Flush prior state cleanly so only the injected ordered block is unflushed.
	if err := r.stepFlush(ctx, step); err != nil {
		return err
	}

	// Write a fresh block in an unflushed ordered commit.
	kb, err := r.buildNextBlock(true)
	if err != nil {
		return err
	}
	entry := &block.PutBatchEntry{Ref: kb.Ref, Data: kb.Payload, RefsKnown: true}
	r.rootSeq++
	move := block_gc.BucketRoots{
		BucketID: dstBucketID,
		Roots:    []block.NamedRoot{{Name: "root-" + strconv.Itoa(r.rootSeq), Ref: kb.Ref}},
	}
	if err := r.store.LandTx(ctx, true, r.clock.Now(), []*block.PutBatchEntry{entry}, block_gc.PutHold{Mode: block_gc.HeldOff}, move); err != nil {
		return err
	}

	// Falsely mark the unflushed commit durable before crashing without flush.
	r.state.Seq = kb.ID
	r.state.Live = unionInts(r.state.Live, []int{kb.ID})
	r.state.Pinned = unionInts(r.state.Pinned, []int{kb.ID})
	r.markDurable(r.state.Live, r.state.Pinned)
	_ = r.trace.Emit(r.state)

	// ForceCrashNow prevents closeDB from flushing kb, so PowerLoss genuinely drops kb.
	r.state.Crashed = true
	r.state.GCInFlight = false
	_ = r.trace.Emit(r.state)
	r.dev.ForceCrashNow()
	r.closeDB()
	r.dev.PowerLoss(r.rng)
	return r.recoverAndVerify(ctx, step, false)
}

// syncObservedAndCheck refreshes live/pinned/roots from the real s4db snapshot,
// updates durable markers or ordered pin bounds, and asserts all invariants.
func (r *simRunner) syncObservedAndCheck(ctx context.Context, step int, durable bool) error {
	// Read ground-truth state directly from s4db.
	live, pinned, roots, err := r.store.InspectLiveAndPinned(ctx, r.knownID, r.knownK)
	if err != nil {
		return fmt.Errorf("seed %d step %d: inspect s4db: %w", r.cfg.Seed, step, err)
	}

	// Update runner state and sound ordered/durable pin bounds.
	r.roots = roots
	r.state.Live = live
	r.state.Pinned = pinned
	if durable {
		r.markDurable(live, pinned)
	} else {
		r.state.MustKeepPinned = intersectInts(r.state.MustKeepPinned, pinned)
		r.state.MayBePinned = unionInts(r.state.MayBePinned, pinned)
	}
	return r.checkInvariants(step)
}

// markDurable advances Durable, DurableBlocks, MustKeepPinned, and MayBePinned
// to match the current committed sequence and live/pinned snapshots.
func (r *simRunner) markDurable(live, pinned []int) {
	r.state.Durable = r.state.Seq
	r.state.DurableBlocks = slices.Clone(live)
	r.state.MustKeepPinned = slices.Clone(pinned)
	r.state.MayBePinned = slices.Clone(pinned)
}

// checkInvariants evaluates every DSTDurability.tla safety invariant directly in
// Go and trips dst.Assert (which panics under -tags=dst_assert).
func (r *simRunner) checkInvariants(step int) error {
	// DurableMonotonic: durable <= seq.
	if r.state.Durable > r.state.Seq {
		return r.fail(step, "durable-monotonic", fmt.Sprintf("seed %d step %d: durable %d > seq %d", r.cfg.Seed, step, r.state.Durable, r.state.Seq))
	}

	// PinnedBounds: mustKeepPinned <= pinned <= mayBePinned.
	if id := findMissingID(r.state.MustKeepPinned, r.state.Pinned); id != 0 {
		return r.fail(step, "pin-bounds", fmt.Sprintf("seed %d step %d: mustKeepPinned block %d absent from pinned", r.cfg.Seed, step, id))
	}
	if id := findMissingID(r.state.Pinned, r.state.MayBePinned); id != 0 {
		return r.fail(step, "pin-bounds", fmt.Sprintf("seed %d step %d: pinned block %d absent from mayBePinned", r.cfg.Seed, step, id))
	}

	// PinnedAlwaysLive and PinnedNeverReclaimed.
	if id := findMissingID(r.state.Pinned, r.state.Live); id != 0 {
		return r.fail(step, "pinned-not-live", fmt.Sprintf("seed %d step %d: pinned block %d missing from live set %v", r.cfg.Seed, step, id, r.state.Live))
	}
	if id := findOverlapID(r.state.Pinned, r.state.Reclaimed); id != 0 {
		return r.fail(step, "pinned-reclaimed", fmt.Sprintf("seed %d step %d: pinned block %d appears in reclaimed set", r.cfg.Seed, step, id))
	}

	// ReclaimedDisjointLive and DurableBlocksSubsetLive.
	if id := findOverlapID(r.state.Reclaimed, r.state.Live); id != 0 {
		return r.fail(step, "reclaimed-live", fmt.Sprintf("seed %d step %d: reclaimed block %d still live", r.cfg.Seed, step, id))
	}
	if id := findMissingID(r.state.DurableBlocks, r.state.Live); id != 0 {
		return r.fail(step, "durable-block-lost", fmt.Sprintf("seed %d step %d: durable block %d missing from live set", r.cfg.Seed, step, id))
	}
	return nil
}

// runAudit runs production block_gc.Audit (read-only) and verifies zero
// live-queued blocks, zero undercounts, zero absent hole refs, and zero
// unlisted orphan blocks.
func (r *simRunner) runAudit(ctx context.Context, step int) error {
	// Execute a read-only production GC audit at the current virtual timestamp.
	audit, err := block_gc.Audit(ctx, r.store, r.clock.Now(), false)
	if err != nil {
		return fmt.Errorf("seed %d step %d: block_gc.Audit: %w", r.cfg.Seed, step, err)
	}
	r.res.AuditsRun++

	// Fail on any live-queued, undercounted, hole-ref, or unlisted-orphan finding.
	if audit.LiveQueued != 0 || audit.Undercount != 0 || len(audit.HoleRefs) != 0 || audit.Unlisted != 0 {
		return r.fail(step, "gc-audit-violation", fmt.Sprintf(
			"seed %d step %d: block_gc.Audit violation: LiveQueued=%d Undercount=%d HoleRefs=%d Unlisted=%d",
			r.cfg.Seed, step, audit.LiveQueued, audit.Undercount, len(audit.HoleRefs), audit.Unlisted,
		))
	}
	return nil
}

// fail records structured failure metadata, triggers Assert under -tags=dst_assert,
// and returns a descriptive error for non-assert builds.
func (r *simRunner) fail(step int, kind, msg string) error {
	// Record structured failure fields before firing compiled runtime assertions.
	r.res.FailureStep = step
	r.res.FailureKind = kind
	r.res.FailureMessage = msg

	// Panic under -tags=dst_assert and return the error under default builds.
	Assert(false, msg)
	return errors.New(msg)
}

// buildNextBlock allocates the next monotonic block ID (seq + 1) with a
// deterministic seeded payload (salted by putEpoch so retries after a crash
// rollback produce distinct content addresses) and optional child reference to
// an existing pinned block.
func (r *simRunner) buildNextBlock(pin bool) (*knownBlock, error) {
	// Assign ID = seq + 1 matching DSTDurability.tla's Put actions.
	id := r.state.Seq + 1
	r.putEpoch++

	// Generate deterministic seeded bytes ranging from inline to multi-KiB values.
	size := 64 + r.rng.IntN(4096)
	payload := make([]byte, size)
	binary.LittleEndian.PutUint64(payload[0:8], r.cfg.Seed)
	binary.LittleEndian.PutUint64(payload[8:16], uint64(id)) // #nosec G115 -- id is strictly positive
	binary.LittleEndian.PutUint64(payload[16:24], r.putEpoch)
	for i := 24; i+8 <= len(payload); i += 8 {
		binary.LittleEndian.PutUint64(payload[i:i+8], r.rng.Uint64())
	}

	// Optionally link one already-pinned child so GC tests transitive DAG pinning.
	var children []int
	if pin && len(r.state.Pinned) > 0 && r.rng.IntN(3) == 0 {
		childID := r.state.Pinned[r.rng.IntN(len(r.state.Pinned))]
		children = []int{childID}
	}

	// Content-address the block and register it in the known lookup tables.
	ref, err := block.BuildBlockRef(payload, nil)
	if err != nil {
		return nil, fmt.Errorf("seed %d: build block %d ref: %w", r.cfg.Seed, id, err)
	}
	kb := &knownBlock{
		ID:       id,
		Ref:      ref,
		Key:      string(block_gc.BlockKey(ref)),
		Payload:  payload,
		Children: children,
	}
	r.knownID[id] = kb
	r.knownK[kb.Key] = kb
	return kb, nil
}

// isInjectedFault reports whether err stems from an injected FaultDevice fault
// or s4db's expected fail-stop wrapping (kvtx.ErrFlushFailed).
func isInjectedFault(err error) bool {
	return errors.Is(err, ErrNoSpace) ||
		errors.Is(err, ErrFsyncDropped) ||
		errors.Is(err, device.ErrCrashed) ||
		errors.Is(err, kvtx.ErrFlushFailed)
}

// findMissingID returns the first ID in want that is absent from have, or 0.
func findMissingID(want, have []int) int {
	haveSet := makeIntSet(have)
	for _, id := range want {
		if _, ok := haveSet[id]; !ok {
			return id
		}
	}
	return 0
}

// findOverlapID returns the first ID present in both a and b, or 0.
func findOverlapID(a, b []int) int {
	bSet := makeIntSet(b)
	for _, id := range a {
		if _, ok := bSet[id]; ok {
			return id
		}
	}
	return 0
}

// makeIntSet builds a membership map from ids for O(1) lookups.
func makeIntSet(ids []int) map[int]struct{} {
	set := make(map[int]struct{}, len(ids))
	for _, x := range ids {
		set[x] = struct{}{}
	}
	return set
}

// diffInts returns sorted elements present in a and absent from b.
func diffInts(a, b []int) []int {
	bSet := makeIntSet(b)
	var out []int
	for _, x := range a {
		if _, ok := bSet[x]; !ok {
			out = append(out, x)
		}
	}
	return out
}

// intersectInts returns sorted elements present in both a and b.
func intersectInts(a, b []int) []int {
	bSet := makeIntSet(b)
	var out []int
	for _, x := range a {
		if _, ok := bSet[x]; ok {
			out = append(out, x)
		}
	}
	return out
}

// unionInts returns the sorted, deduplicated union of a and b.
func unionInts(a, b []int) []int {
	// Concatenate and sort both slices before compacting duplicates.
	out := make([]int, 0, len(a)+len(b))
	out = append(out, a...)
	out = append(out, b...)

	// Sort in place and deduplicate adjacent equal IDs.
	slices.Sort(out)
	return slices.Compact(out)
}
