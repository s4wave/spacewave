package flowgraph_run

import (
	"cmp"
	"context"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	identity_world "github.com/s4wave/spacewave/identity/world"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// Standing-run Forge Task pruning invariants (modeled in PruneHistory.tla):
//
//  1. Standing runs only: ordinary runs keep their complete Task history and
//     return ErrNotStandingRun. Missing runs return world.ErrObjectNotFound.
//  2. Monotonic Task identity: before any Task a<N> is deleted, a write
//     transaction commits FlowgraphRun.NextActivationSeq > max(existing N),
//     and each deletion write re-checks N < NextActivationSeq so newTaskName
//     never reuses a pruned Task key even after RepinStandingRun or ResumeRun
//     clears Step visits. Rollout requirement: upgrade all run-controller
//     peers to a revision that reads NextActivationSeq before enabling pruning
//     or running prune-history on a shared Space.
//  3. Live reference pinning: every Task or Failure object referenced by the
//     run's Activations, Activation Inputs, Activation Inbox, Arrivals,
//     ParentCallback, any active composite ChildRunKey, or any unsettled
//     StartChildRun child linked via PredActiveChildRun (recursively) is
//     pinned and skipped. Any error reading a nested child run fails closed.
//  4. Actor steering safety tail: actor runners call AckLiveInputs after
//     enqueueing a Task-output prompt into a running LlmSession. While any
//     active activation carries a nonempty ActorKey, effective retention is
//     clamped to at least minActorSteerRetain so recently routed Task outputs
//     cannot be deleted before the steered session reads them.
//  5. Settled worker drain: every Task, Pass, and Execution in the pruned
//     subtree must be complete, the Task must carry forge/retired, and zero
//     identity/world ObjectToKeypair edges may remain on any object in the
//     subtree.
//  6. Owned types and zero external graph references: Target and Failure
//     siblings must match their expected World types, and every incoming graph
//     quad targeting any object in {Task, Target, Failure, Passes...,
//     Executions...} must come from that owned subtree or the run's Job;
//     external references such as Forge cached-task edges pin the Task.
//  7. Bounded retention and atomic batching: the newest Retain sequence Tasks
//     stay untouched (checked in full per unlocked scan window and bounded to
//     O(1) boundary existence checks under each write transaction, stopping
//     immediately if the tail depletes), and each bounded batch deletes leaves
//     before Task (Executions -> Passes -> Failure -> Target -> Task) inside
//     one short write transaction. World objects referenced only by
//     WorldObjectSnapshot outputs are never deleted.
//  8. Runtime switch: Controller background pruning stays disabled by default
//     until PruneStandingTasksEnv is explicitly enabled; when enabled, it runs
//     at startup and asynchronously whenever standing activations advance by
//     defaultPruneTriggerStride (event-driven, no polling timer).

const (
	// PruneStandingTasksEnv enables background pruning of settled standing-run
	// Forge Tasks when set to "1", "true", "on", or "yes". Unset or any other
	// value keeps the legacy behavior of retaining all retired Tasks.
	PruneStandingTasksEnv = "SPACEWAVE_FLOWGRAPH_PRUNE_STANDING_TASKS"

	// DefaultPruneRetainTasks is the default number of newest sequence Tasks
	// preserved on a standing run when pruning older settled Tasks.
	DefaultPruneRetainTasks = 256

	// defaultPruneTriggerStride is the activation sequence delta between
	// event-driven background prune passes on a long-lived standing run.
	defaultPruneTriggerStride uint64 = DefaultPruneRetainTasks / 2

	// minActorSteerRetain is the minimum retention tail enforced while any
	// active activation has a nonempty ActorKey (covering steered live inputs
	// acknowledged before the actor session turn consumes them).
	minActorSteerRetain = 16

	// defaultPruneScanLimit caps how many older Tasks one read snapshot
	// inspects before yielding.
	defaultPruneScanLimit = 256

	// defaultPruneBatchLimit caps how many Task subtrees one write transaction
	// deletes so each commit stays brief.
	defaultPruneBatchLimit = 8
)

// ErrNotStandingRun reports that PruneStandingHistory was called on a run that
// is not a standing run.
var ErrNotStandingRun = errors.New("flowgraph run is not a standing run")

// PruneHistoryOptions configures PruneStandingHistory.
type PruneHistoryOptions struct {
	// Retain is the number of newest sequence activation Tasks (a<N>) to keep.
	// Negative values select DefaultPruneRetainTasks. Zero permits pruning
	// every eligible settled Task when no actor activation is running.
	Retain int
	// ScanLimit caps how many Tasks one read snapshot inspects before yielding.
	// Values <= 0 select defaultPruneScanLimit.
	ScanLimit int
	// BatchLimit caps how many Task subtrees one write transaction deletes.
	// Values <= 0 select defaultPruneBatchLimit.
	BatchLimit int
	// DryRun inspects eligibility and reports counts without modifying
	// FlowgraphRun.NextActivationSeq or deleting any World objects.
	DryRun bool
}

// PruneHistoryResult summarizes one PruneStandingHistory pass.
type PruneHistoryResult struct {
	// TotalTasks is the number of Tasks linked to the run's Job at scan start.
	TotalTasks int
	// EligibleTasks is the number of Tasks eligible for deletion (in DryRun) or
	// actually deleted (otherwise).
	EligibleTasks int
	// PrunedTasks is the number of Forge Tasks deleted (zero in DryRun).
	PrunedTasks int
	// PrunedObjects is the total World objects deleted across Task, Target,
	// Pass, Execution, and Failure objects (zero in DryRun).
	PrunedObjects int
	// SkippedPinned counts candidate Tasks skipped because the run or an active
	// child run still references the Task or its Failure object.
	SkippedPinned int
	// SkippedUnsettled counts candidate Tasks skipped because the Task, a Pass,
	// or an Execution is incomplete, unretired, or still carries keypair demand.
	SkippedUnsettled int
	// SkippedExternalRef counts candidate Tasks skipped because an external
	// object holds an incoming graph quad or an unexpected type occupies a
	// sibling key.
	SkippedExternalRef int
	// SkippedNonSequence counts Job Tasks whose key does not match a<N>.
	SkippedNonSequence int
	// WatermarkSeq is the run's durable FlowgraphRun.NextActivationSeq observed
	// or written during the pass.
	WatermarkSeq uint64
}

// pruneSkipKind classifies why a candidate Task was not pruned.
type pruneSkipKind int

const (
	pruneSkipNone pruneSkipKind = iota
	pruneSkipMissing
	pruneSkipPinned
	pruneSkipUnsettled
	pruneSkipExternalRef
)

// seqTask pairs a Job Task key with its parsed activation sequence number.
type seqTask struct {
	// key is the Task's World object key.
	key string
	// seq is the non-negative sequence number N parsed from <jobKey>/task/a<N>.
	seq uint64
}

// pinnedKeys holds World object keys currently referenced by a run or its
// active composite and dynamic child runs.
type pinnedKeys struct {
	// tasks holds referenced Forge Task keys.
	tasks map[string]bool
	// events holds referenced event World object keys (including failure records).
	events map[string]bool
	// hasActiveActor reports whether any visited run has an active ActorKey.
	hasActiveActor bool
}

// prunePlan lists the exact owned World objects to delete for one settled Task,
// ordered leaves first so no intermediate state exposes a parentless child.
type prunePlan struct {
	// taskKey is the Task's World object key.
	taskKey string
	// deleteKeys lists every owned object to delete, ending with taskKey.
	deleteKeys []string
}

// pruneStandingTasksEnabled reports whether the opt-in background pruning
// runtime switch is enabled in the process environment.
func pruneStandingTasksEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(PruneStandingTasksEnv))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

