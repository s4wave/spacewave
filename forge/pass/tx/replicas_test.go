package pass_tx_test

import (
	"context"
	"crypto/rand"
	"errors"
	"testing"
	"time"

	boilerplate_controller "github.com/aperturerobotics/controllerbus/example/boilerplate/controller"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	forge_lib_kvtx "github.com/s4wave/spacewave/forge/lib/kvtx"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	pass_tx "github.com/s4wave/spacewave/forge/pass/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	target_mock "github.com/s4wave/spacewave/forge/target/mock"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/crypto"
	"github.com/s4wave/spacewave/net/peer"
)

// replicaPassKey locates the Pass each replica test starts.
const replicaPassKey = "test/pass/replicas"

// replicaFixture holds a running Pass and the peers of its Executions.
type replicaFixture struct {
	// ctx bounds the World operations to the test.
	ctx context.Context
	// ws holds the Pass and its Executions.
	ws world.WorldState
	// sender owns the Pass.
	sender peer.ID
	// peers are the Execution peers the test may use.
	peers []peer.ID
}

// newReplicaFixture starts a Pass of the given replica count with one Execution
// for each of the first started peers.
func newReplicaFixture(t *testing.T, replicas uint32, started int) *replicaFixture {
	// Start a World with the controllers the mock target names.
	t.Helper()
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	tb.StaticResolver.AddFactory(boilerplate_controller.NewFactory(tb.Bus))
	tb.StaticResolver.AddFactory(forge_lib_kvtx.NewFactory(tb.Bus))

	// Generate the Execution peers.
	f := &replicaFixture{ctx: ctx, ws: tb.WorldState, sender: tb.Volume.GetPeerID()}
	for range 3 {
		_, pub, err := crypto.GenerateEd25519Key(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		id, err := peer.IDFromPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		f.peers = append(f.peers, id)
	}

	// Create the Pass.
	target, err := target_mock.ResolveMockTarget(ctx, tb.Bus)
	if err != nil {
		t.Fatal(err)
	}
	passObject, _, err := forge_pass.CreatePassWithTarget(
		ctx, f.ws, f.sender, replicaPassKey, forge_target.NewValueSet(), target,
		1, replicas, f.sender.String(), nil, timestamp.Now(),
	)
	world.ReleaseObjectState(passObject)
	if err != nil {
		t.Fatal(err)
	}

	// Start it with its first Executions.
	f.apply(t, pass_tx.NewTxStart(replicaPassKey, f.specs(f.peers[:started]...), true))
	return f
}

// apply applies one Pass transaction as the Pass owner.
func (f *replicaFixture) apply(t *testing.T, tx *pass_tx.Tx) {
	t.Helper()
	if _, _, err := f.ws.ApplyWorldOp(f.ctx, tx, f.sender); err != nil {
		t.Fatal(err)
	}
}

// specs returns one Execution spec per peer.
func (f *replicaFixture) specs(peers ...peer.ID) []*pass_tx.ExecSpec {
	specs := make([]*pass_tx.ExecSpec, len(peers))
	for i, id := range peers {
		specs[i] = &pass_tx.ExecSpec{PeerId: id.String()}
	}
	return specs
}

// createExecutions adds Executions for peers without clearing the list.
func (f *replicaFixture) createExecutions(t *testing.T, peers ...peer.ID) {
	t.Helper()
	tx := pass_tx.NewTxCreateExecSpecs(replicaPassKey)
	tx.TxCreateExecSpecs.ExecSpecs = f.specs(peers...)
	f.apply(t, tx)
}

// complete claims the peer's Execution and finishes it with result.
func (f *replicaFixture) complete(t *testing.T, id peer.ID, result *forge_value.Result) {
	// Open the peer's Execution.
	t.Helper()
	obj, err := world.MustGetObject(f.ctx, f.ws, forge_pass.BuildPassExecutionObjKey(replicaPassKey, id.String()))
	defer world.ReleaseObjectState(obj)
	if err != nil {
		t.Fatal(err)
	}

	// Claim it, then record its result.
	claim := &forge_execution.Claim{ClaimId: "replica-test", Epoch: 1}
	for _, tx := range []*execution_tx.Tx{
		execution_tx.NewTxStart(id, time.Now().Add(time.Hour), claim.GetClaimId()),
		execution_tx.NewTxComplete(result, claim),
	} {
		if _, _, err := obj.ApplyObjectOp(f.ctx, tx, id); err != nil {
			t.Fatal(err)
		}
	}
}

// states returns the lifecycle state of every Execution by its peer.
func (f *replicaFixture) states(t *testing.T) map[string]forge_execution.State {
	t.Helper()
	executions, _, err := forge_pass.CollectPassExecutions(f.ctx, f.ws, replicaPassKey)
	if err != nil {
		t.Fatal(err)
	}
	states := make(map[string]forge_execution.State, len(executions))
	for _, execution := range executions {
		states[execution.GetPeerId()] = execution.GetExecutionState()
	}
	return states
}

// TestCreateExecSpecsKeepsOtherReplicas checks that adding a replica leaves the
// completed and pending Executions of other peers in place.
func TestCreateExecSpecsKeepsOtherReplicas(t *testing.T) {
	// Finish one of two replicas.
	f := newReplicaFixture(t, 3, 2)
	f.complete(t, f.peers[0], forge_value.NewResultWithSuccess())

	// Add the third replica.
	f.createExecutions(t, f.peers[2])

	// Require the finished and the pending sibling beside the new Execution.
	states := f.states(t)
	want := map[string]forge_execution.State{
		f.peers[0].String(): forge_execution.State_ExecutionState_COMPLETE,
		f.peers[1].String(): forge_execution.State_ExecutionState_PENDING,
		f.peers[2].String(): forge_execution.State_ExecutionState_PENDING,
	}
	if len(states) != len(want) {
		t.Fatalf("executions = %v, want %v", states, want)
	}
	for id, state := range want {
		if states[id] != state {
			t.Fatalf("executions = %v, want %v", states, want)
		}
	}
}

// TestUpdateExecStatesChecksOnlySuccessfulReplicas checks that a Pass with
// enough successes moves to CHECKING and drops its failed attempts.
func TestUpdateExecStatesChecksOnlySuccessfulReplicas(t *testing.T) {
	// Finish three attempts of a two-replica Pass, one of them failed.
	for failed := range 3 {
		f := newReplicaFixture(t, 2, 3)
		for i, id := range f.peers {
			result := forge_value.NewResultWithSuccess()
			if i == failed {
				result = forge_value.NewResultWithError(errors.New("replica failed"))
			}
			f.complete(t, id, result)
		}
		f.apply(t, pass_tx.NewTxUpdateExecStates(replicaPassKey))

		// Require the two successful replicas in the checked Pass.
		pass, _, err := forge_pass.LookupPass(f.ctx, f.ws, replicaPassKey)
		if err != nil {
			t.Fatal(err)
		}
		if state := pass.GetPassState(); state != forge_pass.State_PassState_CHECKING {
			t.Fatalf("pass state = %s, want CHECKING", state)
		}
		seen := make(map[string]struct{})
		for _, state := range pass.GetExecStates() {
			if !state.GetResult().IsSuccessful() {
				t.Fatalf("checked a failed replica: %v", state)
			}
			seen[state.GetObjectKey()] = struct{}{}
		}
		if len(seen) != 2 {
			t.Fatalf("checked replicas = %v, want two", seen)
		}
	}
}

// TestUpdateExecStatesChecksOneStatePerReplica checks that successes beyond the
// replica count do not stop the Pass from being checked.
func TestUpdateExecStatesChecksOneStatePerReplica(t *testing.T) {
	// Finish one more attempt than the Pass needs.
	f := newReplicaFixture(t, 2, 3)
	for _, id := range f.peers {
		f.complete(t, id, forge_value.NewResultWithSuccess())
	}
	f.apply(t, pass_tx.NewTxUpdateExecStates(replicaPassKey))

	// Require exactly one state per replica.
	pass, _, err := forge_pass.LookupPass(f.ctx, f.ws, replicaPassKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(pass.GetExecStates()); pass.GetPassState() != forge_pass.State_PassState_CHECKING || got != 2 {
		t.Fatalf("pass state = %s with %d states, want CHECKING with 2", pass.GetPassState(), got)
	}
}
