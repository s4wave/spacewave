package os_sources

import (
	"context"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/aperturerobotics/util/ulid"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	"github.com/s4wave/spacewave/net/peer"
)

// ForgeSandboxExecutor runs validated SandboxStageRequest workloads as real
// Forge Jobs and Tasks on a Forge Cluster + Worker inside a Space World,
// watching World revisions via WaitSeqno (zero polling), using collision-free
// ULID job keys, enforcing TrustedToolRootGuard on any HostRoot, and returning
// a streaming StageTreeHandle over the published UnixFS output tree.
type ForgeSandboxExecutor struct {
	// engine commits Forge Job and Cluster assignment transactions.
	engine world.Engine
	// ws reads and watches World revisions for Job completion.
	ws world.WorldState
	// clusterKey identifies the target Forge Cluster object key.
	clusterKey string
	// sender is the authenticated peer ID submitting staging jobs.
	sender peer.ID
	// placement optionally pins Worker and Device placement.
	placement *forge_worker.Placement
	// toolRootGuard enforces symlink-aware dedicated trusted toolroot confinement
	// whenever a SandboxStageRequest supplies a HostRoot.
	toolRootGuard *TrustedToolRootGuard
}

// NewForgeSandboxExecutor constructs a ForgeSandboxExecutor bound to an
// isolated Space World, Forge Cluster, and optional TrustedToolRootGuard.
func NewForgeSandboxExecutor(
	engine world.Engine,
	ws world.WorldState,
	clusterKey string,
	sender peer.ID,
	placement *forge_worker.Placement,
	guard *TrustedToolRootGuard,
) (*ForgeSandboxExecutor, error) {
	// Require valid World engine, state, and cluster key before running jobs.
	if engine == nil || ws == nil {
		return nil, errors.Wrap(ErrInvalidPin, "forge sandbox executor requires engine and world state")
	}
	if strings.TrimSpace(clusterKey) == "" {
		return nil, errors.Wrap(ErrInvalidPin, "forge sandbox executor requires cluster key")
	}
	return &ForgeSandboxExecutor{
		engine:        engine,
		ws:            ws,
		clusterKey:    clusterKey,
		sender:        sender,
		placement:     placement.CloneVT(),
		toolRootGuard: guard,
	}, nil
}

// NewStageJobKey returns a collision-free Forge Job object key using Spacewave's
// native ULID generator so reopened executors never collide on prior job keys.
func NewStageJobKey(stepName string) string {
	clean := strings.TrimSpace(stepName)
	if clean == "" {
		clean = "stage"
	}
	return "forge/job/os-sources-" + clean + "-" + ulid.NewULID()
}

