package cluster_controller

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_allocation "github.com/s4wave/spacewave/forge/lib/git/allocation"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	identity_world "github.com/s4wave/spacewave/identity/world"
)

// Completed Forge Job pruning invariants (modeled in PruneJobs.tla):
//
//  1. Cluster-scoped and inactive only: PruneCompletedJobs inspects only Jobs
//     linked to clusterKey via PredClusterToJob that belong to no other Cluster
//     and carry zero PredClusterToActiveJob edges.
//  2. Complete and non-failed by default: the Job and every linked Task, Pass,
//     and Execution must be in COMPLETE state. By default (IncludeFailed=false),
//     any Job whose Result failed or whose Tasks include a failed result is
//     retained for debugging.
//  3. Recent retention tail and minimum age: completed Jobs are ordered oldest
//     first by creation timestamp and key. The newest Retain completed Jobs stay
//     untouched (verified in full for existence and Cluster membership during
//     each unlocked scan window and re-verified under each write transaction),
//     and any Job whose latest Job/Task/Pass/Execution activity is unset or
//     newer than MinAge is skipped.
//  4. Non-reactive and settled work: every Task Target must match the Task's
//     embedded Target snapshot (unless canceled) and neither the embedded nor
//     linked Target may declare WatchChanges inputs. Every Job-, Pass-, and
//     Execution-linked Git Allocation must be in CleanupState "released" with
//     its private Worktree and Workdir objects already removed.
//  5. External ownership preservation: any Job owned by an existing FlowgraphRun
//     sibling (key "<owner>/job" where "<owner>" exists), an existing non-Cluster
//     <parent> object, or an outgoing non-Forge ownership edge targeting an
//     existing World object (such as a live GLaDOS LlmSession or LlmTurn) is
//     pinned and skipped.
//  6. Zero external incoming graph references and leaf-first deletion: every
//     incoming graph quad targeting any object in {Executions, Passes, Targets,
//     Tasks, Allocations, Job} must originate inside that owned subtree (plus
//     clusterKey for Job). World objects named only inside WorldObjectSnapshot
//     values are never deleted. Each bounded write transaction re-verifies all
//     invariants under the World writer lock and deletes leaves before parents
//     (Executions -> Passes -> Targets -> Tasks -> Allocations -> Job).
//  7. Runtime switch: Controller background pruning stays disabled by default
//     until PruneCompletedJobsEnv is explicitly enabled; when enabled, it runs
//     once after active-Job backfill and asynchronously after each stride of
//     Job completions (event-driven, no polling timer).

const (
	// PruneCompletedJobsEnv enables background pruning of completed historical
	// Forge Jobs on a Cluster when set to "1", "true", "on", or "yes". Unset or
	// any other value preserves all completed Jobs.
	PruneCompletedJobsEnv = "SPACEWAVE_FORGE_PRUNE_COMPLETED_JOBS"

	// DefaultPruneRetainJobs is the default number of newest completed Jobs
	// preserved on a Cluster when pruning older completed Jobs.
	DefaultPruneRetainJobs = 128

	// DefaultPruneMinAge is the default minimum elapsed time since a Job's last
	// recorded activity before it becomes eligible for pruning.
	DefaultPruneMinAge = 24 * time.Hour

	// defaultPruneTriggerStride is the number of completed Jobs between
	// event-driven background prune passes on a Cluster.
	defaultPruneTriggerStride uint64 = DefaultPruneRetainJobs / 2

	// defaultPruneScanLimit caps how many Jobs one unlocked read snapshot
	// inspects before yielding.
	defaultPruneScanLimit = 128

	// defaultPruneBatchLimit caps how many Job subtrees one write transaction
	// deletes so each commit stays brief.
	defaultPruneBatchLimit = 4
)

// PruneJobsOptions configures PruneCompletedJobs.
type PruneJobsOptions struct {
	// Retain is the number of newest completed Jobs to keep on the Cluster.
	// Negative values select DefaultPruneRetainJobs. Zero allows pruning every
	// eligible completed Job that satisfies MinAge and all safety invariants.
	Retain int
	// MinAge is the minimum age since a Job's latest activity timestamp before
	// it is eligible for pruning. Negative values select DefaultPruneMinAge.
	// Zero disables the age floor.
	MinAge time.Duration
	// Now overrides the current time used for MinAge checks. Zero uses time.Now().
	Now time.Time
	// KeyPrefix optionally restricts pruning and retention ordering to Jobs
	// whose World object key starts with KeyPrefix (for example "forge/jobs/").
	KeyPrefix string
	// IncludeFailed allows pruning Jobs that completed with a failure result or
	// contain a failed Task. False retains failed Jobs for debugging.
	IncludeFailed bool
	// ScanLimit caps how many candidate Jobs one unlocked read snapshot
	// inspects before yielding. Values <= 0 select defaultPruneScanLimit.
	ScanLimit int
	// BatchLimit caps how many Job subtrees one write transaction deletes.
	// Values <= 0 select defaultPruneBatchLimit.
	BatchLimit int
	// DryRun inspects eligibility and reports counts without deleting any World
	// objects.
	DryRun bool
}

