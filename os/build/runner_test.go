package os_build_test

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/s4wave/spacewave/db/world"
	forge_cluster "github.com/s4wave/spacewave/forge/cluster"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	forge_testbed "github.com/s4wave/spacewave/forge/testbed"
	forge_world "github.com/s4wave/spacewave/forge/world"
	os_build "github.com/s4wave/spacewave/os/build"
)

// newRunnerWaitFixture creates a disposable in-memory child Space with Forge ops
// attached so tests can advance World seqnos without polling or external services.
func newRunnerWaitFixture(t *testing.T) (*forge_testbed.Testbed, *os_build.ChildSpace) {
	// Boot a disposable Forge World testbed and register Forge ops on its bus.
	t.Helper()
	ctx := t.Context()
	tb, err := forge_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	opc := world.NewLookupOpController(
		"forge-ops-runner-wait",
		tb.EngineID,
		world.NewSchema(forge_world.Types).LookupOp,
	)
	relOp, err := tb.Bus.AddController(ctx, opc, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(relOp)

	// Wrap the disposable World in a minimal ChildSpace boundary.
	policy := &os_build.ChildSpacePolicy{
		ChildSpaceID:        "child-space-runner-wait",
		ParentSpaceID:       "01testfixtureosbuild000002",
		WriteOutputPrefixes: []string{"forge/job/os-"},
		AllowedBackends:     map[string]struct{}{forge_sandbox.BackendBwrap: {}},
	}
	child, err := os_build.NewChildSpace(policy, tb.Engine, tb.WorldState, tb.Volume.GetPeerID())
	if err != nil {
		t.Fatal(err)
	}
	return tb, child
}

// TestRunnerWaitSeqnoOrWorkerLostConcurrentRace exercises concurrent World seqno
// advancement and Worker loss channel closure under -race to verify zero data
// races and clean goroutine join.
func TestRunnerWaitSeqnoOrWorkerLostConcurrentRace(t *testing.T) {
	// Boot a disposable child Space fixture for repeated concurrent race rounds.
	ctx := t.Context()
	tb, child := newRunnerWaitFixture(t)
	sender := tb.Volume.GetPeerID()

	// Race World commits against workerLostCh closure across 64 iterations.
	for i := range 64 {
		seq, err := tb.WorldState.GetSeqno(ctx)
		if err != nil {
			t.Fatalf("round %d get seqno: %v", i, err)
		}
		lostCh := make(chan struct{})
		runner, err := os_build.NewRunner(tb.Logger, child, "forge/cluster/race", nil, lostCh)
		if err != nil {
			t.Fatalf("round %d new runner: %v", i, err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			<-start
			clusterKey := "forge/cluster/race-" + strconv.Itoa(i)
			_, _, _ = forge_cluster.CreateCluster(ctx, tb.WorldState, clusterKey, "race", sender, sender)
		}()
		go func() {
			defer wg.Done()
			<-start
			close(lostCh)
		}()
		close(start)
		gotSeq, waitErr := runner.WaitSeqnoOrWorkerLost(ctx, seq+1)
		wg.Wait()
		if waitErr != nil && !errors.Is(waitErr, os_build.ErrWorkerLost) {
			t.Fatalf("round %d unexpected wait error: %v", i, waitErr)
		}
		if waitErr == nil && gotSeq < seq+1 {
			t.Fatalf("round %d seq = %d, want >= %d", i, gotSeq, seq+1)
		}
	}
}

// TestRunnerWaitSeqnoOrWorkerLostCancelAndJoin verifies fast-path checks,
// context cancellation, Worker loss cancellation, nil channel passthrough, and
// engine-closed error preservation.
func TestRunnerWaitSeqnoOrWorkerLostCancelAndJoin(t *testing.T) {
	// Boot a disposable child Space fixture and capture its current seqno.
	ctx := t.Context()
	tb, child := newRunnerWaitFixture(t)
	sender := tb.Volume.GetPeerID()
	seq, err := tb.WorldState.GetSeqno(ctx)
	if err != nil {
		t.Fatal(err)
	}

	// Verify already-closed workerLostCh returns ErrWorkerLost immediately.
	closedCh := make(chan struct{})
	close(closedCh)
	closedRunner, err := os_build.NewRunner(tb.Logger, child, "forge/cluster/closed", nil, closedCh)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := closedRunner.WaitSeqnoOrWorkerLost(ctx, seq+1); !errors.Is(err, os_build.ErrWorkerLost) {
		t.Fatalf("closed workerLostCh err = %v, want ErrWorkerLost", err)
	}

	// Verify an already-canceled context takes precedence over a closed workerLostCh.
	canceledCtx, cancelNow := context.WithCancel(ctx)
	cancelNow()
	if _, err := closedRunner.WaitSeqnoOrWorkerLost(canceledCtx, seq+1); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled", err)
	}

	// Verify canceling ctx while blocked unblocks and returns context.Canceled.
	openCh := make(chan struct{})
	openRunner, err := os_build.NewRunner(tb.Logger, child, "forge/cluster/open", nil, openCh)
	if err != nil {
		t.Fatal(err)
	}
	waitCtx, cancelWait := context.WithCancel(ctx)
	go cancelWait()
	if _, err := openRunner.WaitSeqnoOrWorkerLost(waitCtx, seq+1); !errors.Is(err, context.Canceled) {
		t.Fatalf("concurrent cancel err = %v, want context.Canceled", err)
	}

	// Verify closing workerLostCh while blocked aborts WaitSeqno and returns ErrWorkerLost.
	go close(openCh)
	if _, err := openRunner.WaitSeqnoOrWorkerLost(ctx, seq+1); !errors.Is(err, os_build.ErrWorkerLost) {
		t.Fatalf("concurrent worker loss err = %v, want ErrWorkerLost", err)
	}

	// Verify nil workerLostCh advances normally when the World commits.
	nilChRunner, err := os_build.NewRunner(tb.Logger, child, "forge/cluster/nil", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_, _, _ = forge_cluster.CreateCluster(ctx, tb.WorldState, "forge/cluster/advance", "advance", sender, sender)
	}()
	gotSeq, err := nilChRunner.WaitSeqnoOrWorkerLost(ctx, seq+1)
	if err != nil || gotSeq < seq+1 {
		t.Fatalf("nil workerLostCh wait = (%d, %v), want (>=%d, nil)", gotSeq, err, seq+1)
	}

	// Verify an already-reached seqno returns immediately without blocking.
	gotCur, err := nilChRunner.WaitSeqnoOrWorkerLost(ctx, gotSeq)
	if err != nil || gotCur < gotSeq {
		t.Fatalf("already-reached seqno wait = (%d, %v), want (>=%d, nil)", gotCur, err, gotSeq)
	}

	// Verify deadline expiration returns context.DeadlineExceeded rather than ErrWorkerLost.
	expiredCtx, cancelExpired := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancelExpired()
	openCh2 := make(chan struct{})
	runner2, err := os_build.NewRunner(tb.Logger, child, "forge/cluster/deadline", nil, openCh2)
	if err != nil {
		t.Fatal(err)
	}
	_, err = runner2.WaitSeqnoOrWorkerLost(expiredCtx, gotCur+1)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os_build.ErrWorkerLost) {
		t.Fatalf("expired deadline err = %v, want context.DeadlineExceeded", err)
	}
}
