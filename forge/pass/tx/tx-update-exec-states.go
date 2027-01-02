package pass_tx

import (
	"context"
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_pass "github.com/s4wave/spacewave/forge/pass"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
)

// NewTxUpdateExecStates constructs a new UPDATE_EXEC_STATES transaction.
func NewTxUpdateExecStates(objKey string) *Tx {
	return &Tx{
		PassObjectKey: objKey,

		TxType:             TxType_TxType_UPDATE_EXEC_STATES,
		TxUpdateExecStates: &TxUpdateExecStates{},
	}
}

// NewTxUpdateExecStatesTxn constructs a new UPDATE_EXEC_STATES transaction.
func NewTxUpdateExecStatesTxn() Transaction {
	return &TxUpdateExecStates{}
}

// GetTxType returns the transaction type.
func (t *TxUpdateExecStates) GetTxType() TxType {
	return TxType_TxType_UPDATE_EXEC_STATES
}

// Validate cursorily checks the transaction.
// Note: Validate should not fetch network data.
func (t *TxUpdateExecStates) Validate() error {
	return nil
}

// ExecuteTx executes the transaction against the pass instance.
func (t *TxUpdateExecStates) ExecuteTx(
	ctx context.Context,
	worldState world.WorldState,
	sender peer.ID,
	objKey string,
	bcs *block.Cursor,
	root *forge_pass.Pass,
) error {
	// Require a running or canceling pass before refreshing execution states.
	passState := root.GetPassState()
	if err := passState.EnsureMatches(
		forge_pass.State_PassState_RUNNING,
		forge_pass.State_PassState_CANCELING,
	); err != nil {
		return err
	}

	// collect all attached executions
	execObjs, execObjKeys, err := forge_pass.CollectPassExecutions(ctx, worldState, objKey)
	if err != nil {
		return err
	}

	// copy executions to the states slice & validate
	// note: bcs can be nil here
	err = root.ApplyExecStates(bcs, execObjKeys, execObjs)
	if err != nil {
		return err
	}

	// Complete a canceling pass once every attached execution has finished.
	if passState == forge_pass.State_PassState_CANCELING {
		for _, execution := range execObjs {
			if !execution.IsComplete() {
				if bcs != nil {
					bcs.SetBlock(root, true)
				}
				return nil
			}
		}
		complete := NewTxComplete(objKey, root.GetResult())
		return complete.GetTxComplete().ExecuteTx(
			ctx,
			worldState,
			sender,
			objKey,
			bcs,
			root,
		)
	}

	// if there are no exec states, stop here.
	execStates := root.GetExecStates()
	nstates := len(execStates)
	if nstates == 0 {
		if bcs != nil {
			bcs.SetBlock(root, true)
		}
		return nil
	}

	// check the number of terminal, completed, and failed states
	var nterminal, nsuccess, nfailed int
	var failErr error
	for _, execState := range execStates {
		if execState.GetExecutionState() == forge_execution.State_ExecutionState_COMPLETE {
			nterminal++
		}
		execResult := execState.GetResult()
		if !execResult.IsEmpty() {
			if execResult.IsSuccessful() {
				nsuccess++
			} else {
				nfailed++
				if failErr == nil {
					failErrStr := execResult.GetFailError()
					if failErrStr != "" {
						failErr = errors.New(failErrStr)
					}
				}
			}
		}
	}

	// transition to the COMPLETE state with an error if all executions errored
	if nfailed == nstates {
		if failErr == nil {
			failErr = errors.New("unknown errors")
		}
		failErr = errors.Wrap(failErr, "execution failed")

		// A failed pass may publish declared outputs only when all executions
		// agree. Divergent values remain on their ExecState snapshots.
		if bcs != nil {
			tgt, _, err := root.FollowTargetRef(ctx, bcs)
			if err != nil {
				return err
			}
			outputs, outputErr := root.ComputeOutputs(
				tgt.GetOutputs(),
				int(root.GetReplicas()),
			)
			if outputErr == nil {
				valueSet := root.GetValueSet()
				if valueSet == nil {
					valueSet = forge_target.NewValueSet()
				} else {
					valueSet = valueSet.Clone()
				}
				valueSet.Outputs = outputs
				root.ValueSet = valueSet
			}
		}

		root.PassState = forge_pass.State_PassState_COMPLETE
		root.Result = forge_value.NewResultWithError(failErr)
		if bcs != nil {
			bcs.SetBlock(root, true)
		}
		return nil
	}

	// transition to the CHECKING state if enough executions have succeeded
	replicas := int(root.GetReplicas())
	if nterminal == nstates && nsuccess >= replicas {
		root.PassState = forge_pass.State_PassState_CHECKING

		// Check one successful Execution per replica. The states' sub-block
		// cursors were cleared with the previous list, so none outlives its state.
		successful := slices.DeleteFunc(execStates, func(state *forge_pass.ExecState) bool {
			return !state.GetResult().IsSuccessful()
		})
		root.ExecStates = successful[:replicas]
	}

	// Store the refreshed pass state when a block cursor is available.
	if bcs != nil {
		bcs.SetBlock(root, true)
	}

	return nil
}

// _ is a type assertion
var _ Transaction = (*TxUpdateExecStates)(nil)
