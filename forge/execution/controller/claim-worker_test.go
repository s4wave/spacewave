package execution_controller

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

const (
	// claimWorkerEngineID is the counted mount of the testbed World.
	claimWorkerEngineID = "claim-worker-test"
	// claimWorkerTarget is a target that runs until it is interrupted.
	claimWorkerTarget = "test/claim-worker-target"
)

// claimWorkerFixture is a World with claimed Executions and no controllers.
type claimWorkerFixture struct {
	// tb runs the World and the controller factories.
	tb *world_testbed.Testbed
	// engine is the counted mount the controllers use.
	engine *countingEngine
	// peerID holds every claim.
	peerID peer.ID
	// keys are the Executions.
	keys []string
	// claims are the granted claims, indexed like keys.
	claims []*forge_execution.Claim
}

// newClaimWorkerFixture creates count Executions, each claimed until expiry for
// the controller that conf configures.
func newClaimWorkerFixture(t *testing.T, count int, expiry time.Time) *claimWorkerFixture {
	// Start World services.
	t.Helper()
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)

	// Register the Execution transactions.
	f := &claimWorkerFixture{tb: tb, engine: &countingEngine{Engine: tb.Engine}, peerID: tb.Volume.GetPeerID()}
	release, err := tb.Bus.AddController(ctx, world.NewLookupOpController("claim-worker-test-ops", tb.EngineID, world.NewSchema(execution_tx.TxTypes).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)

	// Mount the counted engine that the controllers write through.
	releaseEngine, err := tb.Bus.AddController(ctx, world.NewEngineController(claimWorkerEngineID, f.engine), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(releaseEngine)

	// Register the target and the factory whose controllers share a claimWorker.
	registry := space_exec.NewRegistry()
	registry.Register(claimWorkerTarget, func(context.Context, *logrus.Entry, world.WorldState, forge_target.ExecControllerHandle, forge_target.InputMap, []byte) (space_exec.Handler, error) {
		return blockingHandler{}, nil
	})
	for _, factory := range space_exec.BridgeFactories(registry) {
		tb.StaticResolver.AddFactory(factory)
	}
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus))

	// Create each Execution and grant its claim.
	for i := range count {
		key := "test/claim-worker/" + strconv.Itoa(i)
		_, err := forge_execution.CreateExecutionWithTarget(ctx, tb.WorldState, f.peerID, key, f.peerID, forge_target.NewValueSet(), &forge_target.Target{
			Exec: &forge_target.Exec{Controller: &configset_proto.ControllerConfig{Id: claimWorkerTarget, Rev: 1}},
		}, nil, timestamp.Now())
		if err != nil {
			t.Fatal(err)
		}
		f.keys = append(f.keys, key)
		f.apply(t, i, execution_tx.NewTxStart(f.peerID, expiry, f.conf(i).GetClaimId()))
		f.claims = append(f.claims, f.claim(t, i))
	}
	return f
}

// conf configures the controller of Execution i with the short test lease.
func (f *claimWorkerFixture) conf(i int) *Config {
	conf := NewConfig(claimWorkerEngineID, f.keys[i], f.peerID, &forge_target.InputWorld{EngineId: claimWorkerEngineID})
	conf.ClaimLease = leaseLossClaimLease.String()
	return conf
}

// claim reads the committed claim of Execution i.
func (f *claimWorkerFixture) claim(t *testing.T, i int) *forge_execution.Claim {
	// Copy the claim out of the decoded Execution, which the cache may share.
	t.Helper()
	state, err := world.LookupObjectBody[forge_execution.Execution](t.Context(), f.tb.WorldState, f.keys[i])
	if err != nil {
		t.Fatal(err)
	}
	return state.GetClaim().CloneVT()
}

// apply applies an operation to Execution i outside the counted engine.
func (f *claimWorkerFixture) apply(t *testing.T, i int, op *execution_tx.Tx) {
	// Apply the operation as the peer that holds the claims.
	t.Helper()
	obj, err := world.MustGetObject(t.Context(), f.tb.WorldState, f.keys[i])
	if err != nil {
		t.Fatal(err)
	}
	defer world.ReleaseObjectState(obj)
	applyClaimed(t, f.peerID, obj, op)
}

