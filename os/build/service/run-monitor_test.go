package os_build_service

import (
	"context"
	"testing"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	os_build "github.com/s4wave/spacewave/os/build"
	os_space "github.com/s4wave/spacewave/os/space"
)

// unreadableWorldState fails every object read and reports the calls that
// watch the World revision.
type unreadableWorldState struct {
	world.WorldState
	seqnoReads int
	stop       func()
	waited     bool
}

// GetSeqno counts the read and stops the watch after too many of them.
func (s *unreadableWorldState) GetSeqno(ctx context.Context) (uint64, error) {
	s.seqnoReads++
	if s.seqnoReads == 100 {
		s.stop()
	}
	return s.WorldState.GetSeqno(ctx)
}

// GetObject fails as an unreadable store does.
func (s *unreadableWorldState) GetObject(context.Context, string) (world.ObjectState, bool, error) {
	return nil, false, errors.New("store is unreadable")
}

// WaitSeqno records the wait and stops the watch.
func (s *unreadableWorldState) WaitSeqno(ctx context.Context, _ uint64) (uint64, error) {
	s.waited = true
	s.stop()
	return 0, context.Canceled
}

// TestMonitorRunLoopWaitsAfterAFailedInspection requires the run monitor to wait
// for the World to change after it could not read the run.
func TestMonitorRunLoopWaitsAfterAFailedInspection(t *testing.T) {
	// Watch a run whose child World cannot be read.
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tb.Release()
	ws := &unreadableWorldState{WorldState: tb.WorldState, stop: cancel}
	child, err := os_build.NewChildSpace(&os_build.ChildSpacePolicy{ChildSpaceID: "child"}, tb.Engine, ws, "")
	if err != nil {
		t.Fatal(err)
	}
	runner, err := os_build.NewRunner(tb.Logger, child, "forge/cluster/test", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	run := &managedRun{
		runID:    "run",
		plan:     &os_build.Plan{RunID: "run", JobKey: "forge/job/run"},
		device:   &os_space.ApprovedDevice{},
		runner:   runner,
		runSpace: &IsolatedRunSpace{Child: child, Release: func() {}},
	}

	// Require one inspection before the wait.
	s := &Service{le: tb.Logger, nowFn: time.Now}
	s.monitorRunLoop(ctx, run)
	if !ws.waited || ws.seqnoReads != 1 {
		t.Errorf("waited=%v after %d inspections, want a wait after 1", ws.waited, ws.seqnoReads)
	}
}
