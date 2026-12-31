package execution_controller

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// leaseLossClaimLease renews within 3s of a grant and fences 4s after it.
const leaseLossClaimLease = 9 * time.Second

// leaseLossFixture is a World with one Execution whose target is a
// leaseLossHandler. No controller runs until a test starts one.
type leaseLossFixture struct {
	// tb runs the World and the controller factories.
	tb *world_testbed.Testbed
	// handler is the Execution's target.
	handler *leaseLossHandler
	// conf configures the Execution's controller.
	conf *Config
}

// newLeaseLossFixture creates a pending Execution whose first run is first.
func newLeaseLossFixture(t *testing.T, first func(context.Context) error) *leaseLossFixture {
	// Start World services and register the Execution transactions.
	t.Helper()
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	release, err := tb.Bus.AddController(ctx, world.NewLookupOpController("lease-loss-test-ops", tb.EngineID, world.NewSchema(execution_tx.TxTypes).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Register the target through the production bridge.
	const configID = "test/lease-loss-target"
	handler := &leaseLossHandler{runs: new(atomic.Int32), started: make(chan struct{}), drained: make(chan struct{}), first: first}
	registry := space_exec.NewRegistry()
	registry.Register(configID, func(context.Context, *logrus.Entry, world.WorldState, forge_target.ExecControllerHandle, forge_target.InputMap, []byte) (space_exec.Handler, error) {
		return handler, nil
	})
	for _, factory := range space_exec.BridgeFactories(registry) {
		tb.StaticResolver.AddFactory(factory)
	}
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus))

	// Create the Execution and configure its controller with a short lease.
	peerID := tb.Volume.GetPeerID()
	const key = "test/lease-loss-execution"
	_, err = forge_execution.CreateExecutionWithTarget(ctx, tb.WorldState, peerID, key, peerID, forge_target.NewValueSet(), &forge_target.Target{
		Exec: &forge_target.Exec{Controller: &configset_proto.ControllerConfig{Id: configID, Rev: 1}},
	}, nil, timestamp.Now())
	if err != nil {
		t.Fatal(err)
	}
	conf := NewConfig(tb.EngineID, key, peerID, &forge_target.InputWorld{EngineId: tb.EngineID})
	conf.ClaimLease = leaseLossClaimLease.String()
	return &leaseLossFixture{tb: tb, handler: handler, conf: conf}
}

// waitLeaseLost holds a target until its lease or cancellation interrupts it.
func waitLeaseLost(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

// TestEndedRunReclaimsOnSinglePeer runs one controller with no other peer and
// requires an unsettled run to be replaced under a new epoch once its lease
// expires, and a renewed run to settle under its first claim.
func TestEndedRunReclaimsOnSinglePeer(t *testing.T) {
	for _, tc := range []struct {
		// name identifies how the first run ends.
		name string
		// first is the first run's behavior.
		first func(context.Context) error
		// interrupt acts on the World after the first run starts. It returns once
		// the first run drained.
		interrupt func(t *testing.T, tb *world_testbed.Testbed, obj world.ObjectState, claim *forge_execution.Claim, drained <-chan struct{})
		// epoch is the claim epoch that settles the Execution.
		epoch uint64
		// runs is the number of target starts.
		runs int32
		// canceled requires a canceled result instead of success.
		canceled bool
	}{
		{name: "blocked renewal", first: waitLeaseLost, interrupt: blockRenewal, epoch: 2, runs: 2},
		{name: "renewal commits after the fence", first: waitLeaseLost, interrupt: renewAfterFence, epoch: 2, runs: 2},
		{
			name: "canceled target fails to drain",
			first: func(ctx context.Context) error {
				<-ctx.Done()
				return errors.New("drain failed")
			},
			interrupt: cancelExecution,
			epoch:     2,
			runs:      1,
			canceled:  true,
		},
		{
			name: "renewed lease",
			first: func(ctx context.Context) error {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(3 * leaseLossClaimLease):
					return nil
				}
			},
			interrupt: func(_ *testing.T, _ *world_testbed.Testbed, _ world.ObjectState, _ *forge_execution.Claim, drained <-chan struct{}) {
				<-drained
			},
			epoch: 1,
			runs:  1,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				// Start the only controller of a new Execution.
				f := newLeaseLossFixture(t, tc.first)
				ctx, tb, handler := t.Context(), f.tb, f.handler
				_, ref, err := StartControllerWithConfig(ctx, tb.Bus, f.conf)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(ref.Release)
				<-handler.started

				// End the first run and record the lease that then fences its claim.
				state, obj, err := forge_execution.LookupExecution(ctx, tb.WorldState, f.conf.GetObjectKey())
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { world.ReleaseObjectState(obj) })
				tc.interrupt(t, tb, obj, state.GetClaim(), handler.drained)

				// Read the lease the ended run left behind before a reclaim replaces it.
				state, endedObj, err := forge_execution.LookupExecution(ctx, tb.WorldState, f.conf.GetObjectKey())
				world.ReleaseObjectState(endedObj)
				if err != nil {
					t.Fatal(err)
				}
				expiry := state.GetClaim().GetLeaseExpiresAt().AsTime()

				// Bound settlement in injected time, so a wedged controller fails.
				waitCtx, stop := context.WithTimeout(ctx, time.Minute)
				defer stop()
				state, err = forge_execution.WaitExecutionComplete(waitCtx, tb.Logger, tb.WorldState, f.conf.GetObjectKey())
				if err != nil {
					t.Fatal(err)
				}

				// Require the expected claim, target starts and result.
				if claim := state.GetClaim(); !ownsClaim(f.conf.GetClaimId(), claim) || claim.GetEpoch() != tc.epoch {
					t.Fatalf("settled claim = %v, want owner %q at epoch %d", claim, f.conf.GetClaimId(), tc.epoch)
				}
				if got := handler.runs.Load(); got != tc.runs {
					t.Fatalf("target runs = %d, want %d", got, tc.runs)
				}
				if res := state.GetResult(); res.GetCanceled() != tc.canceled || res.IsSuccessful() == tc.canceled {
					t.Fatalf("execution result = %v, want canceled %v", res, tc.canceled)
				}

				// Require a reclaim to wait for the ended claim's committed expiry.
				if tc.epoch > 1 {
					reclaimed := state.GetClaim().GetLeaseExpiresAt().AsTime().Add(-leaseLossClaimLease)
					if reclaimed.Before(expiry) {
						t.Fatalf("reclaimed at %s, before the lease expired at %s", reclaimed, expiry)
					}
				}
			})
		})
	}
}