// readRunBody reads a FlowgraphRun body without decoding its pinned Flowgraph.
// The caller releases the returned ObjectState.
func readRunBody(ctx context.Context, ws world.WorldState, runKey string) (
	world.ObjectState,
	*s4wave_flowgraph.FlowgraphRun,
	error,
) {
	// Look up the run object.
	obj, found, err := ws.GetObject(ctx, runKey)
	if err != nil {
		return obj, nil, err
	}
	if !found {
		return obj, nil, world.ErrObjectNotFound
	}

	// Decode only the FlowgraphRun block.
	var run *s4wave_flowgraph.FlowgraphRun
	_, _, err = world.AccessObjectState(ctx, obj, false, func(cursor *block.Cursor) error {
		// Unmarshal the run block and reject an empty object.
		var err error
		run, err = s4wave_flowgraph.UnmarshalFlowgraphRun(ctx, cursor)
		if err != nil {
			return err
		}
		if run == nil {
			return errors.New("flowgraph run object is empty")
		}
		return nil
	})
	return obj, run, err
}

// PruneStandingHistory deletes settled, retired, unreferenced older Forge Task
// subtrees (Execution, Pass, optional Failure, Target, Task) of a standing
// FlowgraphRun while keeping the newest opts.Retain sequence Tasks intact.
// Every safety invariant is re-verified inside each short write transaction.
func PruneStandingHistory(
	ctx context.Context,
	engine world.Engine,
	runKey string,
	opts PruneHistoryOptions,
) (PruneHistoryResult, error) {
	// Normalize bounded scan, batch, and retention limits.
	var res PruneHistoryResult
	retain := opts.Retain
	if retain < 0 {
		retain = DefaultPruneRetainTasks
	}
	scanLimit := opts.ScanLimit
	if scanLimit <= 0 {
		scanLimit = defaultPruneScanLimit
	}
	batchLimit := opts.BatchLimit
	if batchLimit <= 0 {
		batchLimit = defaultPruneBatchLimit
	}

	// Snapshot the standing run, its Job key, and all linked Job Tasks.
	var (
		jobKey         string
		initialWater   uint64
		hasActiveActor bool
		taskKeys       []string
	)
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
		// Read the run body and require an active standing run.
		taskKeys = nil
		obj, run, err := readRunBody(ctx, snap, runKey)
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if !run.GetStanding() {
			return ErrNotStandingRun
		}
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED {
			return errors.Errorf("cannot prune cancelled run %q", runKey)
		}

		// Record the run's Job key, watermark, actor presence, and Job Task list.
		jobKey = run.GetJobKey()
		if jobKey == "" {
			jobKey = JobKey(runKey)
		}
		initialWater = run.GetNextActivationSeq()
		pins, err := collectPinnedKeys(ctx, snap, runKey, run, 0)
		if err != nil {
			return err
		}
		hasActiveActor = pins.hasActiveActor
		taskKeys, err = forge_job.ListJobTasks(ctx, snap, jobKey)
		return err
	})
	if err != nil {
		return res, err
	}

	// Enforce the actor steering safety floor when an actor activation is live,
	// then partition Job Tasks into canonical a<N> sequence Tasks and others.
	if hasActiveActor && retain < minActorSteerRetain {
		retain = minActorSteerRetain
	}
	res.TotalTasks = len(taskKeys)
	res.WatermarkSeq = initialWater
	seqTasks := make([]seqTask, 0, len(taskKeys))
	for _, key := range taskKeys {
		seq, ok := parseActivationTaskSeq(jobKey, key)
		if !ok {
			res.SkippedNonSequence++
			continue
		}
		seqTasks = append(seqTasks, seqTask{key: key, seq: seq})
	}
	if len(seqTasks) <= retain {
		return res, nil
	}

	// Sort sequence Tasks oldest first and keep the newest retain Tasks as tailKeys.
	slices.SortFunc(seqTasks, func(a, b seqTask) int {
		return cmp.Compare(a.seq, b.seq)
	})
	maxSeq := seqTasks[len(seqTasks)-1].seq
	split := len(seqTasks) - retain
	candidates := seqTasks[:split]
	tailKeys := make([]string, len(seqTasks)-split)
	for i, item := range seqTasks[split:] {
		tailKeys[i] = item.key
	}

	// Persist NextActivationSeq above every existing Task before any deletion.
	if !opts.DryRun && initialWater <= maxSeq {
		watermark, err := bumpNextActivationSeq(ctx, engine, runKey, maxSeq+1)
		if err != nil {
			return res, err
		}
		res.WatermarkSeq = watermark
	}

	// Scan up to scanLimit candidates per unlocked read snapshot, then commit
	// eligible candidates in short write transactions of at most batchLimit Tasks.
	for offset := 0; offset < len(candidates); {
		var (
			windowEligible []seqTask
			nextOffset     int
			windowPinned   int
			windowUnset    int
			windowExtRef   int
			tailDepleted   bool
		)
		err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
			// Reset window accumulators on retry.
			windowEligible = windowEligible[:0]
			nextOffset = offset
			windowPinned, windowUnset, windowExtRef = 0, 0, 0
			tailDepleted = false

			// Read the standing run and verify it has not been cancelled.
			obj, run, err := readRunBody(ctx, snap, runKey)
			world.ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			if !run.GetStanding() {
				return ErrNotStandingRun
			}
			if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED {
				return errors.Errorf("cannot prune cancelled run %q", runKey)
			}

			// Verify the full retention tail and collect live pins for this scan window.
			tailOk, err := tailObjectsExist(ctx, snap, tailKeys, retain)
			if err != nil {
				return err
			}
			if !tailOk {
				tailDepleted = true
				return nil
			}
			pins, err := collectPinnedKeys(ctx, snap, runKey, run, 0)
			if err != nil {
				return err
			}
			if pins.hasActiveActor && retain < minActorSteerRetain {
				tailDepleted = true
				return nil
			}

			// Inspect up to scanLimit older candidates outside the writer lock.
			scanned := 0
			for nextOffset < len(candidates) && scanned < scanLimit {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				cand := candidates[nextOffset]
				nextOffset++
				scanned++
				if !opts.DryRun && cand.seq >= run.GetNextActivationSeq() {
					windowUnset++
					continue
				}
				_, skip, err := inspectPruneCandidate(ctx, snap, jobKey, cand, pins)
				if err != nil {
					return err
				}
				switch skip {
				case pruneSkipNone:
					windowEligible = append(windowEligible, cand)
				case pruneSkipPinned:
					windowPinned++
				case pruneSkipUnsettled:
					windowUnset++
				case pruneSkipExternalRef:
					windowExtRef++
				}
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		if tailDepleted {
			break
		}
		offset = nextOffset
		res.SkippedPinned += windowPinned
		res.SkippedUnsettled += windowUnset
		res.SkippedExternalRef += windowExtRef
		if opts.DryRun {
			res.EligibleTasks += len(windowEligible)
			continue
		}

		// Commit this scan window's eligible Tasks in bounded write slices.
		for batchStart := 0; batchStart < len(windowEligible); batchStart += batchLimit {
			batch := windowEligible[batchStart:min(batchStart+batchLimit, len(windowEligible))]
			var (
				batchPrunedTasks   int
				batchPrunedObjects int
				batchPinned        int
				batchUnsettled     int
				batchExtRef        int
				batchWatermark     uint64
				batchTailDepleted  bool
			)
			err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
				// Reset per-attempt counters and re-verify standing run state under the lock.
				batchPrunedTasks, batchPrunedObjects = 0, 0
				batchPinned, batchUnsettled, batchExtRef = 0, 0, 0
				batchTailDepleted = false
				obj, run, err := readRunBody(ctx, tx, runKey)
				world.ReleaseObjectState(obj)
				if err != nil {
					return err
				}
				if !run.GetStanding() {
					return ErrNotStandingRun
				}
				if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED {
					return errors.Errorf("cannot prune cancelled run %q", runKey)
				}

				// Perform O(1) retention tail boundary checks and refresh live pins under the lock.
				batchWatermark = run.GetNextActivationSeq()
				tailOk, err := tailBoundsExist(ctx, tx, tailKeys)
				if err != nil {
					return err
				}
				if !tailOk {
					batchTailDepleted = true
					return nil
				}
				pins, err := collectPinnedKeys(ctx, tx, runKey, run, 0)
				if err != nil {
					return err
				}
				if pins.hasActiveActor && retain < minActorSteerRetain {
					batchTailDepleted = true
					return nil
				}

				// Re-check every candidate invariant and delete each approved subtree leaf first.
				for _, cand := range batch {
					if cand.seq >= run.GetNextActivationSeq() {
						batchUnsettled++
						continue
					}
					plan, skip, err := inspectPruneCandidate(ctx, tx, jobKey, cand, pins)
					if err != nil {
						return err
					}
					switch skip {
					case pruneSkipNone:
					case pruneSkipPinned:
						batchPinned++
						continue
					case pruneSkipUnsettled:
						batchUnsettled++
						continue
					case pruneSkipExternalRef:
						batchExtRef++
						continue
					default:
						continue
					}
					for _, delKey := range plan.deleteKeys {
						deleted, err := tx.DeleteObject(ctx, delKey)
						if err != nil {
							return err
						}
						if deleted {
							batchPrunedObjects++
						}
					}
					batchPrunedTasks++
				}
				return nil
			})
			if err != nil {
				return res, err
			}
			res.EligibleTasks += batchPrunedTasks
			res.PrunedTasks += batchPrunedTasks
			res.PrunedObjects += batchPrunedObjects
			res.SkippedPinned += batchPinned
			res.SkippedUnsettled += batchUnsettled
			res.SkippedExternalRef += batchExtRef
			if batchWatermark > res.WatermarkSeq {
				res.WatermarkSeq = batchWatermark
			}
			if batchTailDepleted {
				tailDepleted = true
				break
			}
		}
		if tailDepleted {
			break
		}
	}
	return res, nil
}

