package os_build

import (
	"context"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	pass_tx "github.com/s4wave/spacewave/forge/pass/tx"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/sirupsen/logrus"
)

// Runner submits, watches, reconnects, and cancels frozen OS build Plans
// inside an isolated ChildSpace without polling.
type Runner struct {
	// le records build lifecycle events.
	le *logrus.Entry
	// child is the isolated child Space executing build Jobs.
	child *ChildSpace
	// clusterKey is the Forge Cluster assigned to schedule Jobs in child.
	clusterKey string
	// placement optionally pins the Worker and Device peer for build Tasks.
	placement *forge_worker.Placement
	// workerLostCh optionally signals external Worker loss while waiting.
	workerLostCh <-chan struct{}
}

// NewRunner constructs a build Runner scoped to child and clusterKey.
// workerLostCh is optional and, when non-nil, closes to signal unexpected
// Worker loss while waiting on child Space revisions.
func NewRunner(
	le *logrus.Entry,
	child *ChildSpace,
	clusterKey string,
	placement *forge_worker.Placement,
	workerLostCh <-chan struct{},
) (*Runner, error) {
	if child == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "child space is required")
	}
	if clusterKey == "" {
		return nil, errors.Wrap(ErrInvalidSpec, "cluster key is required")
	}
	if le == nil {
		le = logrus.NewEntry(logrus.New())
	}
	return &Runner{
		le:           le,
		child:        child,
		clusterKey:   clusterKey,
		placement:    placement.CloneVT(),
		workerLostCh: workerLostCh,
	}, nil
}

// Submit validates plan freshness and child Space grants, creates the Forge Job
// and Tasks in the child Space, assigns the Job to the Cluster, and returns a
// non-terminal PhaseRunning snapshot (never PhaseSucceeded).
func (r *Runner) Submit(
	ctx context.Context,
	plan *Plan,
	currentWorkspaceRevision uint64,
	currentInputDigest string,
	ts time.Time,
) (*RunSnapshot, error) {
	// Reject stale plans before creating any Forge Job.
	if err := plan.CheckFreshness(currentWorkspaceRevision, currentInputDigest); err != nil {
		return &RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             PhaseStale,
			FailureReason:     err.Error(),
		}, err
	}

	// Verify the declared ToolRoot digest on disk immediately before launching.
	if err := plan.ToolRoot.Verify(); err != nil {
		return &RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             PhaseAccessDenied,
			FailureReason:     err.Error(),
		}, err
	}

	// Enforce explicit child Space write and sandbox backend grants (fail closed).
	if err := r.child.Policy.AuthorizeWrite(plan.JobKey); err != nil {
		return &RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             PhaseAccessDenied,
			FailureReason:     err.Error(),
		}, err
	}
	if err := r.child.Policy.AuthorizeBackend(forge_sandbox.BackendBwrap); err != nil {
		return &RunSnapshot{
			RunID:             plan.RunID,
			JobKey:            plan.JobKey,
			ChildSpaceID:      plan.ChildSpaceID,
			PlanDigest:        plan.PlanDigest,
			WorkspaceRevision: plan.WorkspaceRevision,
			Phase:             PhaseAccessDenied,
			FailureReason:     err.Error(),
		}, err
	}

	// Commit the Forge Job, Tasks, and Cluster assignment inside one transaction.
	if ts.IsZero() {
		ts = time.Now().UTC()
	}
	err := world.ExecTransaction(ctx, r.child.Engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the pending Job and all its immutable Task targets.
		obj, _, createErr := forge_job.CreateJobWithTasks(
			ctx,
			ws,
			r.child.Sender,
			plan.JobKey,
			plan.Targets,
			"",
			r.placement,
			timestamp.New(ts),
		)
		world.ReleaseObjectState(obj)
		if createErr != nil {
			return createErr
		}

		// Assign the created Job to the target Forge Cluster for scheduling.
		assignOp := forge_cluster.NewClusterAssignJobOp(r.clusterKey, plan.JobKey)
		_, _, assignErr := ws.ApplyWorldOp(ctx, assignOp, r.child.Sender)
		return assignErr
	})
	if err != nil {
		return nil, errors.Wrapf(err, "submit forge job %q", plan.JobKey)
	}

	// Return an explicit PhaseRunning snapshot; terminal truth requires Wait.
	return &RunSnapshot{
		RunID:             plan.RunID,
		JobKey:            plan.JobKey,
		ChildSpaceID:      plan.ChildSpaceID,
		PlanDigest:        plan.PlanDigest,
		WorkspaceRevision: plan.WorkspaceRevision,
		Phase:             PhaseRunning,
		OutputsVerified:   false,
	}, nil
}