// jobSkipKind classifies why a candidate Job was not pruned.
type jobSkipKind int

const (
	jobSkipNone jobSkipKind = iota
	jobSkipMissing
	jobSkipActive
	jobSkipRecent
	jobSkipFailed
	jobSkipUnsettled
	jobSkipExternalRef
)

// timedJob pairs a completed Job key with its creation timestamp for oldest-first ordering.
type timedJob struct {
	// key is the Job's World object key.
	key string
	// createdAt is the Job's creation timestamp.
	createdAt time.Time
}

// jobPrunePlan lists the exact owned World objects to delete for one completed
// Job, ordered leaves first so no intermediate state exposes a parentless child.
type jobPrunePlan struct {
	// jobKey is the Job's World object key.
	jobKey string
	// deleteKeys lists every owned object to delete, ending with jobKey.
	deleteKeys []string
}

// pruneCompletedJobsEnabled reports whether the opt-in background Job pruning
// runtime switch is enabled in the process environment.
func pruneCompletedJobsEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(PruneCompletedJobsEnv))) {
	case "1", "true", "on", "yes":
		return true
	default:
		return false
	}
}

// PruneCompletedJobs deletes proven-completed, unreferenced historical Forge
// Job subtrees (Execution, Pass, Target, Task, released Allocation, Job) linked
// to clusterKey while keeping the newest opts.Retain completed Jobs, Jobs newer
// than opts.MinAge, and (by default) failed Jobs intact. Every safety invariant
// is re-verified inside each short write transaction.
func PruneCompletedJobs(
	ctx context.Context,
	engine world.Engine,
	clusterKey string,
	opts PruneJobsOptions,
) (PruneJobsResult, error) {
	// Normalize bounded retention and minimum-age options.
	var res PruneJobsResult
	retain := opts.Retain
	if retain < 0 {
		retain = DefaultPruneRetainJobs
	}
	minAge := opts.MinAge
	if minAge < 0 {
		minAge = DefaultPruneMinAge
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	// Normalize bounded scan and batch slice sizes.
	scanLimit := opts.ScanLimit
	if scanLimit <= 0 {
		scanLimit = defaultPruneScanLimit
	}
	batchLimit := opts.BatchLimit
	if batchLimit <= 0 {
		batchLimit = defaultPruneBatchLimit
	}

	// Snapshot the Cluster's linked and active Jobs in one read transaction.
	var inactiveKeys []string
	err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
		// Verify the Cluster exists and has its expected World type.
		inactiveKeys = inactiveKeys[:0]
		res.TotalJobs = 0
		res.SkippedActive = 0
		found, err := snap.HasObject(ctx, clusterKey)
		if err != nil {
			return err
		}
		if !found {
			return world.ErrObjectNotFound
		}
		if err := forge_cluster.CheckClusterType(ctx, snap, clusterKey); err != nil {
			return err
		}

		// Collect linked Jobs matching KeyPrefix and filter out active Jobs.
		linked, err := forge_cluster.ListClusterJobs(ctx, snap, clusterKey)
		if err != nil {
			return err
		}
		active, err := forge_cluster.ListClusterActiveJobs(ctx, snap, clusterKey)
		if err != nil {
			return err
		}
		activeSet := make(map[string]struct{}, len(active))
		for _, key := range active {
			activeSet[key] = struct{}{}
		}
		for _, key := range linked {
			if opts.KeyPrefix != "" && !strings.HasPrefix(key, opts.KeyPrefix) {
				continue
			}
			res.TotalJobs++
			if _, isActive := activeSet[key]; isActive {
				res.SkippedActive++
				continue
			}
			inactiveKeys = append(inactiveKeys, key)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	if len(inactiveKeys) == 0 {
		return res, nil
	}

	// Read inactive Job headers in bounded unlocked snapshots to order completed
	// Jobs oldest first without holding a long read transaction.
	completeJobs := make([]timedJob, 0, len(inactiveKeys))
	for start := 0; start < len(inactiveKeys); start += scanLimit {
		chunk := inactiveKeys[start:min(start+scanLimit, len(inactiveKeys))]
		var (
			chunkComplete  []timedJob
			chunkUnsettled int
		)
		err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
			// Reset per-attempt slice accumulators on retry.
			chunkComplete = chunkComplete[:0]
			chunkUnsettled = 0
			bodies, err := world.LookupObjectBodies[forge_job.Job](ctx, snap, chunk)
			if err != nil {
				return err
			}
			for _, item := range bodies {
				if !item.Exists {
					continue
				}
				if item.MissingRoot != nil || item.Body == nil || !item.Body.IsComplete() {
					chunkUnsettled++
					continue
				}
				var created time.Time
				if ts := item.Body.GetTimestamp(); ts != nil {
					created = ts.AsTime()
				}
				chunkComplete = append(chunkComplete, timedJob{
					key:       item.ObjectKey,
					createdAt: created,
				})
			}
			return nil
		})
		if err != nil {
			return res, err
		}
		completeJobs = append(completeJobs, chunkComplete...)
		res.SkippedUnsettled += chunkUnsettled
	}
	if len(completeJobs) <= retain {
		res.SkippedRecent += len(completeJobs)
		return res, nil
	}

	// Sort completed Jobs oldest first and preserve the newest retain Jobs.
	slices.SortFunc(completeJobs, func(a, b timedJob) int {
		if c := cmp.Compare(a.createdAt.UnixNano(), b.createdAt.UnixNano()); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})
	split := len(completeJobs) - retain
	candidates := completeJobs[:split]
	tailKeys := make([]string, len(completeJobs)-split)
	for i, item := range completeJobs[split:] {
		tailKeys[i] = item.key
	}
	res.SkippedRecent += len(tailKeys)

	// Scan candidates in bounded unlocked snapshots and commit eligible Job
	// deletions in short write transactions of at most batchLimit Jobs.
	for offset := 0; offset < len(candidates); {
		var (
			windowEligible  []timedJob
			nextOffset      int
			windowActive    int
			windowRecent    int
			windowFailed    int
			windowUnsettled int
			windowExtRef    int
			tailDepleted    bool
		)
		err := world.ExecTransaction(ctx, engine, false, func(ctx context.Context, snap world.WorldState) error {
			// Reset window accumulators on retry.
			windowEligible = windowEligible[:0]
			nextOffset = offset
			windowActive, windowRecent, windowFailed = 0, 0, 0
			windowUnsettled, windowExtRef = 0, 0
			tailDepleted = false

			// Confirm the Cluster and retention tail remain intact.
			if err := forge_cluster.CheckClusterType(ctx, snap, clusterKey); err != nil {
				return err
			}
			tailOk, err := tailJobsRetained(ctx, snap, clusterKey, tailKeys, retain)
			if err != nil {
				return err
			}
			if !tailOk {
				tailDepleted = true
				return nil
			}

			// Inspect up to scanLimit older candidates outside the writer lock.
			for scanned := 0; nextOffset < len(candidates) && scanned < scanLimit; scanned++ {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				cand := candidates[nextOffset]
				nextOffset++
				_, skip, err := inspectJobPruneCandidate(ctx, snap, clusterKey, cand.key, now, minAge, opts.IncludeFailed)
				if err != nil {
					return err
				}
				switch skip {
				case jobSkipNone:
					windowEligible = append(windowEligible, cand)
				case jobSkipActive:
					windowActive++
				case jobSkipRecent:
					windowRecent++
				case jobSkipFailed:
					windowFailed++
				case jobSkipUnsettled:
					windowUnsettled++
				case jobSkipExternalRef:
					windowExtRef++
				case jobSkipMissing:
					// Another pruner already deleted it.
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
		res.SkippedActive += windowActive
		res.SkippedRecent += windowRecent
		res.SkippedFailed += windowFailed
		res.SkippedUnsettled += windowUnsettled
		res.SkippedExternalRef += windowExtRef
		if opts.DryRun {
			res.EligibleJobs += len(windowEligible)
			continue
		}

		// Commit this scan window's eligible Jobs in bounded write slices.
		for batchStart := 0; batchStart < len(windowEligible); batchStart += batchLimit {
			batch := windowEligible[batchStart:min(batchStart+batchLimit, len(windowEligible))]
			var (
				batchPrunedJobs    int
				batchPrunedObjects int
				batchActive        int
				batchRecent        int
				batchFailed        int
				batchUnsettled     int
				batchExtRef        int
				batchTailDepleted  bool
			)
			err := world.ExecTransaction(ctx, engine, true, func(ctx context.Context, tx world.WorldState) error {
				// Reset per-attempt counters and re-verify Cluster and full retention tail under the lock.
				batchPrunedJobs, batchPrunedObjects = 0, 0
				batchActive, batchRecent, batchFailed = 0, 0, 0
				batchUnsettled, batchExtRef = 0, 0
				batchTailDepleted = false
				if err := forge_cluster.CheckClusterType(ctx, tx, clusterKey); err != nil {
					return err
				}
				tailOk, err := tailJobsRetained(ctx, tx, clusterKey, tailKeys, retain)
				if err != nil {
					return err
				}
				if !tailOk {
					batchTailDepleted = true
					return nil
				}

				// Re-verify every safety invariant under the lock and delete leaves first.
				for _, cand := range batch {
					plan, skip, err := inspectJobPruneCandidate(ctx, tx, clusterKey, cand.key, now, minAge, opts.IncludeFailed)
					if err != nil {
						return err
					}
					switch skip {
					case jobSkipNone:
					case jobSkipActive:
						batchActive++
						continue
					case jobSkipRecent:
						batchRecent++
						continue
					case jobSkipFailed:
						batchFailed++
						continue
					case jobSkipUnsettled:
						batchUnsettled++
						continue
					case jobSkipExternalRef:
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
					batchPrunedJobs++
				}
				return nil
			})
			if err != nil {
				return res, err
			}
			res.EligibleJobs += batchPrunedJobs
			res.PrunedJobs += batchPrunedJobs
			res.PrunedObjects += batchPrunedObjects
			res.SkippedActive += batchActive
			res.SkippedRecent += batchRecent
			res.SkippedFailed += batchFailed
			res.SkippedUnsettled += batchUnsettled
			res.SkippedExternalRef += batchExtRef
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

// runJobPruneLoop runs one startup completed-Job prune pass and then waits for
// event-driven completion triggers when PruneCompletedJobsEnv is enabled.
func (c *Controller) runJobPruneLoop(ctx context.Context, engine world.Engine) {
	// Keep the legacy behavior when the opt-in pruning switch is disabled.
	if !pruneCompletedJobsEnabled() {
		return
	}

	// Run one startup pass, then wait for coalesced completion-stride triggers.
	c.pruneCompletedJobs(ctx, engine)
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.pruneCh:
			c.pruneCompletedJobs(ctx, engine)
		}
	}
}

// noteJobCompleted schedules an asynchronous background prune pass after every
// defaultPruneTriggerStride Job completions when pruning is enabled.
func (c *Controller) noteJobCompleted() {
	// Skip counting and signaling when pruning is disabled or uninitialized.
	if !pruneCompletedJobsEnabled() || c.pruneCh == nil {
		return
	}
	if c.completedSincePrune.Add(1)%defaultPruneTriggerStride != 0 {
		return
	}

	// Coalesce into the buffered trigger channel without blocking jobTracker.
	select {
	case c.pruneCh <- struct{}{}:
	default:
	}
}

// pruneCompletedJobs runs one bounded completed-Job prune pass for this Cluster.
func (c *Controller) pruneCompletedJobs(ctx context.Context, engine world.Engine) {
	// Keep the legacy behavior unless the operator explicitly enables pruning.
	if !pruneCompletedJobsEnabled() {
		return
	}

	// Prune proven-completed Jobs beyond DefaultPruneRetainJobs and DefaultPruneMinAge.
	started := time.Now()
	res, err := PruneCompletedJobs(ctx, engine, c.objKey, PruneJobsOptions{
		Retain: DefaultPruneRetainJobs,
		MinAge: DefaultPruneMinAge,
	})
	if err != nil {
		if ctx.Err() == nil && !errors.Is(err, world.ErrObjectNotFound) {
			c.le.WithError(err).Warn("cluster completed job prune failed")
		}
		return
	}
	if res.PrunedJobs > 0 {
		c.le.WithField("pruned_jobs", res.PrunedJobs).
			WithField("pruned_objects", res.PrunedObjects).
			WithField("total_jobs", res.TotalJobs).
			WithField("skipped_active", res.SkippedActive).
			WithField("skipped_recent", res.SkippedRecent).
			WithField("skipped_failed", res.SkippedFailed).
			WithField("skipped_unsettled", res.SkippedUnsettled).
			WithField("skipped_external_ref", res.SkippedExternalRef).
			WithField("elapsed", time.Since(started)).
			Info("pruned historical completed forge jobs")
	}
}

// tailJobsRetained verifies that at least retain newest tail Job objects still
// exist in ws and remain linked to clusterKey. Called in both unlocked scan
// windows and write transactions so interior tail deletions cannot bypass Retain.
func tailJobsRetained(ctx context.Context, ws world.WorldState, clusterKey string, tailKeys []string, retain int) (bool, error) {
	// Zero retention requires no tail objects.
	if retain <= 0 {
		return true, nil
	}

	// Count existing tail Jobs still linked to clusterKey.
	existing := 0
	for _, key := range tailKeys {
		found, err := ws.HasObject(ctx, key)
		if err != nil {
			return false, err
		}
		if !found {
			continue
		}
		linked, err := forge_cluster.CheckClusterHasJob(ctx, ws, clusterKey, key)
		if err != nil {
			return false, err
		}
		if linked {
			existing++
			if existing >= retain {
				return true, nil
			}
		}
	}
	return false, nil
}

// inspectJobPruneCandidate checks every safety invariant for jobKey in ws and
// returns either a leaf-first deletion plan or the reason the Job was skipped.
func inspectJobPruneCandidate(
	ctx context.Context,
	ws world.WorldState,
	clusterKey string,
	jobKey string,
	now time.Time,
	minAge time.Duration,
	includeFailed bool,
) (jobPrunePlan, jobSkipKind, error) {
	// Verify the Job exists and has type forge/job.
	var empty jobPrunePlan
	found, err := ws.HasObject(ctx, jobKey)
	if err != nil {
		return empty, jobSkipNone, err
	}
	if !found {
		return empty, jobSkipMissing, nil
	}
	jobType, err := world_types.GetObjectType(ctx, ws, jobKey)
	if err != nil {
		return empty, jobSkipNone, err
	}
	if jobType != forge_job.JobTypeID {
		return empty, jobSkipExternalRef, nil
	}

	// Decode and require a valid complete Job body.
	job, err := forge_job.LookupJobBody(ctx, ws, jobKey)
	if errors.Is(err, world.ErrObjectNotFound) {
		return empty, jobSkipMissing, nil
	}
	if err != nil {
		return empty, jobSkipUnsettled, nil
	}
	if err := job.Validate(); err != nil || !job.IsComplete() {
		return empty, jobSkipUnsettled, nil
	}

	// Require the Job to be inactive and linked only to clusterKey.
	activeClusters, err := world.CollectGraphPathStepWithKeys(
		ctx, ws, []string{jobKey}, world.GraphPathDirectionIn,
		forge_job.PredClusterToActiveJob.String(), 2,
	)
	if err != nil {
		return empty, jobSkipNone, err
	}
	if len(activeClusters) != 0 {
		return empty, jobSkipActive, nil
	}
	clusters, err := world.CollectGraphPathStepWithKeys(
		ctx, ws, []string{jobKey}, world.GraphPathDirectionIn,
		forge_job.PredClusterToJob.String(), 2,
	)
	if err != nil {
		return empty, jobSkipNone, err
	}
	if len(clusters) == 0 {
		return empty, jobSkipMissing, nil
	}
	if len(clusters) != 1 || clusters[0] != clusterKey {
		return empty, jobSkipExternalRef, nil
	}

	// Keep failed Jobs for debugging unless explicitly requested.
	if !includeFailed && resultFailed(job.GetResult()) {
		return empty, jobSkipFailed, nil
	}

	// Preserve Jobs owned by a FlowgraphRun sibling ("<runKey>/job").
	if ownerKey, ok := strings.CutSuffix(jobKey, "/job"); ok && ownerKey != "" {
		ownerExists, err := ws.HasObject(ctx, ownerKey)
		if err != nil {
			return empty, jobSkipNone, err
		}
		if ownerExists {
			return empty, jobSkipExternalRef, nil
		}
	}

	// Preserve Jobs whose parent or outgoing non-Forge edge names a live object.
	extJobOwner, err := jobHasLiveExternalOwner(ctx, ws, clusterKey, jobKey)
	if err != nil {
		return empty, jobSkipNone, err
	}
	if extJobOwner {
		return empty, jobSkipExternalRef, nil
	}

	// Collect linked Tasks and build the membership set for subtask validation.
	var lastActivity time.Time
	bumpActivity(&lastActivity, job.GetTimestamp())
	taskKeys, err := forge_job.ListJobTasks(ctx, ws, jobKey)
	if err != nil {
		return empty, jobSkipNone, err
	}
	taskSet := make(map[string]bool, len(taskKeys))
	for _, key := range taskKeys {
		taskSet[key] = true
	}

	// Inspect every linked Task, Target, Pass, and Execution while tracking
	// the Job's most recent activity timestamp.
	var targetKeys, passKeys, execKeys []string
	for _, taskKey := range taskKeys {
		taskTargets, taskPasses, taskExecs, skip, err := inspectTaskForJobPrune(
			ctx, ws, jobKey, taskKey, taskSet, includeFailed, &lastActivity,
		)
		if err != nil || skip != jobSkipNone {
			return empty, skip, err
		}
		targetKeys = append(targetKeys, taskTargets...)
		passKeys = append(passKeys, taskPasses...)
		execKeys = append(execKeys, taskExecs...)
	}

	// Collect and verify every Git Allocation linked to the Job, its Passes, or
	// its Executions is released with its private checkout objects removed.
	allocKeys, skip, err := inspectSubtreeAllocationsForPrune(ctx, ws, jobKey, passKeys, execKeys)
	if err != nil || skip != jobSkipNone {
		return empty, skip, err
	}

	// Fail closed on the minimum age floor when activity is missing or too recent.
	if minAge > 0 && (lastActivity.IsZero() || now.Sub(lastActivity) < minAge) {
		return empty, jobSkipRecent, nil
	}

	// Deduplicate owned objects in strict leaf-first deletion order.
	deleteKeys := uniqueLeafFirstKeys(execKeys, passKeys, targetKeys, taskKeys, allocKeys, []string{jobKey})

	// Build allowed subject sets for incoming graph quad verification.
	allowedSubtree := make(map[string]bool, len(deleteKeys))
	allowedForJob := make(map[string]bool, len(deleteKeys)+1)
	for _, key := range deleteKeys {
		allowedSubtree[key] = true
		allowedForJob[key] = true
	}
	allowedForJob[clusterKey] = true

	// Reject any incoming graph quad originating outside the owned subtree
	// (allowing clusterKey only for the Job itself).
	for _, key := range deleteKeys {
		allowed := allowedSubtree
		if key == jobKey {
			allowed = allowedForJob
		}
		ext, err := hasExternalIncomingQuad(ctx, ws, key, allowed)
		if err != nil {
			return empty, jobSkipNone, err
		}
		if ext {
			return empty, jobSkipExternalRef, nil
		}
	}
	return jobPrunePlan{jobKey: jobKey, deleteKeys: deleteKeys}, jobSkipNone, nil
}

// inspectTaskForJobPrune verifies one Task of a Job candidate and collects its
// owned Target, Pass, and Execution object keys.
func inspectTaskForJobPrune(
	ctx context.Context,
	ws world.WorldState,
	jobKey string,
	taskKey string,
	taskSet map[string]bool,
	includeFailed bool,
	lastActivity *time.Time,
) (targetKeys, passKeys, execKeys []string, skip jobSkipKind, err error) {
	// Verify the Task exists, has type forge/task, and is complete.
	taskType, err := world_types.GetObjectType(ctx, ws, taskKey)
	if err != nil {
		if errors.Is(err, world.ErrObjectNotFound) {
			return nil, nil, nil, jobSkipUnsettled, nil
		}
		return nil, nil, nil, jobSkipNone, err
	}
	if taskType != forge_task.TaskTypeID {
		return nil, nil, nil, jobSkipExternalRef, nil
	}
	task, taskTarget, err := lookupTaskAndEmbeddedTarget(ctx, ws, taskKey)
	if err != nil || !task.IsComplete() {
		return nil, nil, nil, jobSkipUnsettled, nil
	}
	if !includeFailed && resultFailed(task.GetResult()) {
		return nil, nil, nil, jobSkipFailed, nil
	}
	if taskTarget != nil && targetHasWatchedInputs(taskTarget) {
		return nil, nil, nil, jobSkipUnsettled, nil
	}
	bumpActivity(lastActivity, task.GetTimestamp())

	// Verify linked Targets and the canonical Target sibling are non-reactive
	// and match the Task's completed snapshot.
	targetKeys, skip, err = inspectTaskTargetsForPrune(ctx, ws, taskKey, task, taskTarget)
	if err != nil || skip != jobSkipNone {
		return nil, nil, nil, skip, err
	}

	// Preserve Tasks linked to external subtasks or live external objects.
	extTaskRef, err := taskHasLiveExternalEdge(ctx, ws, jobKey, taskKey, taskSet)
	if err != nil {
		return nil, nil, nil, jobSkipNone, err
	}
	if extTaskRef {
		return nil, nil, nil, jobSkipExternalRef, nil
	}

	// Verify every Pass and Execution under the Task is complete.
	passKeys, execKeys, skip, err = inspectTaskPassesForPrune(ctx, ws, taskKey, lastActivity)
	if err != nil || skip != jobSkipNone {
		return nil, nil, nil, skip, err
	}
	return targetKeys, passKeys, execKeys, jobSkipNone, nil
}

// inspectTaskTargetsForPrune validates every Target linked to taskKey and the
// canonical Target sibling key.
func inspectTaskTargetsForPrune(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
	task *forge_task.Task,
	taskTarget *forge_target.Target,
) ([]string, jobSkipKind, error) {
	// Validate every Target linked via PredTaskToTarget.
	linkedTargets, err := world.CollectGraphPathStepWithKeys(
		ctx, ws, []string{taskKey}, world.GraphPathDirectionOut,
		forge_task.PredTaskToTarget.String(), 64,
	)
	if err != nil {
		return nil, jobSkipNone, err
	}
	var targetKeys []string
	for _, tgtKey := range linkedTargets {
		skip, err := validatePrunableTarget(ctx, ws, tgtKey, task, taskTarget, true)
		if err != nil || skip != jobSkipNone {
			return nil, skip, err
		}
		targetKeys = append(targetKeys, tgtKey)
	}

	// Also validate the canonical Target sibling if present and not already linked.
	canonicalTarget := forge_task.NewTargetKey(taskKey)
	if !slices.Contains(targetKeys, canonicalTarget) {
		hasTarget, err := ws.HasObject(ctx, canonicalTarget)
		if err != nil {
			return nil, jobSkipNone, err
		}
		if hasTarget {
			skip, err := validatePrunableTarget(ctx, ws, canonicalTarget, task, taskTarget, false)
			if err != nil || skip != jobSkipNone {
				return nil, skip, err
			}
			targetKeys = append(targetKeys, canonicalTarget)
		}
	}
	return targetKeys, jobSkipNone, nil
}

// validatePrunableTarget checks that tgtKey has type forge/target, declares no
// watched inputs, and (when checkSnapshot is true) matches taskTarget.
func validatePrunableTarget(
	ctx context.Context,
	ws world.WorldState,
	tgtKey string,
	task *forge_task.Task,
	taskTarget *forge_target.Target,
	checkSnapshot bool,
) (jobSkipKind, error) {
	// Require type forge/target and a readable Target body.
	tgtType, err := world_types.GetObjectType(ctx, ws, tgtKey)
	if err != nil {
		if errors.Is(err, world.ErrObjectNotFound) {
			return jobSkipUnsettled, nil
		}
		return jobSkipNone, err
	}
	if tgtType != forge_target.TargetTypeID {
		return jobSkipExternalRef, nil
	}
	tgt, err := forge_target.LookupTarget(ctx, ws, tgtKey)
	if err != nil {
		return jobSkipUnsettled, nil
	}

	// Reject reactive Tasks and Targets that do not match the Task snapshot.
	if targetHasWatchedInputs(tgt) || (taskTarget != nil && targetHasWatchedInputs(taskTarget)) {
		return jobSkipUnsettled, nil
	}
	if checkSnapshot && !task.GetResult().GetCanceled() && !taskTarget.EqualVT(tgt) {
		return jobSkipUnsettled, nil
	}
	return jobSkipNone, nil
}

// inspectSubtreeAllocationsForPrune collects all Git Allocations linked to
// jobKey, passKeys, and execKeys and verifies each one is typed, released, and
// has no surviving private checkout objects.
func inspectSubtreeAllocationsForPrune(
	ctx context.Context,
	ws world.WorldState,
	jobKey string,
	passKeys []string,
	execKeys []string,
) ([]string, jobSkipKind, error) {
	// Gather Allocation keys from the Job, its Passes, and its Executions.
	jobAllocs, err := forge_allocation.ListJobAllocations(ctx, ws, jobKey)
	if err != nil {
		return nil, jobSkipNone, err
	}
	var passAllocs []string
	if len(passKeys) > 0 {
		passAllocs, err = forge_allocation.ListPassAllocations(ctx, ws, passKeys...)
		if err != nil {
			return nil, jobSkipNone, err
		}
	}
	var execAllocs []string
	if len(execKeys) > 0 {
		execAllocs, err = forge_allocation.ListExecutionAllocations(ctx, ws, execKeys...)
		if err != nil {
			return nil, jobSkipNone, err
		}
	}
	allocKeys := uniqueLeafFirstKeys(jobAllocs, passAllocs, execAllocs)

	// Require every Allocation to have no foreign World type, a readable
	// Allocation body, released cleanup state, and removed checkout objects.
	for _, allocKey := range allocKeys {
		allocType, err := world_types.GetObjectType(ctx, ws, allocKey)
		if err != nil {
			if errors.Is(err, world.ErrObjectNotFound) {
				return nil, jobSkipUnsettled, nil
			}
			return nil, jobSkipNone, err
		}
		if allocType != "" && allocType != forge_allocation.AllocationTypeID {
			return nil, jobSkipExternalRef, nil
		}
		alloc, err := forge_allocation.Lookup(ctx, ws, allocKey)
		if err != nil {
			if errors.Is(err, world.ErrObjectNotFound) {
				return nil, jobSkipUnsettled, nil
			}
			return nil, jobSkipNone, err
		}
		if alloc.GetCleanupState() != "released" {
			return nil, jobSkipUnsettled, nil
		}
		for _, checkoutKey := range []string{alloc.GetWorktreeObjectKey(), alloc.GetWorkdirObjectKey()} {
			if checkoutKey == "" {
				continue
			}
			exists, err := ws.HasObject(ctx, checkoutKey)
			if err != nil {
				return nil, jobSkipNone, err
			}
			if exists {
				return nil, jobSkipUnsettled, nil
			}
		}
	}
	return allocKeys, jobSkipNone, nil
}

// inspectTaskPassesForPrune verifies that every Pass and Execution under
// taskKey is complete and advances lastActivity.
func inspectTaskPassesForPrune(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
	lastActivity *time.Time,
) (passKeys, execKeys []string, skip jobSkipKind, err error) {
	// List all Passes linked to taskKey.
	passes, err := forge_task.ListTaskPasses(ctx, ws, taskKey)
	if err != nil {
		return nil, nil, jobSkipNone, err
	}

	// Check each Pass and its linked Executions for completion.
	for _, passKey := range passes {
		passType, err := world_types.GetObjectType(ctx, ws, passKey)
		if err != nil {
			if errors.Is(err, world.ErrObjectNotFound) {
				return nil, nil, jobSkipUnsettled, nil
			}
			return nil, nil, jobSkipNone, err
		}
		if passType != forge_pass.PassTypeID {
			return nil, nil, jobSkipExternalRef, nil
		}
		pass, err := world.LookupObjectBody[forge_pass.Pass](ctx, ws, passKey)
		if err != nil || !pass.IsComplete() {
			return nil, nil, jobSkipUnsettled, nil
		}
		bumpActivity(lastActivity, pass.GetTimestamp())
		passKeys = append(passKeys, passKey)

		executions, err := forge_pass.ListPassExecutions(ctx, ws, passKey)
		if err != nil {
			return nil, nil, jobSkipNone, err
		}
		for _, execKey := range executions {
			execType, err := world_types.GetObjectType(ctx, ws, execKey)
			if err != nil {
				if errors.Is(err, world.ErrObjectNotFound) {
					return nil, nil, jobSkipUnsettled, nil
				}
				return nil, nil, jobSkipNone, err
			}
			if execType != forge_execution.ExecutionTypeID {
				return nil, nil, jobSkipExternalRef, nil
			}
			exec, err := world.LookupObjectBody[forge_execution.Execution](ctx, ws, execKey)
			if err != nil || !exec.IsComplete() {
				return nil, nil, jobSkipUnsettled, nil
			}
			bumpActivity(lastActivity, exec.GetTimestamp())
			execKeys = append(execKeys, execKey)
		}
	}
	return passKeys, execKeys, jobSkipNone, nil
}

// uniqueLeafFirstKeys concatenates key groups while preserving first-seen order.
func uniqueLeafFirstKeys(groups ...[]string) []string {
	// Size the deduplication map from the total number of keys across groups.
	total := 0
	for _, g := range groups {
		total += len(g)
	}

	// Append each unique key in group order.
	seen := make(map[string]bool, total)
	out := make([]string, 0, total)
	for _, g := range groups {
		for _, key := range g {
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, key)
		}
	}
	return out
}

// resultFailed reports whether a terminal Result represents a non-canceled failure.
func resultFailed(res interface {
	IsSuccessful() bool
	GetCanceled() bool
}) bool {
	return !res.IsSuccessful() && !res.GetCanceled()
}

// bumpActivity advances current when ts is a non-zero timestamp later than current.
func bumpActivity(current *time.Time, ts *timestamp.Timestamp) {
	if ts == nil || (ts.GetSeconds() == 0 && ts.GetNanos() == 0) {
		return
	}
	if t := ts.AsTime(); !t.IsZero() && t.After(*current) {
		*current = t
	}
}

// targetHasWatchedInputs reports whether any Target input watches World changes.
func targetHasWatchedInputs(tgt *forge_target.Target) bool {
	for _, in := range tgt.GetInputs() {
		if in.GetWatchChanges() {
			return true
		}
	}
	return false
}

// lookupTaskAndEmbeddedTarget reads a Task body and its embedded Target block.
func lookupTaskAndEmbeddedTarget(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
) (*forge_task.Task, *forge_target.Target, error) {
	// Open the Task object and release its handle before returning.
	obj, err := world.MustGetObject(ctx, ws, taskKey)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, nil, err
	}
	defer world.ReleaseObjectState(obj)

	// Unmarshal the Task body and follow its embedded Target ref when present.
	var task *forge_task.Task
	var tgt *forge_target.Target
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		var berr error
		task, berr = forge_task.UnmarshalTask(ctx, bcs)
		if berr == nil && !task.GetTargetRef().GetEmpty() {
			tgt, _, berr = task.FollowTargetRef(ctx, bcs)
		}
		return berr
	})
	return task, tgt, err
}

// jobHasLiveExternalOwner reports whether jobKey has a non-Cluster parent or
// non-Forge outgoing edge pointing to an existing World object.
func jobHasLiveExternalOwner(
	ctx context.Context,
	ws world.WorldState,
	clusterKey string,
	jobKey string,
) (bool, error) {
	// List every outgoing quad from jobKey.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad(world.KeyToGraphValue(jobKey).String(), "", "", ""), 0)
	if err != nil {
		return false, err
	}

	// Allow Forge-internal metadata edges and pin any live external owner.
	for _, q := range quads {
		switch q.GetPredicate() {
		case world_types.TypePred.String(),
			forge_job.PredJobToTask.String(),
			forge_allocation.PredJobToAllocation.String(),
			identity_world.PredObjectToKeypair.String():
			continue
		case world_parent.ParentPred.String():
			parentKey, err := world.GraphValueToKey(q.GetObj())
			if err != nil {
				return true, nil
			}
			if parentKey == clusterKey {
				continue
			}
			exists, err := ws.HasObject(ctx, parentKey)
			if err != nil {
				return false, err
			}
			if exists {
				return true, nil
			}
		default:
			targetKey, err := world.GraphValueToKey(q.GetObj())
			if err != nil {
				return true, nil
			}
			exists, err := ws.HasObject(ctx, targetKey)
			if err != nil {
				return false, err
			}
			if exists {
				return true, nil
			}
		}
	}
	return false, nil
}

// taskHasLiveExternalEdge reports whether taskKey links to an external subtask
// or has a non-Forge outgoing edge targeting an existing World object.
func taskHasLiveExternalEdge(
	ctx context.Context,
	ws world.WorldState,
	jobKey string,
	taskKey string,
	taskSet map[string]bool,
) (bool, error) {
	// List every outgoing quad from taskKey.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad(world.KeyToGraphValue(taskKey).String(), "", "", ""), 0)
	if err != nil {
		return false, err
	}

	// Allow Forge-internal Task edges and pin any live external target.
	for _, q := range quads {
		switch q.GetPredicate() {
		case world_types.TypePred.String(),
			forge_task.PredTaskToTarget.String(),
			forge_task.PredTaskToPass.String(),
			forge_task.PredTaskToCached.String(),
			forge_task.PredTaskToReuseKey.String(),
			forge_task.PredObjectRetired.String(),
			identity_world.PredObjectToKeypair.String():
			continue
		case world_parent.ParentPred.String():
			parentKey, err := world.GraphValueToKey(q.GetObj())
			if err != nil || parentKey != jobKey {
				return true, nil
			}
		case forge_task.PredTaskToSubtask.String():
			subKey, err := world.GraphValueToKey(q.GetObj())
			if err != nil || !taskSet[subKey] {
				return true, nil
			}
		default:
			targetKey, err := world.GraphValueToKey(q.GetObj())
			if err != nil {
				return true, nil
			}
			exists, err := ws.HasObject(ctx, targetKey)
			if err != nil {
				return false, err
			}
			if exists {
				return true, nil
			}
		}
	}
	return false, nil
}

// hasExternalIncomingQuad reports whether any graph quad targeting objectKey
// originates from a subject outside allowed.
func hasExternalIncomingQuad(
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
	allowed map[string]bool,
) (bool, error) {
	// Look up every incoming quad targeting objectKey.
	quads, err := ws.LookupGraphQuads(ctx, world.NewGraphQuad("", "", world.KeyToGraphValue(objectKey).String(), ""), 0)
	if err != nil {
		return false, err
	}

	// Pin objectKey when any incoming edge originates outside allowed.
	for _, q := range quads {
		subjKey, err := world.GraphValueToKey(q.GetSubject())
		if err != nil || !allowed[subjKey] {
			return true, nil
		}
	}
	return false, nil
}