// runStandingPruneLoop runs the initial background prune pass and then listens
// for event-driven activation progress triggers when pruning is enabled.
func (c *Controller) runStandingPruneLoop(ctx context.Context) {
	// Exit immediately when the opt-in pruning switch is disabled.
	if !pruneStandingTasksEnabled() {
		return
	}

	// Run one startup pass, then wait for coalesced activation-stride triggers.
	c.pruneStandingHistory(ctx)
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.pruneCh:
			c.pruneStandingHistory(ctx)
		}
	}
}

// maybeTriggerStandingPrune schedules an asynchronous background prune pass
// whenever standing activations advance past defaultPruneTriggerStride.
func (c *Controller) maybeTriggerStandingPrune(nextSeq uint64) {
	// Skip when disabled or before crossing the retention and stride thresholds.
	if !pruneStandingTasksEnabled() || nextSeq <= DefaultPruneRetainTasks {
		return
	}
	if c.lastPruneTriggerSeq != 0 && nextSeq < c.lastPruneTriggerSeq+defaultPruneTriggerStride {
		return
	}

	// Coalesce into the buffered trigger channel without blocking processState.
	select {
	case c.pruneCh <- struct{}{}:
		c.lastPruneTriggerSeq = nextSeq
	default:
	}
}

// pruneStandingHistory runs one bounded settled-Task prune pass for a standing run.
func (c *Controller) pruneStandingHistory(ctx context.Context) {
	// Keep the legacy behavior unless the operator explicitly enables pruning.
	if !pruneStandingTasksEnabled() {
		return
	}

	// Prune settled Tasks beyond DefaultPruneRetainTasks and log any removals.
	started := time.Now()
	res, err := PruneStandingHistory(ctx, c.engine, c.conf.GetObjectKey(), PruneHistoryOptions{
		Retain: DefaultPruneRetainTasks,
	})
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, ErrNotStandingRun) && !errors.Is(err, world.ErrObjectNotFound) {
			c.le.WithError(err).Warn("flowgraph standing task history prune failed")
		}
		return
	}
	if res.PrunedTasks > 0 {
		c.le.WithField("pruned_tasks", res.PrunedTasks).
			WithField("pruned_objects", res.PrunedObjects).
			WithField("total_tasks", res.TotalTasks).
			WithField("skipped_pinned", res.SkippedPinned).
			WithField("skipped_unsettled", res.SkippedUnsettled).
			WithField("skipped_external_ref", res.SkippedExternalRef).
			WithField("watermark", res.WatermarkSeq).
			WithField("elapsed", time.Since(started)).
			Info("pruned historical completed flowgraph tasks")
	}
}