// reclaim moves Execution i to a new epoch as a competing controller does.
func (f *claimWorkerFixture) reclaim(t *testing.T, i int, expiry time.Time) {
	t.Helper()
	observed := f.claims[i].GetLeaseExpiresAt().AsTime()
	op := execution_tx.NewTxReclaim(f.keys[i], f.peerID, "competing-claim", f.claims[i].GetEpoch(), observed, expiry, nil)
	if _, _, err := f.tb.WorldState.ApplyWorldOp(t.Context(), op, f.peerID); err != nil {
		t.Fatal(err)
	}
}

// acquire references a claimWorker on the counted engine for the test.
func (f *claimWorkerFixture) acquire(t *testing.T) *claimWorker {
	t.Helper()
	w, release := newClaimWorkers(f.tb.Bus).acquire(f.tb.Logger, claimWorkerKey{engineID: claimWorkerEngineID})
	t.Cleanup(release)
	return w
}

// startRenewals renews every claim at once and returns a function that waits for
// the outcomes. Lease i renews under ctxs[i], or the test context.
func (f *claimWorkerFixture) startRenewals(t *testing.T, w *claimWorker, expiry time.Time, ctxs map[int]context.Context) func() []error {
	// Renew each claim on its own goroutine, as each lease does.
	outcomes := make([]error, len(f.keys))
	var wg sync.WaitGroup
	for i := range f.keys {
		ctx := t.Context()
		if override := ctxs[i]; override != nil {
			ctx = override
		}
		wg.Go(func() { outcomes[i] = w.renew(ctx, f.keys[i], f.claims[i], expiry, f.peerID) })
	}
	return func() []error {
		wg.Wait()
		return outcomes
	}
}

// startControllers runs the production controller of every Execution.
func (f *claimWorkerFixture) startControllers(t *testing.T) {
	t.Helper()
	for i := range f.keys {
		_, ref, err := StartControllerWithConfig(t.Context(), f.tb.Bus, f.conf(i))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(ref.Release)
	}
}

// TestWorkerRenewsClaimsInOneTransaction renews 151 claims at once, three of
// which cannot renew. The others must commit in one transaction, and each refusal
// must reach only its own lease.
func TestWorkerRenewsClaimsInOneTransaction(t *testing.T) {
	const count, stale, foreign, absent = 151, 3, 70, 150
	synctest.Test(t, func(t *testing.T) {
		// Replace one claim, forge another's identity and lose a third Execution.
		start := time.Now()
		f := newClaimWorkerFixture(t, count, start.Add(time.Minute))
		f.reclaim(t, stale, start.Add(time.Hour))
		f.claims[foreign].ClaimId = "another-claim"
		f.keys[absent] = "test/claim-worker/absent"

		// Renew every claim together.
		expiry := start.Add(10 * time.Minute)
		outcomes := f.startRenewals(t, f.acquire(t), expiry, nil)()

		// Require one transaction for the whole Worker.
		if got := f.engine.writes.Load(); got != 1 {
			t.Fatalf("%d renewals used %d write transactions, want 1", count, got)
		}

		// Require each refusal to reach its own lease, and no other.
		if _, ok := errors.AsType[*execution_tx.StaleClaimEpochError](outcomes[stale]); !ok {
			t.Fatalf("replaced epoch renewal = %v, want StaleClaimEpochError", outcomes[stale])
		}
		if _, ok := errors.AsType[*execution_tx.ClaimHeldError](outcomes[foreign]); !ok {
			t.Fatalf("foreign claim renewal = %v, want ClaimHeldError", outcomes[foreign])
		}
		if !errors.Is(outcomes[absent], world.ErrObjectNotFound) {
			t.Fatalf("absent execution renewal = %v, want ErrObjectNotFound", outcomes[absent])
		}
		for i, err := range outcomes {
			if i == stale || i == foreign || i == absent {
				continue
			}
			if err != nil {
				t.Fatalf("renewal %d = %v", i, err)
			}
			if claim := f.claim(t, i); claim.GetEpoch() != 1 || !claim.GetLeaseExpiresAt().AsTime().Equal(expiry) {
				t.Fatalf("claim %d after renewal = %v, want epoch 1 until %s", i, claim, expiry)
			}
		}

		// Require the refused renewals to leave the committed claims unchanged.
		if claim := f.claim(t, stale); claim.GetEpoch() != 2 || claim.GetClaimId() != "competing-claim" ||
			!claim.GetLeaseExpiresAt().AsTime().Equal(start.Add(time.Hour)) {
			t.Fatalf("stale renewal changed the new claim to %v", claim)
		}
		if got := f.claim(t, foreign).GetLeaseExpiresAt().AsTime(); !got.Equal(start.Add(time.Minute)) {
			t.Fatalf("foreign renewal moved the lease to %s", got)
		}
	})
}

