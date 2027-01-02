package pass_tx

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_parent "github.com/s4wave/spacewave/db/world/parent"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_task "github.com/s4wave/spacewave/forge/task"
	"github.com/s4wave/spacewave/net/peer"
)

// NewTxCreateExecSpecs constructs a new CREATE_EXEC_SPECS transaction.
func NewTxCreateExecSpecs(objKey string) *Tx {
	return &Tx{
		PassObjectKey: objKey,

		TxType:            TxType_TxType_CREATE_EXEC_SPECS,
		TxCreateExecSpecs: &TxCreateExecSpecs{},
	}
}

// GetTxType returns the transaction type.
func (t *TxCreateExecSpecs) GetTxType() TxType {
	return TxType_TxType_CREATE_EXEC_SPECS
}

// Validate cursorily checks the transaction.
// Note: Validate should not fetch network data.
func (t *TxCreateExecSpecs) Validate() error {
	if execSpecs := t.GetExecSpecs(); len(execSpecs) != 0 {
		return ValidateExecSpecs(execSpecs)
	}
	if !t.GetClearExisting() {
		return errors.New("exec_specs or clear_existing must be set")
	}
	return nil
}

// IsEmpty checks if the transaction is empty.
func (t *TxCreateExecSpecs) IsEmpty() bool {
	execSpecs := t.GetExecSpecs()
	return len(execSpecs) == 0 && !t.GetClearExisting()
}

// ExecuteTx executes the transaction against the pass instance.
func (t *TxCreateExecSpecs) ExecuteTx(
	ctx context.Context,
	worldState world.WorldState,
	sender peer.ID,
	objKey string,
	bcs *block.Cursor,
	root *forge_pass.Pass,
) error {
	// Require a running Pass.
	err := root.GetPassState().EnsureMatches(forge_pass.State_PassState_RUNNING)
	if err != nil {
		return err
	}

	// Require each placed Pass to execute only on its selected peer.
	if t.IsEmpty() {
		return nil
	}
	if placement := root.GetPlacement(); placement.SizeVT() != 0 {
		specs := t.GetExecSpecs()
		if len(specs) != 1 || specs[0].GetPeerId() != placement.GetPeerId() {
			return world.NewOpRefusedError(errors.New("placed pass requires one Execution on its selected peer"))
		}
	}

	// Index the peers whose Executions this transaction creates.
	specPeers := make(map[string]struct{}, len(t.GetExecSpecs()))
	for _, spec := range t.GetExecSpecs() {
		specPeers[spec.GetPeerId()] = struct{}{}
	}

	// List the Executions the Pass already has.
	execObjs, err := forge_pass.ListPassExecutions(ctx, worldState, objKey)
	if err != nil {
		return err
	}

	// Delete the Executions the specs replace, or every Execution when the
	// transaction clears the list. An Execution of any other peer is a replica
	// that keeps its state and result, and a live one keeps its custody.
	skipExecs := make(map[string]struct{})
	for i, execObjKey := range execObjs {
		// Keep an Execution no spec replaces, and one still running or draining.
		if !t.GetClearExisting() {
			execObj, execState, err := forge_execution.LookupExecution(ctx, worldState, execObjKey)
			world.ReleaseObjectState(execState)
			if err != nil {
				return errors.Wrapf(err, "executions[%d]: %s", i, execObjKey)
			}
			if _, replaced := specPeers[execObj.GetPeerId()]; !replaced {
				continue
			}
			if state := execObj.GetExecutionState(); state == forge_execution.State_ExecutionState_RUNNING ||
				state == forge_execution.State_ExecutionState_CANCELING {
				skipExecs[execObj.GetPeerId()] = struct{}{}
				continue
			}
		}

		// Delete the replaced Execution.
		if _, err := worldState.DeleteObject(ctx, execObjKey); err != nil {
			return err
		}
	}

	// Create the Execution of each spec whose peer has none running.
	for i, spec := range t.GetExecSpecs() {
		// Create the Execution under the Pass and peer's key.
		specPeerID, err := spec.ParsePeerID()
		if err != nil {
			return errors.Wrapf(err, "exec_specs[%d]", i)
		}

		execObjKey := forge_pass.BuildPassExecutionObjKey(objKey, specPeerID.String())
		if _, ok := skipExecs[spec.GetPeerId()]; !ok {
			skipExecs[spec.GetPeerId()] = struct{}{}
			_, err = forge_pass.CreateExecutionWithPass(
				ctx,
				worldState,
				sender,
				execObjKey,
				objKey,
				bcs,
				root,
				specPeerID,
			)
			if err == nil {
				// set the parent of the execution object to the pass
				err = world_parent.SetObjectParent(ctx, worldState, execObjKey, objKey, true)
			}
			if err != nil {
				return errors.Wrapf(err, "exec_specs[%d]", i)
			}
		}

		// Link the Pass to the Execution.
		err = worldState.SetGraphQuad(ctx, forge_pass.NewPassToExecutionQuad(objKey, execObjKey))
		if err != nil {
			return errors.Wrapf(err, "exec_specs[%d]", i)
		}

		// Carry retirement into an Execution admitted while its Pass drains.
		if err := forge_task.InheritRetirement(ctx, worldState, objKey, execObjKey); err != nil {
			return err
		}
	}

	// Refresh the Pass's Execution states from the new list.
	bcs.SetBlock(root, true)
	updateSpecs := NewTxUpdateExecStatesTxn()
	return updateSpecs.ExecuteTx(ctx, worldState, sender, objKey, bcs, root)
}

// _ is a type assertion
var _ Transaction = (*TxCreateExecSpecs)(nil)