// bumpNextActivationSeq advances FlowgraphRun.NextActivationSeq to at least
// minSeq in one write transaction and returns the resulting watermark.
func bumpNextActivationSeq(ctx context.Context, engine world.Engine, runKey string, minSeq uint64) (uint64, error) {
	var watermark uint64
	err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
		// Read the run under the writer lock and skip writing if already high enough.
		obj, run, err := readRunBody(ctx, tx, runKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if !run.GetStanding() {
			return ErrNotStandingRun
		}
		if run.GetState() == s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_CANCELLED {
			return errors.Errorf("cannot prune cancelled run %q", runKey)
		}
		if run.GetNextActivationSeq() >= minSeq {
			watermark = run.GetNextActivationSeq()
			return nil
		}

		// Commit the raised monotonic watermark without touching other run fields.
		next := run.CloneVT()
		next.NextActivationSeq = minSeq
		_, _, err = world.AccessObjectState(ctx, obj, true, func(cursor *block.Cursor) error {
			cursor.SetBlock(next, true)
			return nil
		})
		if err != nil {
			return err
		}
		watermark = minSeq
		return nil
	})
	return watermark, err
}

// parseActivationTaskSeq extracts N from a canonical <jobKey>/task/a<N> key,
// rejecting math.MaxUint64 so NextActivationSeq = N+1 can never overflow.
func parseActivationTaskSeq(jobKey, taskKey string) (uint64, bool) {
	// Require the exact <jobKey>/task/a prefix.
	prefix := forge_job.NewJobTaskKey(jobKey, "a")
	suffix, ok := strings.CutPrefix(taskKey, prefix)
	if !ok || suffix == "" {
		return 0, false
	}

	// Parse canonical non-negative base-10 digits strictly below math.MaxUint64.
	seq, err := strconv.ParseUint(suffix, 10, 64)
	if err != nil || seq == math.MaxUint64 || strconv.FormatUint(seq, 10) != suffix {
		return 0, false
	}
	return seq, true
}