// WaitSeqnoOrWorkerLost blocks until the child Space World reaches nextSeqno,
// the assigned Worker is lost, or ctx is canceled. It always cancels and joins
// its internal wait goroutine before returning, and returns ErrWorkerLost when
// Worker loss is signaled before the World advances.
func (r *Runner) WaitSeqnoOrWorkerLost(ctx context.Context, nextSeqno uint64) (uint64, error) {
	// Fail fast when the caller context is already done or no loss channel is attached.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if r.workerLostCh == nil {
		return r.child.WorldState.WaitSeqno(ctx, nextSeqno)
	}
	select {
	case <-r.workerLostCh:
		return 0, ErrWorkerLost
	default:
	}

	// Run WaitSeqno under a cancellable child context so Worker loss can abort and join it.
	type waitResult struct {
		seqno uint64
		err   error
	}
	waitCtx, cancelWait := context.WithCancel(ctx)
	defer cancelWait()
	done := make(chan waitResult, 1)
	go func() {
		seqno, err := r.child.WorldState.WaitSeqno(waitCtx, nextSeqno)
		done <- waitResult{seqno: seqno, err: err}
	}()

	// Select among World advancement, Worker loss, and caller cancellation, joining on exit.
	select {
	case res := <-done:
		return res.seqno, res.err
	case <-r.workerLostCh:
		cancelWait()
		res := <-done
		if res.err == nil {
			return res.seqno, nil
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return 0, ErrWorkerLost
	case <-ctx.Done():
		cancelWait()
		<-done
		return 0, ctx.Err()
	}
}

// Wait watches World revisions in the child Space (zero polling) until the run
// reaches a terminal phase, the context ends, or Worker loss is signaled.
func (r *Runner) Wait(ctx context.Context, plan *Plan) (*RunSnapshot, error) {
	// Watch child Space revisions without timers or sleeps.
	for {
		seq, err := r.child.WorldState.GetSeqno(ctx)
		if err != nil {
			return nil, err
		}
		snap, err := InspectRun(ctx, r.child.WorldState, plan)
		if err != nil {
			return nil, err
		}
		if snap.Phase.IsTerminal() {
			return snap, phaseError(snap)
		}

		// Wait for the next World revision, Worker loss signal, or cancellation.
		if _, err := r.WaitSeqnoOrWorkerLost(ctx, seq+1); err != nil {
			if errors.Is(err, ErrWorkerLost) {
				snap.Phase = PhaseWorkerLost
				snap.OutputsVerified = false
				snap.FailureReason = ErrWorkerLost.Error()
				return snap, ErrWorkerLost
			}
			return snap, err
		}
	}
}

// Reconnect attaches to an existing build run in the child Space purely from
// its World ledger and waits if the run is still active.
func (r *Runner) Reconnect(ctx context.Context, plan *Plan) (*RunSnapshot, error) {
	snap, err := InspectRun(ctx, r.child.WorldState, plan)
	if err != nil {
		return nil, err
	}
	if snap.Phase.IsTerminal() {
		return snap, phaseError(snap)
	}
	return r.Wait(ctx, plan)
}

// Cancel requests cancellation of every active Execution and Pass in the Job,
// completes pending passless Tasks as canceled, and waits for terminal drain.
func (r *Runner) Cancel(ctx context.Context, plan *Plan, reason string) (*RunSnapshot, error) {
	if err := r.cancelTasks(ctx, plan, reason, false); err != nil {
		return nil, err
	}
	return r.Wait(ctx, plan)
}

// CancelDetached cancels every non-complete Task in plan and completes active
// Tasks directly so post-restart cancellation never blocks on a dead
// task_controller.
func (r *Runner) CancelDetached(ctx context.Context, plan *Plan, reason string) (*RunSnapshot, error) {
	// Cancel executions, passes, and active tasks directly without waiting on a worker.
	if err := r.cancelTasks(ctx, plan, reason, true); err != nil {
		return nil, err
	}

	// Read back the settled Forge run snapshot from the child World.
	snap, err := InspectRun(ctx, r.child.WorldState, plan)
	if err != nil {
		return nil, err
	}
	return snap, phaseError(snap)
}

