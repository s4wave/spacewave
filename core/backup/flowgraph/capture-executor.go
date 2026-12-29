package backup_flowgraph

import (
	"cmp"
	"context"
	"strings"

	"github.com/pkg/errors"
	core_backup "github.com/s4wave/spacewave/core/backup"
	"github.com/s4wave/spacewave/db/world"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
)

// CaptureExecutor coordinates single-flight Mac backup passes, honest
// DurabilityEvaluation updates, tick-ID deduplication, and non-fatal error
// surfacing so a standing Flowgraph schedule keeps running across errors.
type CaptureExecutor struct {
	// runBackup executes one Mac backup pass.
	runBackup RunBackupFunc
	// evaluateDurability computes off-Mac protection after a capture pass.
	evaluateDurability EvaluateDurabilityFunc
	// clock supplies current timestamps.
	clock s4wave_flowgraph_timer.Clock
	// flight prevents overlapping concurrent backup passes per profile.
	flight *SingleFlight
	// onPass optionally observes pass results.
	onPass PassObserverFunc
}

// NewCaptureExecutor constructs a CaptureExecutor from opts.
func NewCaptureExecutor(opts CaptureExecutorOptions) (*CaptureExecutor, error) {
	// Require a backup execution callback and default optional dependencies.
	if opts.RunBackup == nil {
		return nil, ErrRunnerRequired
	}
	clock := opts.Clock
	if clock == nil {
		clock = s4wave_flowgraph_timer.NewRealClock()
	}
	flight := opts.Flight
	if flight == nil {
		flight = NewSingleFlight()
	}
	return &CaptureExecutor{
		runBackup:          opts.RunBackup,
		evaluateDurability: opts.EvaluateDurability,
		clock:              clock,
		flight:             flight,
		onPass:             opts.OnPass,
	}, nil
}

// NewRunnerCaptureExecutor constructs a CaptureExecutor backed directly by
// core_backup.BackupRunner.
func NewRunnerCaptureExecutor(
	runner *core_backup.BackupRunner,
	optsFn func(profileKey string) core_backup.RunOptions,
	durability EvaluateDurabilityFunc,
	clock s4wave_flowgraph_timer.Clock,
) (*CaptureExecutor, error) {
	// Validate runner and options builder before constructing the executor.
	if runner == nil {
		return nil, ErrRunnerRequired
	}
	if optsFn == nil {
		return nil, errors.New("backup flowgraph: run options function is required")
	}
	return NewCaptureExecutor(CaptureExecutorOptions{
		RunBackup: func(ctx context.Context, profileKey string) (*core_backup.RunResult, error) {
			runOpts := optsFn(profileKey)
			if strings.TrimSpace(runOpts.ProfileObjectKey) == "" {
				runOpts.ProfileObjectKey = profileKey
			}
			if runOpts.Now == nil && clock != nil {
				runOpts.Now = clock.Now
			}
			return runner.Run(ctx, runOpts)
		},
		EvaluateDurability: durability,
		Clock:              clock,
	})
}

