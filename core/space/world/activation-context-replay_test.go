package space_world_test

import (
	"context"
	"slices"
	"testing"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	space_world "github.com/s4wave/spacewave/core/space/world"
	"github.com/s4wave/spacewave/core/space/world/optypes"
	"github.com/s4wave/spacewave/db/block"
	block_gc "github.com/s4wave/spacewave/db/block/gc"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	task_tx "github.com/s4wave/spacewave/forge/task/tx"
	forge_value "github.com/s4wave/spacewave/forge/value"
	s4wave_flowgraph "github.com/s4wave/spacewave/sdk/flowgraph"
)

// activatedTask is the Task the activation tests write.
const activatedTask = "task/a1"

// activateTask creates activatedTask and sets its activation context the way
// flowgraph_run does: a block written through the transaction, which only
// TxUpdateInputs adopts. It returns the context's reference.
func activateTask(ctx context.Context, ws world.WorldState) (*block.BlockRef, error) {
	// Stage the context.
	stage, err := ws.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()
	name := s4wave_flowgraph.ActivationContextInputName
	ref, err := world.AccessObject(ctx, stage.AccessWorldState, nil, func(bcs *block.Cursor) error {
		bcs.SetBlock(&s4wave_flowgraph.FlowgraphActivationContext{RunKey: "run", ActivationId: activatedTask, Key: "k"}, true)
		return nil
	})
	if err != nil {
		return nil, err
	}

	// Create the Task, then adopt the context as its input.
	target := &forge_target.Target{
		Inputs: []*forge_target.Input{{Name: name, InputType: forge_target.InputType_InputType_ALIAS}},
		Exec:   &forge_target.Exec{Disable: true},
	}
	obj, _, err := forge_task.CreateTaskWithTarget(ctx, ws, "", activatedTask, "a1", target, "", 1, nil, timestamp.Now())
	world.ReleaseObjectState(obj)
	if err != nil {
		return nil, err
	}
	update := task_tx.NewTxUpdateInputs(activatedTask)
	update.TxUpdateInputs.ValueSet = &forge_target.ValueSet{Inputs: []*forge_value.Value{forge_value.NewValueWithBlockRef(name, ref.GetRootRef())}}
	_, _, err = ws.ApplyWorldOp(ctx, update, "")
	return ref.GetRootRef(), err
}

// auditVolume audits f's Volume.
func auditVolume(ctx context.Context, t *testing.T, f *adapterFixture) block_gc.AuditResult {
	t.Helper()
	res, err := f.volume.(interface {
		Audit(context.Context) (block_gc.AuditResult, error)
	}).Audit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// TestActivationContextReplayedOffFront activates a Task on one device and
// replays the operation on another, both on Volumes that free.
//
// The writing device tries twice, as after a superseded commit, and collects
// before the second try commits. Its Volume must store the context through a
// further collection and a remount.
//
// Replay on the second device builds the Task without reading its context, and
// here no peer serves it. The remount stores the World that names the Task. The
// Volume must record the context held by peers: owed to the settle front, it
// would hold the flip, and the collector would free nothing again.
func TestActivationContextReplayedOffFront(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	opts := fixtureOpts{frees: true, heldFormat: true, opTypes: &space_world.OpTypes{Lookup: optypes.LookupWorldOp}}

	// Activate on the second try, collecting after the first.
	writer := newAdapterFixtureOn(t, opts)
	eng, engRef := writer.start(t)
	tries := 0
	var activation *block.BlockRef
	if err := world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
		// Write everything, then lose the first try.
		var err error
		if activation, err = activateTask(ctx, ws); err != nil {
			return err
		}
		if tries++; tries == 1 {
			return world.ErrSuperseded
		}
		writer.collect(t)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if tries != 2 {
		t.Fatalf("activated in %d tries, want 2", tries)
	}

	// Take the operation and the blocks its replay may ask for.
	so := writer.space(t)
	txs := storedTxs(ctx, t, so)
	if len(txs) != 1 {
		t.Fatalf("the activation stored %d operations, want 1", len(txs))
	}
	data, err := (&space_world.WorldOp{Body: &space_world.WorldOp_ApplyTxOp{ApplyTxOp: &space_world.ApplyTxOp{Tx: txs[0]}}}).MarshalVT()
	if err != nil {
		t.Fatal(err)
	}
	payloads, err := txs[0].PayloadRefs(ctx, optypes.LookupWorldOp)
	if err != nil {
		t.Fatal(err)
	}
	var served []*block.PutBatchEntry
	for _, ref := range payloads {
		stored, err := so.GetBlockStore().GetStoredBlock(ctx, ref)
		if err != nil || stored == nil {
			t.Fatalf("read payload %s: %v", ref.MarshalString(), err)
		}
		if !ref.EqualsRef(activation) && !slices.ContainsFunc(stored.Refs, activation.EqualsRef) {
			served = append(served, &block.PutBatchEntry{Ref: ref, Data: stored.Data, Refs: stored.Refs, RefsKnown: true})
		}
	}

	// Require the writer to keep the context.
	writer.collect(t)
	_, engRef = writer.remount(ctx, t, eng, engRef)
	defer engRef.Release()
	writer.collect(t)
	if stored, err := writer.volume.GetBlockExists(ctx, activation); err != nil || !stored {
		t.Fatalf("the writing device stores the context: %v, %v", stored, err)
	}

	// Replay it on a device whose peers serve only the blocks replay reads.
	replica := newAdapterFixtureOn(t, opts)
	eng, engRef = replica.start(t)
	defer func() { engRef.Release() }()
	so = replica.space(t)
	stage, endStage, err := block.OpenStage(ctx, so.GetBlockStore())
	if err != nil {
		t.Fatal(err)
	}
	defer endStage()
	if _, err := stage.PutBlockBatch(ctx, served); err != nil {
		t.Fatal(err)
	}
	addDevice(t, so).write(t, so, data, false, false)
	waitObjects(ctx, t, eng, activatedTask)

	// Store the World that names the Task, then audit the context.
	_, engRef = replica.remount(ctx, t, eng, engRef)
	res := auditVolume(ctx, t, replica)
	if stored, err := replica.volume.GetBlockExists(ctx, activation); err != nil || stored {
		t.Fatalf("the replaying device stores the context: %v, %v; the test needs it absent", stored, err)
	}
	if len(res.OwedRefs) != 0 {
		t.Fatalf("the settle front is owed %v; the context is %s", res.OwedRefs, activation.MarshalString())
	}
	if !slices.ContainsFunc(res.PeerRefs, activation.EqualsRef) {
		t.Fatalf("the Volume records %v held by peers, not the context %s", res.PeerRefs, activation.MarshalString())
	}
	replica.collect(t)
	for _, pass := range replica.passes {
		if pass.FlipHold == block_gc.FlipHoldFront {
			t.Fatalf("the front holds the flip: %s", replica.collectReport(ctx))
		}
	}
}