// cancelCommitTries bounds how often cancelTasks commits when each outcome is
// unknown.
const cancelCommitTries = 4

// cancelTasks cancels non-complete Tasks in plan, optionally completing active
// Tasks with existing Passes directly when no live task_controller is running.
func (r *Runner) cancelTasks(ctx context.Context, plan *Plan, reason string, completeActiveTasks bool) error {
	// Build a durable canceled Result payload.
	if reason == "" {
		reason = "build canceled by operator"
	}
	cancelRes := forge_value.NewResultWithCanceled(errors.New(reason))

	// Cancel every non-complete Task's Executions, Passes, or pending state.
	cancelIncomplete := func(ctx context.Context, ws world.WorldState) error {
		for _, name := range plan.Order {
			step := plan.Steps[name]
			task, err := forge_task.LookupTaskBody(ctx, ws, step.TaskKey)
			if err != nil {
				return err
			}
			if task.IsComplete() {
				continue
			}
			passKeys, err := forge_task.ListTaskPasses(ctx, ws, step.TaskKey)
			if err != nil {
				return err
			}
			if len(passKeys) == 0 {
				if _, _, err := ws.ApplyWorldOp(ctx, task_tx.NewTxComplete(step.TaskKey, cancelRes), r.child.Sender); err != nil {
					return err
				}
				continue
			}
			for _, passKey := range passKeys {
				execKeys, err := forge_pass.ListPassExecutions(ctx, ws, passKey)
				if err != nil {
					return err
				}
				for _, execKey := range execKeys {
					execObj, err := world.MustGetObject(ctx, ws, execKey)
					if err != nil {
						continue
					}
					_, _, _ = execObj.ApplyObjectOp(ctx, execution_tx.NewTxCancel(), r.child.Sender)
					world.ReleaseObjectState(execObj)
				}
				_, _, _ = ws.ApplyWorldOp(ctx, pass_tx.NewTxCancel(passKey, cancelRes), r.child.Sender)
			}
			if completeActiveTasks {
				_, _, _ = ws.ApplyWorldOp(ctx, task_tx.NewTxComplete(step.TaskKey, cancelRes), r.child.Sender)
			}
		}
		return nil
	}

	// An unmount of the run's Space can leave the commit's outcome unknown. A
	// repeat reads the World again and skips what the lost commit canceled.
	err := world.ExecTransaction(ctx, r.child.Engine, true, cancelIncomplete)
	for tries := 1; errors.Is(err, world.ErrDurabilityUnknown) && tries < cancelCommitTries; tries++ {
		err = world.ExecTransaction(ctx, r.child.Engine, true, cancelIncomplete)
	}
	if err != nil {
		return errors.Wrapf(err, "cancel forge job %q", plan.JobKey)
	}
	return nil
}

// phaseError maps a terminal RunSnapshot's Phase to its typed sentinel error.
func phaseError(snap *RunSnapshot) error {
	switch snap.Phase {
	case PhaseSucceeded:
		return nil
	case PhaseCanceled:
		return errors.Wrap(ErrBuildCanceled, snap.FailureReason)
	case PhaseAccessDenied:
		return errors.Wrap(ErrAccessDenied, snap.FailureReason)
	case PhaseWorkerLost:
		return errors.Wrap(ErrWorkerLost, snap.FailureReason)
	case PhaseStale:
		return errors.Wrap(ErrPlanStale, snap.FailureReason)
	default:
		if strings.Contains(snap.FailureReason, ErrInvalidShowInfo.Error()) {
			return errors.Wrap(ErrInvalidShowInfo, snap.FailureReason)
		}
		if strings.Contains(snap.FailureReason, ErrInvalidArtifact.Error()) {
			return errors.Wrap(ErrInvalidArtifact, snap.FailureReason)
		}
		if strings.Contains(snap.FailureReason, ErrOutputIncomplete.Error()) {
			return errors.Wrap(ErrOutputIncomplete, snap.FailureReason)
		}
		return errors.Wrap(ErrBuildFailed, snap.FailureReason)
	}
}