// ExecutePass runs one scheduled Mac backup pass for profileKey and returns the
// updated ScheduleStatus and chosen Flowgraph output port ("succeeded" or "failed").
// Context cancellation is returned as an error so an interrupted pass retries on recovery;
// ordinary backup failures are surfaced in ScheduleStatus on the "failed" port.
func (e *CaptureExecutor) ExecutePass(
	ctx context.Context,
	ws world.WorldState,
	profileKey string,
	statusKey string,
	tickID string,
) (*s4wave_backup.ScheduleStatus, string, error) {
	// Normalize object keys and load any persisted ScheduleStatus baseline.
	profileKey = cmp.Or(strings.TrimSpace(profileKey), s4wave_backup.DefaultMachineProfileKey)
	statusKey = cmp.Or(strings.TrimSpace(statusKey), DefaultStatusObjectKey)
	prev, err := readPriorStatus(ctx, ws, statusKey)
	if err != nil {
		return nil, "", err
	}

	// Enforce in-process single-flight concurrency per profile key.
	release, acquired := e.flight.TryAcquire(profileKey)
	if !acquired {
		skipped := cloneScheduleStatus(prev)
		skipped.ProfileObjectKey = profileKey
		skipped.SkippedOverlappingPasses++
		return skipped, SucceededPortName, nil
	}
	defer release()

	// Skip re-running a tick that already sealed a snapshot cleanly.
	if tickID != "" && prev.GetLastTickId() == tickID && prev.GetLastError() == "" && prev.GetLastSnapshotKey() != "" {
		return cloneScheduleStatus(prev), SucceededPortName, nil
	}

	// Execute the Mac backup capture pass and propagate cancellation unwrapped.
	next := cloneScheduleStatus(prev)
	next.ProfileObjectKey = profileKey
	if tickID != "" {
		next.LastTickId = tickID
	}
	res, runErr := e.runBackup(ctx, profileKey)
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}

	// Record non-fatal capture errors on the failed port so the schedule continues.
	nowMs := e.clock.Now().UTC().UnixMilli()
	if runErr != nil {
		next.LastError = runErr.Error()
		next.LastErrorUnixMs = nowMs
		next.FailedPasses++
		e.notify(next, runErr)
		return next, FailedPortName, nil
	}
	if res == nil || res.Snapshot == nil {
		missingErr := errors.New("backup runner returned empty snapshot result")
		next.LastError = missingErr.Error()
		next.LastErrorUnixMs = nowMs
		next.FailedPasses++
		e.notify(next, missingErr)
		return next, FailedPortName, nil
	}

	// Record the sealed snapshot metadata and clear prior capture errors.
	next.LastBackupUnixMs = res.Snapshot.GetCreatedUnixMs()
	next.LastSnapshotKey = res.SnapshotObjectKey
	next.LastSnapshotId = res.Snapshot.GetSnapshotId()
	next.CompletedPasses++
	next.LastError = ""
	next.LastErrorUnixMs = 0

	// Evaluate honest off-Mac protection and update LastProtectedUnixMs only when protected.
	eval := &s4wave_backup.DurabilityEvaluation{
		State:   s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC,
		Summary: "Only on this Mac",
	}
	var durabilityErr error
	if e.evaluateDurability != nil {
		gotEval, evalErr := e.evaluateDurability(ctx, res)
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		if evalErr != nil {
			durabilityErr = evalErr
			next.LastError = evalErr.Error()
			next.LastErrorUnixMs = nowMs
		} else if gotEval != nil {
			eval = gotEval
		}
	}
	next.ProtectionState = eval.GetState()
	next.ProtectionSummary = eval.GetSummary()
	if eval.GetState() == s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED {
		next.LastProtectedUnixMs = nowMs
	}
	e.notify(next, durabilityErr)
	return next, SucceededPortName, nil
}

// notify invokes the optional pass observer callback.
func (e *CaptureExecutor) notify(status *s4wave_backup.ScheduleStatus, passErr error) {
	if e.onPass != nil {
		e.onPass(cloneScheduleStatus(status), passErr)
	}
}

// cloneScheduleStatus returns a deep protobuf clone or an empty ScheduleStatus when nil.
func cloneScheduleStatus(status *s4wave_backup.ScheduleStatus) *s4wave_backup.ScheduleStatus {
	if status == nil {
		return &s4wave_backup.ScheduleStatus{}
	}
	return status.CloneVT()
}

// readPriorStatus reads existing ScheduleStatus from ws when available.
func readPriorStatus(ctx context.Context, ws world.WorldState, statusKey string) (*s4wave_backup.ScheduleStatus, error) {
	// Return an empty baseline when no WorldState is attached.
	if ws == nil {
		return &s4wave_backup.ScheduleStatus{}, nil
	}

	// Load any persisted ScheduleStatus from ws, normalizing nil to empty.
	prev, err := ReadScheduleStatus(ctx, ws, statusKey)
	if err != nil {
		return nil, err
	}
	if prev == nil {
		return &s4wave_backup.ScheduleStatus{}, nil
	}
	return prev, nil
}