// TestEndedRunStaysEndedAcrossRestart restarts the routines of a controller whose
// target failed to drain, before its control loop observes the ended run. The
// restart must not settle the Execution under the epoch the run gave up.
func TestEndedRunStaysEndedAcrossRestart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Claim the Execution as the controller under test.
		f := newLeaseLossFixture(t, func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("drain failed")
		})
		ctx, tb, peerID, key := t.Context(), f.tb, f.tb.Volume.GetPeerID(), f.conf.GetObjectKey()
		obj, err := world.MustGetObject(ctx, tb.WorldState, key)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { world.ReleaseObjectState(obj) })
		applyClaimed(t, peerID, obj, execution_tx.NewTxStart(peerID, time.Now().Add(leaseLossClaimLease), f.conf.GetClaimId()))

		// Run the routine without the control loop, which this test drives by hand.
		ctrl := NewController(tb.Logger, tb.Bus, f.conf)
		t.Cleanup(func() { _ = ctrl.Close() })
		ctrl.busEngine.SetContext(ctx)
		ctrl.execRoutine.SetContext(ctx, true)
		process := func() {
			// Reconcile the Execution's current revision once.
			t.Helper()
			ref, rev, err := obj.GetRootRef(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := ctrl.ProcessState(ctx, tb.Logger, tb.WorldState, obj, ref, rev); err != nil {
				t.Fatal(err)
			}
		}
		process()
		<-f.handler.started

		// Cancel the target, which then fails to drain and ends the run.
		applyClaimed(t, peerID, obj, execution_tx.NewTxCancel())
		process()
		<-f.handler.drained
		synctest.Wait()

		// Restart as Controller.Execute does after its control loop fails.
		restartCtx, stop := context.WithCancel(ctx)
		defer stop()
		ctrl.execRoutine.SetContext(restartCtx, true)
		synctest.Wait()

		// Require the ended epoch to leave the Execution for the reclaim.
		state, stateObj, err := forge_execution.LookupExecution(ctx, tb.WorldState, key)
		world.ReleaseObjectState(stateObj)
		if err != nil {
			t.Fatal(err)
		}
		if got := state.GetExecutionState(); got != forge_execution.State_ExecutionState_CANCELING {
			t.Fatalf("state after restart = %s under epoch %d, want CANCELING", got, state.GetClaim().GetEpoch())
		}
	})
}

// blockRenewal holds the World's writer slot past the fence and writes nothing,
// so no World change follows the lease loss.
func blockRenewal(t *testing.T, tb *world_testbed.Testbed, _ world.ObjectState, _ *forge_execution.Claim, drained <-chan struct{}) {
	// Release the writer slot without a commit once the fenced target drained.
	tx, err := tb.Engine.NewTransaction(t.Context(), true)
	if err != nil {
		t.Fatal(err)
	}
	<-drained
	tx.Discard()
}

// renewAfterFence extends the claim after its run ended, as a renewal whose
// commit outlives the fence does.
func renewAfterFence(t *testing.T, tb *world_testbed.Testbed, obj world.ObjectState, claim *forge_execution.Claim, drained <-chan struct{}) {
	// Lose the lease, then commit the late extension under the same epoch.
	blockRenewal(t, tb, obj, claim, drained)
	applyClaimed(t, tb.Volume.GetPeerID(), obj, execution_tx.NewTxRenewClaim(claim, time.Now().Add(leaseLossClaimLease)))
}

// cancelExecution commits durable cancellation and waits for the target to end.
func cancelExecution(t *testing.T, tb *world_testbed.Testbed, obj world.ObjectState, _ *forge_execution.Claim, drained <-chan struct{}) {
	applyClaimed(t, tb.Volume.GetPeerID(), obj, execution_tx.NewTxCancel())
	<-drained
}

// applyClaimed applies a transaction to the Execution as its claimed peer.
func applyClaimed(t *testing.T, peerID peer.ID, obj world.ObjectState, tx *execution_tx.Tx) {
	t.Helper()
	if _, _, err := obj.ApplyObjectOp(t.Context(), tx, peerID); err != nil {
		t.Fatal(err)
	}
}