// tailObjectsExist verifies that at least retain newest tail Task objects still
// exist in ws (used during unlocked scan snapshots).
func tailObjectsExist(ctx context.Context, ws world.WorldState, tailKeys []string, retain int) (bool, error) {
	// Zero retention requires no tail objects.
	if retain <= 0 {
		return true, nil
	}

	// Count existing tail Tasks and return once retain have been confirmed.
	existing := 0
	for _, key := range tailKeys {
		found, err := ws.HasObject(ctx, key)
		if err != nil {
			return false, err
		}
		if found {
			existing++
			if existing >= retain {
				return true, nil
			}
		}
	}
	return false, nil
}

// tailBoundsExist performs an O(1) boundary check under the writer lock on the
// oldest and newest keys of tailKeys, catching concurrent oldest-first pruners
// without scaling writer-lock work with Retain.
func tailBoundsExist(ctx context.Context, ws world.WorldState, tailKeys []string) (bool, error) {
	// Empty tailKeys means Retain == 0.
	if len(tailKeys) == 0 {
		return true, nil
	}

	// Verify the oldest tail boundary and, when distinct, the newest tail key.
	found, err := ws.HasObject(ctx, tailKeys[0])
	if err != nil || !found {
		return found, err
	}
	if len(tailKeys) == 1 {
		return true, nil
	}
	return ws.HasObject(ctx, tailKeys[len(tailKeys)-1])
}

