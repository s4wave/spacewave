package backup_flowgraph

import (
	"context"

	core_backup "github.com/s4wave/spacewave/core/backup"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
)

// RunBackupFunc executes one Mac backup capture pass for profileKey.
type RunBackupFunc func(ctx context.Context, profileKey string) (*core_backup.RunResult, error)

// EvaluateDurabilityFunc evaluates off-Mac protection for a finished backup pass.
type EvaluateDurabilityFunc func(ctx context.Context, result *core_backup.RunResult) (*s4wave_backup.DurabilityEvaluation, error)

// PassObserverFunc receives each handled ScheduleStatus outcome and any pass error.
type PassObserverFunc func(status *s4wave_backup.ScheduleStatus, passErr error)

// CaptureExecutorOptions configures a CaptureExecutor.
type CaptureExecutorOptions struct {
	// RunBackup executes one Mac backup capture pass; required.
	RunBackup RunBackupFunc
	// EvaluateDurability optionally evaluates off-Mac DurabilityReceipts after capture.
	EvaluateDurability EvaluateDurabilityFunc
	// Clock provides current time for error and protection timestamps; defaults to RealClock.
	Clock s4wave_flowgraph_timer.Clock
	// Flight optionally supplies a shared SingleFlight guard.
	Flight *SingleFlight
	// OnPass optionally observes each completed or failed pass.
	OnPass PassObserverFunc
}
