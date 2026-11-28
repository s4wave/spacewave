package forge_pass

import (
	"testing"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"

	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
)

func TestComputeOutputsWithStatesPromotesUnanimousFailedOutputs(t *testing.T) {
	// Compute outputs from two identical failed exec states.
	outputs := []*forge_target.Output{{
		Name:       "continuation",
		OutputType: forge_target.OutputType_OutputType_EXEC,
		ExecOutput: "continuation",
	}}

	// Compute outputs from two identical failed exec states.
	value := forge_value.NewValueWithWorldObjectSnapshot(
		"continuation",
		&forge_value.WorldObjectSnapshot{Key: "session"},
	)
	states := []*ExecState{
		failedExecState("exec-a", value),
		failedExecState("exec-b", value),
	}
	promoted, err := (&Pass{ExecStates: states}).ComputeOutputs(outputs, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(promoted) != 1 || !promoted[0].Equals(value) {
		t.Fatalf("promoted outputs: %+v", promoted)
	}
}

func TestComputeOutputsWithStatesRejectsDivergentFailedOutputs(t *testing.T) {
	// Require divergent failed exec state outputs to be rejected.
	outputs := []*forge_target.Output{{
		Name:       "continuation",
		OutputType: forge_target.OutputType_OutputType_EXEC,
		ExecOutput: "continuation",
	}}
	states := []*ExecState{
		failedExecState("exec-a", forge_value.NewValueWithWorldObjectSnapshot(
			"continuation", &forge_value.WorldObjectSnapshot{Key: "session-a"},
		)),
		failedExecState("exec-b", forge_value.NewValueWithWorldObjectSnapshot(
			"continuation", &forge_value.WorldObjectSnapshot{Key: "session-b"},
		)),
	}
	if _, err := (&Pass{ExecStates: states}).ComputeOutputs(outputs, 2); err == nil {
		t.Fatal("divergent failed outputs were promoted")
	}
}

// TestApplyExecStatesRefusesMisplacedResult keeps a placed Pass's misplaced
// Execution as a failed attempt without outputs, so the Pass still completes
// and never accepts a result from outside its placement.
func TestApplyExecStatesRefusesMisplacedResult(t *testing.T) {
	value := forge_value.NewValueWithWorldObjectSnapshot("out", &forge_value.WorldObjectSnapshot{Key: "session"})
	placed := &forge_worker.Placement{WorkerObjectKey: "worker/placed"}
	misplaced := &forge_worker.Placement{WorkerObjectKey: "worker/other"}
	pass := &Pass{Placement: placed}
	executions := []*forge_execution.Execution{
		{
			ExecutionState: forge_execution.State_ExecutionState_COMPLETE,
			Placement:      misplaced,
			ValueSet:       &forge_target.ValueSet{Outputs: forge_value.ValueSlice{value}},
			Result:         forge_value.NewResultWithSuccess(),
			Timestamp:      timestamp.Now(),
		},
		{
			ExecutionState: forge_execution.State_ExecutionState_COMPLETE,
			Placement:      placed,
			ValueSet:       &forge_target.ValueSet{Outputs: forge_value.ValueSlice{value}},
			Result:         forge_value.NewResultWithSuccess(),
			Timestamp:      timestamp.Now(),
		},
	}
	if err := pass.ApplyExecStates(nil, []string{"exec/misplaced", "exec/placed"}, executions); err != nil {
		t.Fatal(err)
	}
	refused, accepted := pass.GetExecStates()[0], pass.GetExecStates()[1]
	if len(refused.GetValueSet().GetOutputs()) != 0 || refused.GetResult().GetFailError() != ErrExecutionMisplaced.Error() {
		t.Fatalf("misplaced exec state = %v", refused)
	}
	if len(accepted.GetValueSet().GetOutputs()) != 1 || !accepted.GetResult().IsSuccessful() {
		t.Fatalf("placed exec state = %v", accepted)
	}
	if len(executions[0].GetValueSet().GetOutputs()) != 1 {
		t.Fatal("refusing the exec state changed its Execution")
	}
}

func failedExecState(key string, value *forge_value.Value) *ExecState {
	return &ExecState{
		ObjectKey:      key,
		ExecutionState: forge_execution.State_ExecutionState_COMPLETE,
		ValueSet:       &forge_target.ValueSet{Outputs: forge_value.ValueSlice{value}},
		Result:         forge_value.NewResultWithError(assertionError{}),
	}
}

type assertionError struct{}

func (assertionError) Error() string { return "failed" }
