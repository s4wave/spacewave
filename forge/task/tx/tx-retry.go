package task_tx

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_job "github.com/s4wave/spacewave/forge/job"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
)

// NewTxRetry constructs a RETRY transaction for a failed Pass.
func NewTxRetry(objKey string, expectedPassNonce uint64, nextInputs *forge_target.ValueSet) *Tx {
	return &Tx{
		TaskObjectKey: objKey,
		TxType:        TxType_TxType_RETRY,
		TxRetry: &TxRetry{
			ExpectedPassNonce: expectedPassNonce,
			NextInputs:        nextInputs,
		},
	}
}

// NewTxRetryTxn constructs a new RETRY transaction.
func NewTxRetryTxn() Transaction {
	return &TxRetry{}
}

// GetTxType returns the transaction's type.
func (t *TxRetry) GetTxType() TxType {
	return TxType_TxType_RETRY
}

// Validate checks the transaction cursorily.
// Note: Validate should not fetch network data.
func (t *TxRetry) Validate() error {
	// Validate the replacement inputs when provided.
	nextInputs := t.GetNextInputs()
	if nextInputs == nil {
		return nil
	}
	if len(nextInputs.GetOutputs()) != 0 {
		return errors.New("next_inputs: outputs: must be empty")
	}
	if err := nextInputs.Validate(); err != nil {
		return errors.Wrap(err, "next_inputs")
	}
	return nil
}

// ExecuteTx executes the transaction against the Task instance.
func (t *TxRetry) ExecuteTx(
	ctx context.Context,
	worldState world.WorldState,
	sender peer.ID,
	objKey string,
	bcs *block.Cursor,
	root *forge_task.Task,
) error {
	// Validate the root task and transaction.
	if root == nil {
		return world.NewOpRefusedError(errors.New("unexpected empty root task object"))
	}
	if err := t.Validate(); err != nil {
		return err
	}
	nextInputs := t.GetNextInputs()
	if nextInputs == nil {
		nextInputs = forge_target.NewValueSet()
	}

	// A retry starts only from a failed terminal Task. A pending Task is
	// accepted solely to make replay of the same retry idempotent below.
	switch root.GetTaskState() {
	case forge_task.State_TaskState_COMPLETE:
		if root.GetResult().IsEmpty() || root.GetResult().GetSuccess() {
			return world.NewOpRefusedError(errors.New("task did not fail"))
		}
	case forge_task.State_TaskState_PENDING:
	default:
		return world.NewOpRefusedError(errors.Errorf("task state %s cannot be retried", root.GetTaskState().String()))
	}

	// Find the failed predecessor at the expected nonce. The Task's current
	// Pass has the highest nonce, so a Task still at that nonce has no successor.
	expectedNonce := t.GetExpectedPassNonce()
	if root.GetPassNonce() != expectedNonce {
		return world.NewOpRefusedError(errors.Errorf("task points at pass %d, expected %d", root.GetPassNonce(), expectedNonce))
	}
	predecessor, predecessorKey, err := forge_task.LookupCurrentTaskPass(ctx, worldState, objKey, root)
	if err != nil {
		return err
	}
	if predecessor == nil || predecessorKey == "" {
		return world.NewOpRefusedError(errors.Errorf("failed pass %d is not linked to task", expectedNonce))
	}

	// Require the predecessor pass to be terminal and failed.
	if predecessor.GetPassState() != forge_pass.State_PassState_COMPLETE {
		return world.NewOpRefusedError(errors.Errorf("pass %d is not terminal", expectedNonce))
	}
	if predecessor.GetResult().IsEmpty() || predecessor.GetResult().GetSuccess() {
		return world.NewOpRefusedError(errors.Errorf("pass %d did not fail", expectedNonce))
	}

	// Require every execution of the failed pass to be complete.
	execObjs, _, err := forge_pass.CollectPassExecutions(ctx, worldState, predecessorKey)
	if err != nil {
		return err
	}
	for i, exec := range execObjs {
		if exec.GetExecutionState() != forge_execution.State_ExecutionState_COMPLETE {
			return world.NewOpRefusedError(errors.Errorf("pass %d execution %d is still live", expectedNonce, i))
		}
	}

	// A replay after the transition is a no-op only for the same named inputs.
	if root.GetTaskState() == forge_task.State_TaskState_PENDING {
		if sameInputs(root.GetValueSet().GetInputs(), nextInputs.GetInputs()) {
			return nil
		}
		return world.NewOpRefusedError(errors.New("retry already applied with different inputs"))
	}

	// Rebuild the value set with the retry's inputs.
	valueSet := root.GetValueSet()
	if valueSet == nil {
		valueSet = forge_target.NewValueSet()
	} else {
		valueSet = valueSet.Clone()
	}
	nextInputs = nextInputs.Clone()
	valueSet.Inputs = nextInputs.GetInputs()
	valueSet.Outputs = nil
	valueSet.SortValues()
	root.ValueSet = valueSet

	// Restore demand for an explicitly retried one-shot Task, and activate
	// its Jobs so a Cluster tracks them until the retry completes.
	if err := forge_task.ReactivateTask(ctx, worldState, objKey, root.GetPeerId(), sender); err != nil {
		return err
	}
	if err := forge_job.ActivateTaskJobs(ctx, worldState, objKey); err != nil {
		return err
	}

	// Reset the task to pending with the retry's inputs and no result.
	// Result describes the terminal attempt and is invalid on a pending Task.
	// The failed predecessor retains its Result in the graph history.
	root.Result = nil
	root.TaskState = forge_task.State_TaskState_PENDING
	bcs.SetBlock(root, true)
	return nil
}

func sameInputs(a, b forge_value.ValueSlice) bool {
	added, removed, changed := a.Compare(b)
	return len(added) == 0 && len(removed) == 0 && len(changed) == 0
}

// _ is a type assertion
var _ Transaction = (*TxRetry)(nil)