// TestBrokenRenewalIsSetAside gives one renewal a sender the Execution refuses,
// which ends its transaction. The other leases of the batch must still renew.
func TestBrokenRenewalIsSetAside(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Build a batch whose second renewal has the wrong sender.
		start := time.Now()
		f := newClaimWorkerFixture(t, 4, start.Add(time.Minute))
		w, expiry := f.acquire(t), start.Add(10*time.Minute)
		batch := make([]*claimRenewal, len(f.keys))
		for i := range batch {
			batch[i] = &claimRenewal{
				ctx: t.Context(), objectKey: f.keys[i], sender: f.peerID,
				op: execution_tx.NewTxRenewClaim(f.claims[i], expiry), done: make(chan error, 1),
			}
		}
		batch[1].sender = peer.ID("another-peer")
		w.renewBatch(batch)

		// Require only that renewal to fail.
		for i, r := range batch {
			if err := <-r.done; (err != nil) != (i == 1) {
				t.Fatalf("renewal %d = %v", i, err)
			}
			if renewed := f.claim(t, i).GetLeaseExpiresAt().AsTime().Equal(expiry); renewed == (i == 1) {
				t.Fatalf("renewal %d committed = %v", i, renewed)
			}
		}
	})
}

// TestFencedLeaseLeavesQueuedBatch ends leases while their batch waits for the
// World's writer. An ended lease must return at once and must not be extended, and
// a batch with no lease left must leave the writer queue.
func TestFencedLeaseLeavesQueuedBatch(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Hold the writer while a batch queues behind it.
		start := time.Now()
		f := newClaimWorkerFixture(t, 3, start.Add(time.Minute))
		w, expiry := f.acquire(t), start.Add(10*time.Minute)
		holder, err := f.tb.Engine.NewTransaction(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		fencedCtx, fence := context.WithCancel(t.Context())
		wait := f.startRenewals(t, w, expiry, map[int]context.Context{0: fencedCtx})
		time.Sleep(time.Second)
		if got := f.engine.waiting.Load(); got != 1 {
			t.Fatalf("%d writers queued for one Worker, want 1", got)
		}

		// Fence one lease, then let the batch commit without it.
		fence()
		synctest.Wait()
		holder.Discard()
		outcomes := wait()
		if !errors.Is(outcomes[0], context.Canceled) || outcomes[1] != nil || outcomes[2] != nil {
			t.Fatalf("renewals = %v, want only the first canceled", outcomes)
		}
		for i := range f.keys {
			if renewed := f.claim(t, i).GetLeaseExpiresAt().AsTime().Equal(expiry); renewed == (i == 0) {
				t.Fatalf("lease %d extended = %v", i, renewed)
			}
		}

		// Fence every lease of the next batch while the writer is held again.
		writes := f.engine.writes.Load()
		if holder, err = f.tb.Engine.NewTransaction(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		defer holder.Discard()
		allCtx, fenceAll := context.WithCancel(t.Context())
		wait = f.startRenewals(t, w, expiry, map[int]context.Context{0: allCtx, 1: allCtx, 2: allCtx})
		time.Sleep(time.Second)
		fenceAll()
		wait()
		synctest.Wait()
		if queued, got := f.engine.waiting.Load(), f.engine.writes.Load(); queued != 0 || got != writes {
			t.Fatalf("abandoned batch left %d writers and opened %d transactions", queued, got-writes)
		}
	})
}

// TestControllersShareRenewalCadence runs production controllers claimed at
// different times. Each cadence must cost their Worker one write transaction, and
// every Execution must stay under its first claim.
func TestControllersShareRenewalCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Start the controllers at different points of the cadence.
		const count, cadences = 12, 5
		f := newClaimWorkerFixture(t, count, time.Now().Add(leaseLossClaimLease))
		for i := range f.keys {
			_, ref, err := StartControllerWithConfig(t.Context(), f.tb.Bus, f.conf(i))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(ref.Release)
			time.Sleep(100 * time.Millisecond)
		}

		// Count the writes of whole cadences once every lease has joined.
		time.Sleep(leaseLossClaimLease / 3)
		synctest.Wait()
		before := f.engine.writes.Load()
		time.Sleep(cadences * leaseLossClaimLease / 3)
		synctest.Wait()
		if got := f.engine.writes.Load() - before; got != cadences {
			t.Fatalf("%d executions used %d write transactions in %d cadences", count, got, cadences)
		}
		for i := range f.keys {
			if claim := f.claim(t, i); claim.GetEpoch() != 1 || claim.LeaseExpired(time.Now()) {
				t.Fatalf("claim %d = %v at %s, want live at epoch 1", i, claim, time.Now())
			}
		}
	})
}