// RunStage validates req (including dedicated trusted toolroot checks on any
// HostRoot), builds a forge/lib/sandbox Target, submits it as a unique-ULID
// Forge Job, waits on World revisions via WaitSeqno, and returns a streaming
// StageTreeHandle over the published UnixFS output tree without buffering files.
func (e *ForgeSandboxExecutor) RunStage(ctx context.Context, req *SandboxStageRequest) (*StageTreeHandle, error) {
	// Validate dedicated trusted toolroot guard on any HostRoot before building Target.
	if req != nil && req.ToolRoot != nil && req.ToolRoot.GetHost() != nil {
		if e.toolRootGuard == nil {
			return nil, errors.Wrap(ErrHostRootForbidden, "HostRoot requires a configured TrustedToolRootGuard on ForgeSandboxExecutor")
		}
		if _, err := e.toolRootGuard.ValidateToolRoot(req.ToolRoot.GetHost().GetHostPath()); err != nil {
			return nil, err
		}
	}
	target, err := BuildStageTarget(req)
	if err != nil {
		return nil, err
	}

	// Allocate a unique ULID job key and commit Job + Cluster assignment in one transaction.
	stepName := strings.TrimSpace(req.StepName)
	if stepName == "" {
		stepName = "stage"
	}
	jobKey := NewStageJobKey(stepName)
	targets := map[string]*forge_target.Target{stepName: target}
	ts := time.Now().UTC()
	err = world.ExecTransaction(ctx, e.engine, true, func(ctx context.Context, ws world.WorldState) error {
		// Create the Forge Job and its single staging Task, then assign to Cluster.
		obj, _, cErr := forge_job.CreateJobWithTasks(
			ctx,
			ws,
			e.sender,
			jobKey,
			targets,
			"",
			e.placement,
			timestamp.New(ts),
		)
		world.ReleaseObjectState(obj)
		if cErr != nil {
			return cErr
		}
		assignOp := forge_cluster.NewClusterAssignJobOp(e.clusterKey, jobKey)
		_, _, aErr := ws.ApplyWorldOp(ctx, assignOp, e.sender)
		return aErr
	})
	if err != nil {
		return nil, errors.Wrapf(ErrSandboxFailed, "submit forge stage job %q: %v", jobKey, err)
	}

	// Watch World revisions via WaitSeqno and return a streaming handle over the output tree.
	taskKey := forge_job.NewJobTaskKey(jobKey, stepName)
	treeName := "staged"
	if len(req.OutputTrees) > 0 {
		treeName = req.OutputTrees[0]
	}
	rootRef, err := e.waitForTaskTree(ctx, jobKey, taskKey, treeName)
	if err != nil {
		return nil, err
	}
	return &StageTreeHandle{
		WorldState: e.ws,
		RootRef:    rootRef,
		TreeName:   treeName,
		JobKey:     jobKey,
	}, nil
}

// waitForTaskTree waits for jobKey to reach a terminal state using WaitSeqno
// and returns the published UnixFS output tree BlockRef for treeName.
func (e *ForgeSandboxExecutor) waitForTaskTree(
	ctx context.Context,
	jobKey string,
	taskKey string,
	treeName string,
) (*block.BlockRef, error) {
	// Loop over World revisions until terminal success, failure, or cancellation.
	for {
		seq, err := e.ws.GetSeqno(ctx)
		if err != nil {
			return nil, err
		}
		job, err := forge_job.LookupJobBody(ctx, e.ws, jobKey)
		if err != nil {
			return nil, err
		}
		if res := job.GetResult(); res.GetCanceled() {
			return nil, errors.Wrapf(ErrSandboxFailed, "forge stage job %q canceled: %s", jobKey, res.GetFailError())
		} else if res.GetFailError() != "" {
			return nil, errors.Wrapf(ErrSandboxFailed, "forge stage job %q failed: %s", jobKey, res.GetFailError())
		}
		if job.IsComplete() {
			return extractTaskOutputTreeRef(ctx, e.ws, taskKey, treeName)
		}
		if _, err := e.ws.WaitSeqno(ctx, seq+1); err != nil {
			return nil, err
		}
	}
}

// extractTaskOutputTreeRef reads taskKey's completed ValueSet and returns the
// root BlockRef of treeName.
func extractTaskOutputTreeRef(
	ctx context.Context,
	ws world.WorldState,
	taskKey string,
	treeName string,
) (*block.BlockRef, error) {
	// Load the completed Task body and verify it did not fail.
	task, err := forge_task.LookupTaskBody(ctx, ws, taskKey)
	if err != nil {
		return nil, err
	}
	if failErr := task.GetResult().GetFailError(); failErr != "" {
		return nil, errors.Wrapf(ErrSandboxFailed, "forge task %q failed: %s", taskKey, failErr)
	}

	// Find the published BlockRef matching treeName.
	for _, v := range task.GetValueSet().GetOutputs() {
		if v.GetName() != treeName {
			continue
		}
		bktRef, err := v.ToBucketRef()
		if err != nil || bktRef == nil || bktRef.GetRootRef().GetEmpty() {
			return nil, errors.Wrapf(ErrSandboxFailed, "output tree %q has invalid bucket ref", treeName)
		}
		return bktRef.GetRootRef().CloneVT(), nil
	}
	return nil, errors.Wrapf(ErrSandboxFailed, "forge task %q did not publish output tree %q", taskKey, treeName)
}

var _ SandboxExecutor = (*ForgeSandboxExecutor)(nil)