// collectPinnedKeys records every Task key and event World object key still
// referenced by run or any active composite or dynamic child run.
func collectPinnedKeys(
	ctx context.Context,
	ws world.WorldState,
	runKey string,
	run *s4wave_flowgraph.FlowgraphRun,
	depth int,
) (*pinnedKeys, error) {
	pins := &pinnedKeys{
		tasks:  make(map[string]bool),
		events: make(map[string]bool),
	}
	visited := map[string]bool{runKey: true}
	if err := addRunPinnedKeys(ctx, ws, runKey, run, depth, pins, visited); err != nil {
		return nil, err
	}
	return pins, nil
}

// addRunPinnedKeys appends all live Task and event references of run and its
// active composite and dynamic StartChildRun children into pins.
func addRunPinnedKeys(
	ctx context.Context,
	ws world.WorldState,
	runKey string,
	run *s4wave_flowgraph.FlowgraphRun,
	depth int,
	pins *pinnedKeys,
	visited map[string]bool,
) error {
	// Pin every Task output and event object queued in run.Arrivals or ParentCallback.
	for _, arrival := range run.GetArrivals() {
		addArrivalPinnedKeys(arrival, pins)
	}
	if parentTask := run.GetParentCallback().GetParentTaskKey(); parentTask != "" {
		pins.tasks[parentTask] = true
	}

	// Collect child runs from composite activations and pin every active activation.
	var childKeys []string
	for _, act := range run.GetActivations() {
		if !act.GetDone() && act.GetActorKey() != "" {
			pins.hasActiveActor = true
		}
		if taskKey := act.GetTaskKey(); taskKey != "" {
			pins.tasks[taskKey] = true
		}
		for _, in := range act.GetInputs() {
			addArrivalPinnedKeys(in, pins)
		}
		for _, live := range act.GetInbox() {
			addArrivalPinnedKeys(live.GetArrival(), pins)
		}
		if childKey := act.GetChildRunKey(); childKey != "" {
			childKeys = append(childKeys, childKey)
		}
	}

	// Also collect unsettled dynamic child runs linked via PredActiveChildRun.
	dynamicQuads, err := ws.LookupGraphQuads(ctx, newActiveChildRunQuad(runKey, ""), 0)
	if err != nil {
		return errors.Wrapf(err, "lookup active child runs of %q", runKey)
	}
	for _, q := range dynamicQuads {
		childKey, err := world.GraphValueToKey(q.GetObj())
		if err != nil {
			return errors.Wrapf(err, "decode active child run key of %q", runKey)
		}
		childKeys = append(childKeys, childKey)
	}

	// Recurse into each unique child run, failing closed on read or depth errors.
	for _, childKey := range childKeys {
		if visited[childKey] {
			continue
		}
		visited[childKey] = true
		if depth >= maxCompositeDepth {
			return errors.Errorf("child run nesting exceeded depth %d at %q", maxCompositeDepth, childKey)
		}
		childObj, childRun, err := readRunBody(ctx, ws, childKey)
		world.ReleaseObjectState(childObj)
		if err != nil {
			return errors.Wrapf(err, "read child run %q for prune pinning", childKey)
		}
		if err := addRunPinnedKeys(ctx, ws, childKey, childRun, depth+1, pins, visited); err != nil {
			return err
		}
	}
	return nil
}