// TestReclaimsAreBounded expires many claims while the World's writer is held.
// Only the admitted reclaims may queue for the writer, and every Execution must
// recover under the next epoch once the writer is free.
func TestReclaimsAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Observe claims that expire while another writer holds the World.
		const count = 12
		expiry := time.Now().Add(time.Second)
		f := newClaimWorkerFixture(t, count, expiry)
		f.startControllers(t)
		holder, err := f.tb.Engine.NewTransaction(t.Context(), true)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if got := f.engine.waiting.Load(); got != maxConcurrentReclaims {
			t.Fatalf("%d of %d reclaims queued for the writer, want %d", got, count, maxConcurrentReclaims)
		}

		// Release the writer and require each claim to move by one epoch.
		holder.Discard()
		time.Sleep(time.Second)
		synctest.Wait()
		for i := range f.keys {
			if claim := f.claim(t, i); claim.GetEpoch() != 2 || claim.LeaseExpired(time.Now()) {
				t.Fatalf("claim %d after recovery = %v, want live at epoch 2", i, claim)
			}
		}
	})
}

// TestReclaimSkipsChangedClaim reclaims a claim that another controller already
// replaced. It must not queue for the World's writer.
func TestReclaimSkipsChangedClaim(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		// Replace the claim that the controller observed expired.
		start := time.Now()
		f := newClaimWorkerFixture(t, 1, start.Add(time.Second))
		f.reclaim(t, 0, start.Add(time.Hour))
		ctrl := NewController(f.tb.Logger, f.tb.Bus, f.conf(0))
		t.Cleanup(func() { _ = ctrl.Close() })
		ctrl.busEngine.SetContext(t.Context())

		// Require the late reclaim to leave the new claim without a write.
		if err := ctrl.reclaimExpiredClaim(t.Context(), &reclaimableClaim{peerID: f.peerID, claim: f.claims[0]}); err != nil {
			t.Fatal(err)
		}
		if got := f.engine.writes.Load(); got != 0 {
			t.Fatalf("late reclaim opened %d write transactions", got)
		}
		if claim := f.claim(t, 0); claim.GetEpoch() != 2 || claim.GetClaimId() != "competing-claim" {
			t.Fatalf("late reclaim changed the claim to %v", claim)
		}
	})
}

// TestRenewalCadenceAndReclaimSpread bounds the times that the shared cadence and
// the reclaim spread choose.
func TestRenewalCadenceAndReclaimSpread(t *testing.T) {
	// Require every lease of a Worker to renew at one time within a third of it.
	const lease = forge_execution.DefaultClaimLease
	w := &claimWorker{phase: hashParts("engine", "worker", "peer")}
	now := time.Unix(1_700_000_000, 123)
	tick := w.nextRenewal(now, lease)
	for step := range 100 {
		at := now.Add(time.Duration(step) * lease / 30)
		next := w.nextRenewal(at, lease)
		if wait := next.Sub(at); wait <= 0 || wait > lease/3 {
			t.Fatalf("renewal at %s waits %s, want within (0, %s]", at, wait, lease/3)
		}
		if next.Sub(tick)%(lease/3) != 0 {
			t.Fatalf("renewal %s left the cadence of %s", next, tick)
		}
	}

	// Require reclaims to stay within the clock-skew allowance and to spread.
	early, late := 0, 0
	for i := range 151 {
		delay := reclaimDelay("claim", strconv.Itoa(i), 1, lease)
		if delay < 0 || delay >= forge_execution.ClaimClockSkew {
			t.Fatalf("reclaim delay %s is outside [0, %s)", delay, forge_execution.ClaimClockSkew)
		}
		if delay < forge_execution.ClaimClockSkew/2 {
			early++
		} else {
			late++
		}
	}
	if early < 40 || late < 40 {
		t.Fatalf("reclaims cluster: %d early, %d late", early, late)
	}
	if delay := reclaimDelay("claim", "key", 1, time.Nanosecond); delay != 0 {
		t.Fatalf("delay of an indivisible lease = %s", delay)
	}
}
