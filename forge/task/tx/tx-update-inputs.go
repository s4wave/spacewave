package task_tx

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_job "github.com/s4wave/spacewave/forge/job"
	pass_tx "github.com/s4wave/spacewave/forge/pass/tx"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
)

// NewTxUpdateInputs constructs a new UPDATE_INPUTS transaction.
func NewTxUpdateInputs(objKey string) *Tx {
	return &Tx{
		TaskObjectKey: objKey,

		TxType:         TxType_TxType_UPDATE_INPUTS,
		TxUpdateInputs: &TxUpdateInputs{},
	}
}

// NewTxUpdateInputsTxn constructs a new UPDATE_INPUTS transaction.
func NewTxUpdateInputsTxn() Transaction {
	return &TxUpdateInputs{}
}

// GetTxType returns the transaction's type.
func (t *TxUpdateInputs) GetTxType() TxType {
	return TxType_TxType_UPDATE_INPUTS
}

// Validate checks the transaction cursorily.
// Note: Validate should not fetch network data.
func (t *TxUpdateInputs) Validate() error {
	// Validate that the input update contains only permitted input values.
	valueSet := t.GetValueSet()
	if len(valueSet.GetOutputs()) != 0 {
		return errors.New("value_set: outputs: must be empty")
	}
	if len(valueSet.GetInputs()) == 0 && !t.GetResetInputs() {
		return errors.New("value_set: inputs: must be set if !reset_inputs")
	}
	if err := valueSet.Validate(); err != nil {
		return errors.Wrap(err, "value_set")
	}
	return nil
}

// ExecuteTx executes the transaction against the Task instance.
func (t *TxUpdateInputs) ExecuteTx(
	ctx context.Context,
	worldState world.WorldState,
	sender peer.ID,
	objKey string,
	bcs *block.Cursor,
	root *forge_task.Task,
) error {
	// Require the Task record before applying its input update.
	if root == nil {
		return world.NewOpRefusedError(errors.New("unexpected empty root task object"))
	}

	// If nothing changed, ExecuteTx exits without writing anything.
	var dirty bool

	// check if the target changed
	if t.GetUpdateTarget() {
		// lookup the latest version of the task target
		tgt, _, err := forge_task.LookupTaskTarget(ctx, worldState, objKey)
		if err != nil {
			return errors.Wrap(err, "lookup target")
		}

		// lookup the latest referenced Target block.
		existingTgt, existingTgtBcs, err := root.FollowTargetRef(ctx, bcs)
		if err != nil {
			return errors.Wrap(err, "follow target ref")
		}

		// Compare the targets (note: existingTgt and tgt both might be nil).
		if !existingTgt.EqualVT(tgt) {
			dirty = true
			existingTgtBcs.SetBlock(tgt, true)
		}
	}

	// TODO: drop any Input values without a corresponding Input in the Target.

	// Read the previous Task values or supply an empty set.
	valueSetBefore := root.GetValueSet()
	if valueSetBefore == nil {
		valueSetBefore = forge_target.NewValueSet()
	}

	// Reset or clone the Task values for the requested input changes.
	var valueSet *forge_target.ValueSet
	if t.GetResetInputs() {
		valueSet = forge_target.NewValueSet()

		// note: if reset_inputs is set, the Task transitions to PENDING
		// unconditionally.
		dirty = true
	} else {
		valueSet = valueSetBefore.Clone()
	}

	// Apply changed input values and deletions to the Task value set.
	for _, setInput := range t.GetValueSet().GetInputs() {
		inputName := setInput.GetName()
		existing, existingIdx := valueSet.LookupInput(inputName)
		if existingIdx != -1 && existing.EqualVT(setInput) {
			continue
		}
		dirty = true

		// value_type == 0 -> this is a delete operation
		if setInput.GetValueType() == 0 {
			if existingIdx != -1 {
				valueSet.Inputs[existingIdx] = valueSet.Inputs[len(valueSet.Inputs)-1]
				valueSet.Inputs[len(valueSet.Inputs)-1] = nil
				valueSet.Inputs = valueSet.Inputs[:len(valueSet.Inputs)-1]
			}
		} else {
			if existingIdx != -1 {
				valueSet.Inputs[existingIdx] = setInput
			} else {
				valueSet.Inputs = append(valueSet.Inputs, setInput)
			}
		}
	}

	// nothing changed
	if !dirty {
		return nil
	}

	// Previous outputs remain on the completed Pass. They do not represent
	// these new input values.
	valueSet.Outputs = nil
	valueSet.SortValues()
	root.ValueSet = valueSet
	bcs.SetBlock(root, true)

	// Check if the Task needs to transition to PENDING.
	taskState := root.GetTaskState()
	if taskState == forge_task.State_TaskState_PENDING {
		// no more to do
		return nil
	}

	// if there was a running pass, cancel it.
	if taskState == forge_task.State_TaskState_RUNNING {
		// lookup the current Pass
		currPass, _, passKey, err := forge_task.LookupTaskPass(ctx, worldState, objKey, root.GetPassNonce())
		if err != nil {
			return err
		}

		// Request cancellation and remain RUNNING until the Pass drains. The
		// Pass watcher moves the Task back to PENDING after cancellation.
		if passKey != "" && !currPass.IsComplete() {
			passCancelTx := pass_tx.NewTxCancel(
				passKey,
				forge_value.NewResultWithCanceled(errors.New("task inputs changed")),
			)
			_, _, err = worldState.ApplyWorldOp(ctx, passCancelTx, sender)
			if err != nil {
				return err
			}
			return nil
		}
	}

	// A completed Task's outputs no longer answer its reuse keys, and its
	// Jobs need a Cluster tracker again to run and complete it.
	if taskState == forge_task.State_TaskState_COMPLETE {
		if err := forge_task.UnlinkTaskReuse(ctx, worldState, objKey); err != nil {
			return err
		}
		if err := forge_job.ActivateTaskJobs(ctx, worldState, objKey); err != nil {
			return err
		}
	}

	// Mark the Task as pending.
	root.TaskState = forge_task.State_TaskState_PENDING
	root.Result = nil

	return nil
}

// _ is a type assertion
var _ Transaction = (*TxUpdateInputs)(nil)