// addArrivalPinnedKeys records a single FlowgraphArrival's Task or event pin.
func addArrivalPinnedKeys(arrival *s4wave_flowgraph.FlowgraphArrival, pins *pinnedKeys) {
	if taskKey := arrival.GetTaskOutput().GetTaskKey(); taskKey != "" {
		pins.tasks[taskKey] = true
	}
	if objKey := arrival.GetEvent().GetObjectKey(); objKey != "" {
		pins.events[objKey] = true
	}
}

// inspectPruneCandidate checks every safety invariant for cand in ws and
// returns either a leaf-first deletion plan or the reason the Task was skipped.
func inspectPruneCandidate(
	ctx context.Context,
	ws world.WorldState,
	jobKey string,
	cand seqTask,
	pins *pinnedKeys,
) (prunePlan, pruneSkipKind, error) {
	// Skip any Task directly referenced by the run or an active child run.
	var empty prunePlan
	if pins.tasks[cand.key] {
		return empty, pruneSkipPinned, nil
	}

	// Verify the Task exists and has completed.
	task, err := forge_task.LookupTaskBody(ctx, ws, cand.key)
	if errors.Is(err, world.ErrObjectNotFound) {
		return empty, pruneSkipMissing, nil
	}
	if err != nil {
		return empty, pruneSkipNone, err
	}
	if !task.IsComplete() {
		return empty, pruneSkipUnsettled, nil
	}

	// Require the forge/retired self edge and zero worker keypair links on the Task.
	retired, err := isTaskRetired(ctx, ws, cand.key)
	if err != nil {
		return empty, pruneSkipNone, err
	}
	if !retired {
		return empty, pruneSkipUnsettled, nil
	}
	hasKP, err := hasKeypairLinks(ctx, ws, cand.key)
	if err != nil {
		return empty, pruneSkipNone, err
	}
	if hasKP {
		return empty, pruneSkipUnsettled, nil
	}

	// Verify every Pass and Execution under the Task is complete and drained of
	// worker keypair demand.
	passes, err := forge_task.ListTaskPasses(ctx, ws, cand.key)
	if err != nil {
		return empty, pruneSkipNone, err
	}
	for _, passKey := range passes {
		pass, err := world.LookupObjectBody[forge_pass.Pass](ctx, ws, passKey)
		if err != nil {
			if errors.Is(err, world.ErrObjectNotFound) {
				return empty, pruneSkipUnsettled, nil
			}
			return empty, pruneSkipNone, err
		}
		if !pass.IsComplete() {
			return empty, pruneSkipUnsettled, nil
		}
		hasKP, err := hasKeypairLinks(ctx, ws, passKey)
		if err != nil {
			return empty, pruneSkipNone, err
		}
		if hasKP {
			return empty, pruneSkipUnsettled, nil
		}
	}
	executions, err := forge_pass.ListPassExecutions(ctx, ws, passes...)
	if err != nil {
		return empty, pruneSkipNone, err
	}
	for _, execKey := range executions {
		exec, err := world.LookupObjectBody[forge_execution.Execution](ctx, ws, execKey)
		if err != nil {
			if errors.Is(err, world.ErrObjectNotFound) {
				return empty, pruneSkipUnsettled, nil
			}
			return empty, pruneSkipNone, err
		}
		if !exec.IsComplete() {
			return empty, pruneSkipUnsettled, nil
		}
		hasKP, err := hasKeypairLinks(ctx, ws, execKey)
		if err != nil {
			return empty, pruneSkipNone, err
		}
		if hasKP {
			return empty, pruneSkipUnsettled, nil
		}
	}

	// Check the optional Target sibling and verify its World type.
	targetKey := forge_task.NewTargetKey(cand.key)
	hasTarget, targetMatch, err := hasOwnedSibling(ctx, ws, targetKey, forge_target.TargetTypeID)
	if err != nil {
		return empty, pruneSkipNone, err
	}
	if hasTarget && !targetMatch {
		return empty, pruneSkipExternalRef, nil
	}

	// Check the optional Failure sibling, verifying its type and pin status.
	failureKey := cand.key + "/failure"
	hasFailure, failureMatch, err := hasOwnedSibling(ctx, ws, failureKey, s4wave_flowgraph.FlowgraphFailureTypeID)
	if err != nil {
		return empty, pruneSkipNone, err
	}
	if hasFailure && !failureMatch {
		return empty, pruneSkipExternalRef, nil
	}
	if hasFailure && pins.events[failureKey] {
		return empty, pruneSkipPinned, nil
	}

	// Build the owned subtree in leaf-first deletion order.
	deleteKeys := make([]string, 0, len(executions)+len(passes)+3)
	deleteKeys = append(deleteKeys, executions...)
	deleteKeys = append(deleteKeys, passes...)
	if hasFailure {
		deleteKeys = append(deleteKeys, failureKey)
	}
	if hasTarget {
		deleteKeys = append(deleteKeys, targetKey)
	}
	deleteKeys = append(deleteKeys, cand.key)

	// Reject any incoming graph quad whose subject lies outside the subtree and Job.
	allowed := make(map[string]bool, len(deleteKeys)+1)
	allowed[jobKey] = true
	for _, key := range deleteKeys {
		allowed[key] = true
	}
	for _, key := range deleteKeys {
		ext, err := hasExternalIncomingQuad(ctx, ws, key, allowed)
		if err != nil {
			return empty, pruneSkipNone, err
		}
		if ext {
			return empty, pruneSkipExternalRef, nil
		}
	}
	return prunePlan{taskKey: cand.key, deleteKeys: deleteKeys}, pruneSkipNone, nil
}

