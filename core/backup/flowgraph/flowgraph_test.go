package backup_flowgraph_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	core_backup "github.com/s4wave/spacewave/core/backup"
	backup_flowgraph "github.com/s4wave/spacewave/core/backup/flowgraph"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_device "github.com/s4wave/spacewave/sdk/device"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
	flowgraph_run "github.com/s4wave/spacewave/sdk/flowgraph/run"
	flowgraph_timer "github.com/s4wave/spacewave/sdk/flowgraph/timer"
	"github.com/sirupsen/logrus"
)

// TestStandingFlowgraphTriggersBackupAndSealsSnapshot verifies that a standing
// Flowgraph run driven by the timer EventSourceService triggers BackupRunner on
// a daily default schedule, seals an immutable BackupSnapshot, and updates
// ScheduleStatus including LastProtectedUnixMs when off-Mac durability holds.
func TestStandingFlowgraphTriggersBackupAndSealsSnapshot(t *testing.T) {
	// Boot the standing daily Flowgraph starting 30 minutes past midnight UTC.
	start := time.Date(2026, 12, 28, 0, 30, 0, 0, time.UTC)
	env := newBackupFlowgraphEnv(
		t,
		start,
		backup_flowgraph.ScheduleGraphOptions{},
		func(runner *core_backup.BackupRunner, homeDir string, clock *fakeClock) *backup_flowgraph.CaptureExecutor {
			exec, err := backup_flowgraph.NewRunnerCaptureExecutor(
				runner,
				func(profileKey string) core_backup.RunOptions {
					return core_backup.RunOptions{
						HomeDir:          homeDir,
						MachineID:        "mac-test-1",
						MachineName:      "Test MacBook",
						ProfileObjectKey: profileKey,
						PersonalSpaceID:  "personal-space",
					}
				},
				func(_ context.Context, _ *core_backup.RunResult) (*s4wave_backup.DurabilityEvaluation, error) {
					return &s4wave_backup.DurabilityEvaluation{
						State:                 s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED,
						Summary:               "Protected",
						RecoveryKeyRegistered: true,
					}, nil
				},
				clock,
			)
			if err != nil {
				t.Fatal(err)
			}
			return exec
		},
	)

	// Wait for the initial empty-cursor baseline to persist without firing a pass.
	wantBaseline := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	env.waitFor("initial schedule cursor", func() bool {
		cur := env.readRun().GetCursor()[backup_flowgraph.ScheduleNodeID]
		got, ok, err := flowgraph_timer.DecodeCursor(cur)
		return err == nil && ok && got.Equal(wantBaseline)
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	if status := env.readStatus(""); status != nil {
		t.Fatalf("status before first daily tick = %+v, want nil", status)
	}

	// Advance clock across the next daily boundary (2026-12-29 00:00Z).
	wantTick1 := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	env.clock.Advance(23*time.Hour + 30*time.Minute)
	env.waitFor("first daily backup completion", func() bool {
		st := env.readStatus("")
		run := env.readRun()
		return st != nil && st.GetCompletedPasses() == 1 && len(run.GetActivations()) == 0
	})

	// Verify immutable BackupSnapshot, ScheduleStatus, cursor, and standing state.
	status := env.readStatus("")
	if status.GetLastError() != "" || status.GetFailedPasses() != 0 {
		t.Fatalf("unexpected error in status: %+v", status)
	}
	if status.GetLastTickId() != flowgraph_timer.TickEventID(wantTick1) {
		t.Fatalf("LastTickId = %q, want %q", status.GetLastTickId(), flowgraph_timer.TickEventID(wantTick1))
	}
	if status.GetProtectionState() != s4wave_backup.ProtectionState_PROTECTION_STATE_PROTECTED || status.GetLastProtectedUnixMs() <= 0 {
		t.Fatalf("protection status = %+v, want PROTECTED with LastProtectedUnixMs > 0", status)
	}
	if status.GetLastBackupUnixMs() != wantTick1.UnixMilli() {
		t.Fatalf("LastBackupUnixMs = %d, want %d", status.GetLastBackupUnixMs(), wantTick1.UnixMilli())
	}
	snapKeys, err := s4wave_backup.ListBackupSnapshotKeys(env.ctx, env.tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapKeys) != 1 || snapKeys[0] != status.GetLastSnapshotKey() {
		t.Fatalf("snapshots = %v, status.LastSnapshotKey = %q", snapKeys, status.GetLastSnapshotKey())
	}
	snap, err := s4wave_backup.ReadBackupSnapshot(env.ctx, env.tb.WorldState, status.GetLastSnapshotKey())
	if err != nil || snap == nil || snap.GetSnapshotId() != status.GetLastSnapshotId() {
		t.Fatalf("ReadBackupSnapshot = (%+v, %v), want snapshot %q", snap, err, status.GetLastSnapshotId())
	}
	run := env.readRun()
	if run.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
		t.Fatalf("standing run state = %s, want RUNNING", run.GetState())
	}
	if gotCur, ok, err := flowgraph_timer.DecodeCursor(run.GetCursor()[backup_flowgraph.ScheduleNodeID]); err != nil || !ok || !gotCur.Equal(wantTick1) {
		t.Fatalf("standing run cursor = (%s, %v, %v), want %s", gotCur, ok, err, wantTick1)
	}
}

// TestStandingFlowgraphCursorDeduplicatedRestartRecovery verifies that
// restarting the daemon with a persisted cursor runs zero duplicate backup
// passes for already-handled ticks, rejects stale cursor replays, and runs
// exactly one catch-up pass when a new tick arrives after restart.
func TestStandingFlowgraphCursorDeduplicatedRestartRecovery(t *testing.T) {
	// Start a standing daily cron schedule and count real BackupRunner passes.
	var runCount atomic.Int32
	start := time.Date(2026, 12, 28, 2, 30, 0, 0, time.UTC)
	graphOpts := backup_flowgraph.ScheduleGraphOptions{Cron: "0 3 * * *"}
	env := newBackupFlowgraphEnv(
		t,
		start,
		graphOpts,
		func(runner *core_backup.BackupRunner, homeDir string, clock *fakeClock) *backup_flowgraph.CaptureExecutor {
			exec, err := backup_flowgraph.NewCaptureExecutor(backup_flowgraph.CaptureExecutorOptions{
				RunBackup: func(ctx context.Context, profileKey string) (*core_backup.RunResult, error) {
					runCount.Add(1)
					return runner.Run(ctx, core_backup.RunOptions{
						HomeDir:          homeDir,
						MachineID:        "mac-test-1",
						MachineName:      "Test MacBook",
						ProfileObjectKey: profileKey,
						PersonalSpaceID:  "personal-space",
						Now:              clock.Now,
					})
				},
				Clock: clock,
			})
			if err != nil {
				t.Fatal(err)
			}
			return exec
		},
	)

	// Wait for the initial baseline cursor (Dec 27 03:00Z), then trigger Dec 28 03:00Z.
	wantBaseline := time.Date(2026, 12, 27, 3, 0, 0, 0, time.UTC)
	env.waitFor("cron baseline cursor", func() bool {
		got, ok, err := flowgraph_timer.DecodeCursor(env.readRun().GetCursor()[backup_flowgraph.ScheduleNodeID])
		return err == nil && ok && got.Equal(wantBaseline)
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	wantTick1 := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	env.clock.Advance(30 * time.Minute)
	env.waitFor("tick 1 sealed", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetCompletedPasses() == 1 && len(env.readRun().GetActivations()) == 0
	})
	if got := runCount.Load(); got != 1 {
		t.Fatalf("runCount after tick 1 = %d, want 1", got)
	}

	// Simulate daemon restart inside the same tick window: zero duplicate runs.
	env.stopDaemon()
	env.clock.Advance(2 * time.Hour)
	env.execTx(func(ctx context.Context, tx world.WorldState) error {
		_, againRunKey, err := backup_flowgraph.EnsureStandingBackupRun(ctx, tx, env.sender, testClusterKey, graphOpts)
		if err != nil {
			return err
		}
		if againRunKey != env.runKey {
			t.Fatalf("restarted EnsureStandingBackupRun returned %q, want %q", againRunKey, env.runKey)
		}
		return nil
	})
	env.startDaemon()
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := runCount.Load(); got != 1 {
		t.Fatalf("runCount after same-window restart = %d, want 1", got)
	}

	// Verify explicit stale cursor replay is rejected by Flowgraph DeliverEvents.
	var staleResult flowgraph_run.DeliverEventsResult
	env.execTx(func(ctx context.Context, tx world.WorldState) error {
		var err error
		staleResult, err = flowgraph_run.DeliverEvents(ctx, tx, env.runKey, &flowgraph_run.DeliverEventsRequest{
			NodeId:     backup_flowgraph.ScheduleNodeID,
			Cursor:     flowgraph_timer.EncodeCursor(wantBaseline),
			NextCursor: flowgraph_timer.EncodeCursor(wantTick1),
			Events: []*flowgraph_run.DeliveredEvent{{
				ObjectKey: s4wave_backup.DefaultMachineProfileKey,
				EventId:   flowgraph_timer.TickEventID(wantTick1),
				Key:       s4wave_backup.DefaultMachineProfileKey,
				Port:      flowgraph_timer.EventPortName,
			}},
		})
		return err
	})
	if staleResult != flowgraph_run.DeliverEventsResult_DELIVER_EVENTS_RESULT_STALE_CURSOR {
		t.Fatalf("stale replay DeliverEvents = %s, want STALE_CURSOR", staleResult)
	}

	// Simulate daemon offline across 3 daily cron ticks, then restart: exactly one catch-up pass.
	env.stopDaemon()
	if err := os.WriteFile(filepath.Join(env.homeDir, "Documents", "notes.txt"), []byte("mac-backup-v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(3 * 24 * time.Hour)
	wantTick2 := time.Date(2026, 12, 31, 3, 0, 0, 0, time.UTC)
	env.startDaemon()
	env.waitFor("single catch-up pass after offline restart", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetCompletedPasses() == 2 && len(env.readRun().GetActivations()) == 0
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	if got := runCount.Load(); got != 2 {
		t.Fatalf("runCount after 3-day offline catch-up = %d, want 2", got)
	}
	snapKeys, err := s4wave_backup.ListBackupSnapshotKeys(env.ctx, env.tb.WorldState)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapKeys) != 2 {
		t.Fatalf("snapshot count = %d, want 2", len(snapKeys))
	}
	if gotCur, ok, err := flowgraph_timer.DecodeCursor(env.readRun().GetCursor()[backup_flowgraph.ScheduleNodeID]); err != nil || !ok || !gotCur.Equal(wantTick2) {
		t.Fatalf("cursor after catch-up = (%s, %v, %v), want %s", gotCur, ok, err, wantTick2)
	}
}

// TestStandingFlowgraphRepinScheduleUpdateAndClearPlacement verifies that
// updating schedule options on an existing standing run repins the standing run
// so the new schedule takes effect live, and clearing DeviceKey removes any
// stale placement edge on the backup Step.
func TestStandingFlowgraphRepinScheduleUpdateAndClearPlacement(t *testing.T) {
	// Boot the standing backup Flowgraph on a 24h interval with no initial placement.
	start := time.Date(2026, 12, 28, 0, 10, 0, 0, time.UTC)
	env := newBackupFlowgraphEnv(
		t,
		start,
		backup_flowgraph.ScheduleGraphOptions{Interval: 24 * time.Hour},
		func(runner *core_backup.BackupRunner, homeDir string, clock *fakeClock) *backup_flowgraph.CaptureExecutor {
			exec, err := backup_flowgraph.NewRunnerCaptureExecutor(
				runner,
				func(profileKey string) core_backup.RunOptions {
					return core_backup.RunOptions{
						HomeDir:          homeDir,
						MachineID:        "mac-test-1",
						MachineName:      "Test MacBook",
						ProfileObjectKey: profileKey,
						PersonalSpaceID:  "personal-space",
					}
				},
				nil,
				clock,
			)
			if err != nil {
				t.Fatal(err)
			}
			return exec
		},
	)

	// Wait for initial 00:00Z baseline cursor on the 24h schedule.
	wantBaseline := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	env.waitFor("24h baseline cursor", func() bool {
		got, ok, err := flowgraph_timer.DecodeCursor(env.readRun().GetCursor()[backup_flowgraph.ScheduleNodeID])
		return err == nil && ok && got.Equal(wantBaseline)
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}

	// Create a Device object, place the backup Step on it, and verify placement persists.
	const deviceKey = "device/mac-1"
	env.execTx(func(ctx context.Context, tx world.WorldState) error {
		obj, _, err := world.CreateWorldObject(ctx, tx, deviceKey, func(cursor *block.Cursor) error {
			cursor.SetBlock(&s4wave_device.Device{}, true)
			return nil
		})
		world.ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		if err := world_types.SetObjectType(ctx, tx, deviceKey, s4wave_device.DeviceTypeID); err != nil {
			return err
		}
		_, _, err = backup_flowgraph.EnsureStandingBackupRun(ctx, tx, env.sender, testClusterKey, backup_flowgraph.ScheduleGraphOptions{
			Interval:  24 * time.Hour,
			DeviceKey: deviceKey,
		})
		return err
	})
	placementsAfterSet, err := s4wave_flowgraph.ReadPlacements(env.ctx, env.tb.WorldState, env.graphKey)
	if err != nil {
		t.Fatal(err)
	}
	if placementsAfterSet[backup_flowgraph.BackupNodeID].First().GetObjectKey() != deviceKey {
		t.Fatalf("placement after set = %+v, want %q", placementsAfterSet, deviceKey)
	}

	// Reconfigure to a 1h interval and clear DeviceKey: placement clears and standing run repins.
	env.execTx(func(ctx context.Context, tx world.WorldState) error {
		_, _, err := backup_flowgraph.EnsureStandingBackupRun(ctx, tx, env.sender, testClusterKey, backup_flowgraph.ScheduleGraphOptions{
			Interval: time.Hour,
		})
		return err
	})
	placementsAfterClear, err := s4wave_flowgraph.ReadPlacements(env.ctx, env.tb.WorldState, env.graphKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(placementsAfterClear) != 0 {
		t.Fatalf("placements after clearing DeviceKey = %+v, want empty", placementsAfterClear)
	}

	// Advance clock by 50 minutes to 01:00Z: proves the repinned 1h schedule took effect live.
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	wantTick1 := time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC)
	env.clock.Advance(50 * time.Minute)
	env.waitFor("repinned 1h schedule pass", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetCompletedPasses() == 1 && len(env.readRun().GetActivations()) == 0
	})
	status := env.readStatus("")
	if status.GetLastTickId() != flowgraph_timer.TickEventID(wantTick1) {
		t.Fatalf("LastTickId after repin = %q, want %q", status.GetLastTickId(), flowgraph_timer.TickEventID(wantTick1))
	}
}

// TestStandingFlowgraphPreventsOverlappingPasses verifies that timer ticks
// arriving while a backup pass is still executing never spawn an overlapping
// concurrent backup pass and are coalesced cleanly once the active pass ends.
func TestStandingFlowgraphPreventsOverlappingPasses(t *testing.T) {
	// Synchronize pass 1 with a gate channel while measuring peak concurrency.
	var (
		inFlight      atomic.Int32
		maxConcurrent atomic.Int32
		totalStarted  atomic.Int32
		pass1Started  = make(chan struct{})
		releasePass1  = make(chan struct{})
		pass1Once     sync.Once
	)
	start := time.Date(2026, 12, 28, 0, 30, 0, 0, time.UTC)
	env := newBackupFlowgraphEnv(
		t,
		start,
		backup_flowgraph.ScheduleGraphOptions{Interval: time.Hour},
		func(runner *core_backup.BackupRunner, homeDir string, clock *fakeClock) *backup_flowgraph.CaptureExecutor {
			exec, err := backup_flowgraph.NewCaptureExecutor(backup_flowgraph.CaptureExecutorOptions{
				RunBackup: func(ctx context.Context, profileKey string) (*core_backup.RunResult, error) {
					cur := inFlight.Add(1)
					defer inFlight.Add(-1)
					for {
						prev := maxConcurrent.Load()
						if cur <= prev || maxConcurrent.CompareAndSwap(prev, cur) {
							break
						}
					}
					n := totalStarted.Add(1)
					if n == 1 {
						pass1Once.Do(func() { close(pass1Started) })
						select {
						case <-releasePass1:
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}
					return runner.Run(ctx, core_backup.RunOptions{
						HomeDir:          homeDir,
						MachineID:        "mac-test-1",
						MachineName:      "Test MacBook",
						ProfileObjectKey: profileKey,
						PersonalSpaceID:  "personal-space",
						Now:              clock.Now,
					})
				},
				Clock: clock,
			})
			if err != nil {
				t.Fatal(err)
			}
			return exec
		},
	)

	// Wait for baseline cursor, then trigger tick 1 (01:00Z) and hold pass 1 open.
	wantBaseline := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	env.waitFor("baseline cursor", func() bool {
		got, ok, err := flowgraph_timer.DecodeCursor(env.readRun().GetCursor()[backup_flowgraph.ScheduleNodeID])
		return err == nil && ok && got.Equal(wantBaseline)
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(30 * time.Minute)
	select {
	case <-pass1Started:
	case <-env.ctx.Done():
		t.Fatal("timed out waiting for pass 1 to start")
	}

	// Fire two more ticks (02:00Z and 03:00Z) while pass 1 is still running.
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	wantTick2 := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
	env.clock.Advance(time.Hour)
	env.waitFor("tick 2 queued in active inbox", func() bool {
		run := env.readRun()
		got, ok, err := flowgraph_timer.DecodeCursor(run.GetCursor()[backup_flowgraph.ScheduleNodeID])
		return err == nil && ok && got.Equal(wantTick2) && len(run.GetActivations()) == 1 && len(run.GetActivations()[0].GetInbox()) == 1
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	wantTick3 := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	env.clock.Advance(time.Hour)
	env.waitFor("tick 3 queued in active inbox", func() bool {
		run := env.readRun()
		got, ok, err := flowgraph_timer.DecodeCursor(run.GetCursor()[backup_flowgraph.ScheduleNodeID])
		return err == nil && ok && got.Equal(wantTick3) && len(run.GetActivations()) == 1 && len(run.GetActivations()[0].GetInbox()) == 2
	})
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("maxConcurrent while overlapping ticks arrived = %d, want 1", got)
	}
	if got := totalStarted.Load(); got != 1 {
		t.Fatalf("totalStarted while pass 1 blocked = %d, want 1", got)
	}

	// Release pass 1: overlapping ticks are coalesced and zero extra pass runs.
	close(releasePass1)
	env.waitFor("pass 1 settled after coalescing overlapping ticks", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetCompletedPasses() == 1 && len(env.readRun().GetActivations()) == 0
	})
	st1 := env.readStatus("")
	if st1.GetSkippedOverlappingPasses() != 2 {
		t.Fatalf("SkippedOverlappingPasses = %d, want 2", st1.GetSkippedOverlappingPasses())
	}
	if got := totalStarted.Load(); got != 1 {
		t.Fatalf("totalStarted after coalescing = %d, want 1", got)
	}

	// Advance to tick 4 (04:00Z) and verify pass 2 executes cleanly afterward.
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(time.Hour)
	env.waitFor("pass 2 after tick 4", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetCompletedPasses() == 2 && len(env.readRun().GetActivations()) == 0
	})
	if got := maxConcurrent.Load(); got != 1 {
		t.Fatalf("overall maxConcurrent = %d, want 1", got)
	}
}

// TestStandingFlowgraphSurfacesErrorWithoutCrashingSchedule verifies that an
// error in one backup pass is surfaced in ScheduleStatus without crashing or
// pausing the standing Flowgraph schedule, and the subsequent tick recovers.
func TestStandingFlowgraphSurfacesErrorWithoutCrashingSchedule(t *testing.T) {
	// Fail pass 1 with a transient disk error, then succeed on pass 2.
	var attempt atomic.Int32
	start := time.Date(2026, 12, 28, 0, 30, 0, 0, time.UTC)
	env := newBackupFlowgraphEnv(
		t,
		start,
		backup_flowgraph.ScheduleGraphOptions{Interval: time.Hour},
		func(runner *core_backup.BackupRunner, homeDir string, clock *fakeClock) *backup_flowgraph.CaptureExecutor {
			exec, err := backup_flowgraph.NewCaptureExecutor(backup_flowgraph.CaptureExecutorOptions{
				RunBackup: func(ctx context.Context, profileKey string) (*core_backup.RunResult, error) {
					if attempt.Add(1) == 1 {
						return nil, errors.New("external backup volume temporarily unavailable")
					}
					return runner.Run(ctx, core_backup.RunOptions{
						HomeDir:          homeDir,
						MachineID:        "mac-test-1",
						MachineName:      "Test MacBook",
						ProfileObjectKey: profileKey,
						PersonalSpaceID:  "personal-space",
						Now:              clock.Now,
					})
				},
				Clock: clock,
			})
			if err != nil {
				t.Fatal(err)
			}
			return exec
		},
	)

	// Wait for baseline cursor and trigger tick 1 (01:00Z), which fails.
	wantBaseline := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	env.waitFor("baseline cursor", func() bool {
		got, ok, err := flowgraph_timer.DecodeCursor(env.readRun().GetCursor()[backup_flowgraph.ScheduleNodeID])
		return err == nil && ok && got.Equal(wantBaseline)
	})
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(30 * time.Minute)
	env.waitFor("failed pass 1 surfaced", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetFailedPasses() == 1 && len(env.readRun().GetActivations()) == 0
	})

	// Confirm the error is surfaced while the standing run stays RUNNING.
	failedStatus := env.readStatus("")
	if failedStatus.GetLastError() != "external backup volume temporarily unavailable" || failedStatus.GetLastErrorUnixMs() <= 0 {
		t.Fatalf("failed status = %+v, want surfaced LastError and timestamp", failedStatus)
	}
	if failedStatus.GetCompletedPasses() != 0 {
		t.Fatalf("CompletedPasses after failure = %d, want 0", failedStatus.GetCompletedPasses())
	}
	runAfterFail := env.readRun()
	if runAfterFail.GetState() != s4wave_flowgraph.FlowgraphRunState_FLOWGRAPH_RUN_STATE_RUNNING {
		t.Fatalf("standing run state after failure = %s, want RUNNING", runAfterFail.GetState())
	}
	if got := runAfterFail.GetSettled()[backup_flowgraph.BackupNodeID].GetOutput(); got != backup_flowgraph.FailedPortName {
		t.Fatalf("settled output after failure = %q, want %q", got, backup_flowgraph.FailedPortName)
	}

	// Advance to tick 2 (02:00Z): schedule recovers automatically and seals snapshot.
	if err := env.clock.WaitActiveTimers(env.ctx, 1); err != nil {
		t.Fatal(err)
	}
	env.clock.Advance(time.Hour)
	env.waitFor("recovered pass 2 succeeded", func() bool {
		st := env.readStatus("")
		return st != nil && st.GetCompletedPasses() == 1 && len(env.readRun().GetActivations()) == 0
	})
	recovered := env.readStatus("")
	if recovered.GetLastError() != "" || recovered.GetFailedPasses() != 1 || recovered.GetLastSnapshotKey() == "" {
		t.Fatalf("recovered status = %+v, want cleared LastError, FailedPasses=1, and snapshot key", recovered)
	}
	if got := env.readRun().GetSettled()[backup_flowgraph.BackupNodeID].GetOutput(); got != backup_flowgraph.SucceededPortName {
		t.Fatalf("settled output after recovery = %q, want %q", got, backup_flowgraph.SucceededPortName)
	}
}

// TestCaptureExecutorSingleFlightAndStatusCodec verifies direct SingleFlight
// overlap protection, CaptureConfig and Protobuf ScheduleStatus serialization,
// nil-config handling in CaptureController, and honest LastProtectedUnixMs.
func TestCaptureExecutorSingleFlightAndStatusCodec(t *testing.T) {
	// Verify CaptureConfig JSON and VT round-trips.
	cfg := backup_flowgraph.NewCaptureConfig("backup/profile-a", "backup/status-a")
	raw, err := cfg.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	decodedCfg := &backup_flowgraph.CaptureConfig{}
	if err := decodedCfg.UnmarshalVT(raw); err != nil {
		t.Fatal(err)
	}
	if !cfg.EqualsConfig(decodedCfg) {
		t.Fatalf("decoded config = %+v, want %+v", decodedCfg, cfg)
	}

	// Verify SingleFlight blocks overlapping ExecutePass calls for the same profile.
	clock := newFakeClock(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC))
	started := make(chan struct{})
	release := make(chan struct{})
	exec, err := backup_flowgraph.NewCaptureExecutor(backup_flowgraph.CaptureExecutorOptions{
		RunBackup: func(ctx context.Context, profileKey string) (*core_backup.RunResult, error) {
			close(started)
			<-release
			return &core_backup.RunResult{
				SnapshotObjectKey: "backup/snapshot/s1",
				Snapshot: &s4wave_backup.BackupSnapshot{
					SnapshotId:    "s1",
					CreatedUnixMs: clock.Now().UnixMilli(),
				},
			}, nil
		},
		Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	done1 := make(chan *s4wave_backup.ScheduleStatus, 1)
	go func() {
		st, _, execErr := exec.ExecutePass(t.Context(), nil, "backup/profile-a", "backup/status-a", "tick-1")
		if execErr != nil {
			t.Errorf("pass 1 ExecutePass: %v", execErr)
		}
		done1 <- st
	}()
	<-started
	st2, port2, err := exec.ExecutePass(t.Context(), nil, "backup/profile-a", "backup/status-a", "tick-2")
	if err != nil {
		t.Fatalf("overlapping ExecutePass: %v", err)
	}
	if port2 != backup_flowgraph.SucceededPortName || st2.GetSkippedOverlappingPasses() != 1 || st2.GetCompletedPasses() != 0 {
		t.Fatalf("overlapping result = (%+v, %q), want SkippedOverlappingPasses=1 CompletedPasses=0", st2, port2)
	}
	close(release)
	st1 := <-done1
	if st1.GetCompletedPasses() != 1 || st1.GetLastProtectedUnixMs() != 0 || st1.GetProtectionState() != s4wave_backup.ProtectionState_PROTECTION_STATE_ONLY_ON_THIS_MAC {
		t.Fatalf("pass 1 status = %+v, want CompletedPasses=1 ONLY_ON_THIS_MAC LastProtectedUnixMs=0", st1)
	}

	// Verify Protobuf ScheduleStatus round-trip via MarshalVT and UnmarshalVT.
	encoded, err := st1.MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	roundTrip := &s4wave_backup.ScheduleStatus{}
	if err := roundTrip.UnmarshalVT(encoded); err != nil {
		t.Fatal(err)
	}
	if !roundTrip.EqualVT(st1) {
		t.Fatalf("ScheduleStatus round-trip = %+v, want %+v", roundTrip, st1)
	}

	// Verify CaptureController.Execute rejects nil handle cleanly even when conf is nil.
	ctrl := backup_flowgraph.NewCaptureController(logrus.NewEntry(logrus.New()), nil, exec, nil)
	if err := ctrl.Execute(t.Context()); err == nil {
		t.Fatal("CaptureController.Execute with nil conf and nil handle succeeded, want error")
	}
}
