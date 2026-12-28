package execution_controller

import (
	"context"
	"testing"

	configset_proto "github.com/aperturerobotics/controllerbus/controller/configset/proto"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	space_exec "github.com/s4wave/spacewave/core/forge/exec"
	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
	"github.com/s4wave/spacewave/db/world"
	world_testbed "github.com/s4wave/spacewave/db/world/testbed"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	execution_tx "github.com/s4wave/spacewave/forge/execution/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/sirupsen/logrus"
)

// readInputHandler reports the message its input "in" holds.
type readInputHandler struct {
	// ws reads the input's blocks.
	ws world.WorldState
	// inputs holds "in".
	inputs forge_target.InputMap
	// read receives the message.
	read chan<- string
}

// Execute reads the input object's root block.
func (h *readInputHandler) Execute(ctx context.Context) error {
	ref, err := h.inputs.ObjectRef("in")
	if err != nil {
		return err
	}
	var msg string
	_, err = world.AccessObject(ctx, h.ws.AccessWorldState, ref, func(bcs *block.Cursor) error {
		body, err := block_mock.UnmarshalExample(ctx, bcs)
		msg = body.GetMsg()
		return err
	})
	if err != nil {
		return err
	}
	h.read <- msg
	return nil
}

// TestExecutionReadsRecordedInput changes a World object after an Execution was
// created with it, and checks that the Execution succeeds on the version it
// recorded instead of failing or reading the newer one.
func TestExecutionReadsRecordedInput(t *testing.T) {
	// Start World services with a handler that reads its input.
	ctx := t.Context()
	tb, err := world_testbed.Default(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tb.Release)
	release, err := tb.Bus.AddController(ctx, world.NewLookupOpController("pinned-test-ops", tb.EngineID, world.NewSchema(execution_tx.TxTypes).LookupOp), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	const configID, key, inputKey = "test/read-input", "test/pinned-execution", "test/input"
	read := make(chan string, 1)
	registry := space_exec.NewRegistry()
	registry.Register(configID, func(_ context.Context, _ *logrus.Entry, ws world.WorldState, _ forge_target.ExecControllerHandle, inputs forge_target.InputMap, _ []byte) (space_exec.Handler, error) {
		return &readInputHandler{ws: ws, inputs: inputs, read: read}, nil
	})
	for _, factory := range space_exec.BridgeFactories(registry) {
		tb.StaticResolver.AddFactory(factory)
	}
	tb.StaticResolver.AddFactory(NewFactory(tb.Bus))

	// Record the first version of the input, then replace the object's body.
	write := func(msg string) *forge_value.WorldObjectSnapshot {
		t.Helper()
		if _, _, err := world.AccessWorldObject(ctx, tb.WorldState, inputKey, true, func(bcs *block.Cursor) error {
			bcs.ClearAllRefs()
			bcs.SetBlock(&block_mock.Example{Msg: msg}, true)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		obj, err := world.MustGetObject(ctx, tb.WorldState, inputKey)
		defer world.ReleaseObjectState(obj)
		if err != nil {
			t.Fatal(err)
		}
		snapshot, err := forge_value.NewWorldObjectSnapshot(ctx, obj, tb.WorldState)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	recorded := forge_value.NewValueWithWorldObjectSnapshot("in", write("first"))
	peerID := tb.Volume.GetPeerID()
	_, err = forge_execution.CreateExecutionWithTarget(ctx, tb.WorldState, peerID, key, peerID, &forge_target.ValueSet{
		Inputs: []*forge_value.Value{recorded.WithoutBucketID(recorded.GetWorldObjectSnapshot().GetRootRef().GetBucketId())},
	}, &forge_target.Target{
		Inputs: []*forge_target.Input{{
			Name:        "in",
			InputType:   forge_target.InputType_InputType_WORLD_OBJECT,
			WorldObject: &forge_target.InputWorldObject{ObjectKey: inputKey},
		}},
		Exec: &forge_target.Exec{Controller: &configset_proto.ControllerConfig{Id: configID, Rev: 1}},
	}, nil, timestamp.Now())
	if err != nil {
		t.Fatal(err)
	}
	write("second")

	// Run the Execution and check the version it read.
	conf := NewConfig(tb.EngineID, key, peerID, &forge_target.InputWorld{EngineId: tb.EngineID})
	_, ref, err := StartControllerWithConfig(ctx, tb.Bus, conf)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ref.Release)
	state, err := forge_execution.WaitExecutionComplete(ctx, tb.Logger, tb.WorldState, key)
	if err != nil {
		t.Fatal(err)
	}
	if !state.GetResult().IsSuccessful() {
		t.Fatalf("result = %v, want success", state.GetResult())
	}
	if got := <-read; got != "first" {
		t.Fatalf("read %q, want the recorded version", got)
	}
}