// hasOwnedSibling reports whether key exists in ws and whether its World type
// matches wantType.
func hasOwnedSibling(ctx context.Context, ws world.WorldState, key, wantType string) (bool, bool, error) {
	// Skip absent sibling objects.
	found, err := ws.HasObject(ctx, key)
	if err != nil || !found {
		return found, false, err
	}

	// Require the sibling object's World type to match wantType.
	gotType, err := world_types.GetObjectType(ctx, ws, key)
	if err != nil {
		return true, false, err
	}
	return true, gotType == wantType, nil
}

// isTaskRetired reports whether taskKey carries the forge/retired self edge.
func isTaskRetired(ctx context.Context, ws world.WorldState, taskKey string) (bool, error) {
	quad := world.NewGraphQuadWithKeys(taskKey, forge_task.PredObjectRetired.String(), taskKey, "")
	links, err := ws.LookupGraphQuads(ctx, quad, 1)
	return len(links) != 0, err
}

// hasKeypairLinks reports whether objectKey still has any worker keypair link.
func hasKeypairLinks(ctx context.Context, ws world.WorldState, objectKey string) (bool, error) {
	links, err := ws.LookupGraphQuads(ctx, identity_world.NewObjectToKeypairQuad(objectKey, ""), 1)
	return len(links) != 0, err
}

// hasExternalIncomingQuad reports whether any graph quad pointing at objectKey
// originates from a subject outside allowed.
func hasExternalIncomingQuad(ctx context.Context, ws world.WorldState, objectKey string, allowed map[string]bool) (bool, error) {
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "", world.KeyToGraphValue(objectKey).String(), ""), 0)
	if err != nil {
		return false, err
	}
	for _, q := range quads {
		subjKey, err := world.GraphValueToKey(q.GetSubject())
		if err != nil || !allowed[subjKey] {
			return true, nil
		}
	}
	return false, nil
}
