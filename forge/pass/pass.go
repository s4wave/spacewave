// Package forge_pass defines the Pass, one attempt to run a Task's Target
// against one frozen input snapshot.
//
// A Pass copies the Target reference and inputs when it is created, so a change
// never reaches running Executions: the Task cancels the Pass and creates a new
// one, linked to its predecessor with PredPassToPrevious. It links to its
// Executions with PredPassToExecution and keeps an ExecState snapshot of each,
// so it can judge all replicas from one block. Its states:
//
//   - PENDING: not started. Starting it creates the Executions, placed on the
//     Pass's Placement peer when it has one.
//   - RUNNING: Executions run, and their snapshots update as they change.
//   - CHECKING: every Execution is terminal. The Pass computes its outputs, and
//     the replicas must agree: ComputeOutputs fails the Pass when any
//     replica's outputs differ from another's.
//   - COMPLETE: terminal, in success or failure.
//   - CANCELING: the Pass waits for its Executions to drain, then completes
//     with the cancellation as its Result.
//
// The Pass needs as many ExecStates as its replica count before it can
// complete. WaitPassComplete waits for COMPLETE by watching the World.
package forge_pass

import (
	"context"

	"github.com/aperturerobotics/cayley/quad"
	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/sbset"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_execution "github.com/s4wave/spacewave/forge/execution"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_value "github.com/s4wave/spacewave/forge/value"
	forge_worker "github.com/s4wave/spacewave/forge/worker"
	identity_world "github.com/s4wave/spacewave/identity/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/s4wave/spacewave/net/util/confparse"
)

const (
	// PredPassToExecution is the predicate linking Pass to a Execution.
	PredPassToExecution = quad.IRI("forge/pass-execution")

	// PredPassToPrevious is the predicate linking a successor Pass to its predecessor.
	PredPassToPrevious = quad.IRI("forge/pass-previous")
)

// NewPassToPreviousQuad creates a quad linking a successor Pass to its predecessor.
func NewPassToPreviousQuad(passObjKey, previousPassObjKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(
		passObjKey,
		PredPassToPrevious.String(),
		previousPassObjKey,
		"",
	)
}

// NewPassBlock constructs a new Pass block.
func NewPassBlock() block.Block {
	return &Pass{}
}

// NewPassToExecutionQuad creates a quad linking a Pass to a Execution.
func NewPassToExecutionQuad(passObjKey, executionObjKey string) world.GraphQuad {
	return world.NewGraphQuadWithKeys(
		passObjKey,
		PredPassToExecution.String(),
		executionObjKey,
		"",
	)
}

// CreatePassWithTarget creates a pending Pass object in the world.
//
// Writes the Target to a block linked to by the Pass.
func CreatePassWithTarget(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	objKey string,
	valueSet *forge_target.ValueSet,
	tgt *forge_target.Target,
	nonce uint64,
	replicas uint32,
	passPeerID string,
	placement *forge_worker.Placement,
	ts *timestamp.Timestamp,
) (world.ObjectState, *bucket.ObjectRef, error) {
	// Validate the placement when one is attached.
	if placement != nil {
		if err := placement.ValidateLinked(ctx, ws); err != nil {
			return nil, nil, errors.Wrap(err, "placement")
		}
	}

	// Prepare a copy of the value set without outputs.
	if valueSet == nil {
		valueSet = forge_target.NewValueSet()
	} else {
		valueSet = valueSet.Clone()
	}
	valueSet.Outputs = nil

	// Construct and validate the pending Pass block.
	ps := &Pass{
		PassState: State_PassState_PENDING,
		PeerId:    passPeerID,
		Placement: placement.CloneVT(),
		ValueSet:  valueSet,
		PassNonce: nonce,
		Replicas:  replicas,
		Timestamp: ts,
	}
	if err := ps.Validate(true); err != nil {
		return nil, nil, err
	}
	peerID, err := ps.parsePeerID()
	if err != nil {
		return nil, nil, err
	}

	// Create the Pass World object with its linked Target block.
	objState, rootRef, err := world.CreateWorldObject(ctx, ws, objKey, func(bcs *block.Cursor) error {
		// Write the Pass block and its linked Target block.
		bcs.ClearAllRefs()
		bcs.SetBlock(ps, true)
		tgtBcs := bcs.FollowRef(3, nil)
		tgtBcs.SetBlock(tgt, true)
		return nil
	})
	if err != nil {
		world.ReleaseObjectState(objState)
		return nil, nil, err
	}

	// Set the Pass object's object type.
	err = world_types.SetObjectType(ctx, ws, objKey, PassTypeID)
	if err != nil {
		world.ReleaseObjectState(objState)
		return nil, nil, err
	}

	// Link the Pass object to its keypair when a peer ID is set.
	if len(peerID) != 0 {
		_, _, err = identity_world.LinkObjectToKeypair(ctx, ws, sender, objKey, peerID, "", nil)
		if err != nil {
			world.ReleaseObjectState(objState)
			return nil, nil, err
		}
	}

	return objState, rootRef, nil
}

// UnmarshalPass unmarshals a pass block from the cursor.
func UnmarshalPass(ctx context.Context, bcs *block.Cursor) (*Pass, error) {
	return block.UnmarshalBlock[Pass](ctx, bcs)
}

// Validate performs cursory checks of the Pass object.
func (e *Pass) Validate(allowEmptyRefs bool) error {
	// Validate the placement, pass state, peer ID, and timestamp fields.
	if p := e.GetPlacement(); p.SizeVT() != 0 {
		if err := p.Validate(); err != nil {
			return errors.Wrap(err, "placement")
		}
	}
	if err := e.GetPassState().validate(false); err != nil {
		return err
	}
	if _, err := e.parsePeerID(); err != nil {
		return err
	}
	if err := e.GetTimestamp().Validate(false); err != nil {
		return err
	}

	// Validate the value set and target reference.
	if err := e.GetValueSet().Validate(); err != nil {
		return errors.Wrap(err, "value_set")
	}
	if err := e.GetTargetRef().Validate(allowEmptyRefs); err != nil {
		return errors.Wrap(err, "target_ref")
	}
	if e.GetPassNonce() == 0 {
		return errors.New("pass_nonce cannot be zero")
	}
	if e.GetReplicas() == 0 {
		return errors.New("replicas cannot be zero")
	}
	if e.GetPlacement().SizeVT() != 0 && e.GetReplicas() != 1 {
		return errors.New("placed pass must have one replica")
	}

	// Check the state-dependent result and exec state invariants.
	switch e.GetPassState() {
	case State_PassState_COMPLETE:
		if err := e.GetResult().Validate(); err != nil {
			return errors.Wrap(err, "result")
		}
		if e.GetResult().GetSuccess() {
			replicas := int(e.GetReplicas())
			nexecStates := len(e.GetExecStates())
			if nexecStates != replicas {
				return errors.Errorf(
					"replicas(%d) must match len(exec_states) (%d)",
					replicas, nexecStates,
				)
			}
		} else if e.GetResult().IsEmpty() {
			return errors.New("result: cannot be empty when pass is complete")
		}
	case State_PassState_CANCELING:
		if err := e.GetResult().Validate(); err != nil {
			return errors.Wrap(err, "result")
		}
		if !e.GetResult().GetCanceled() {
			return errors.New("result: must be canceled while pass is canceling")
		}
	default:
		if !e.GetResult().IsEmpty() {
			return errors.New("result: cannot be set before cancellation or completion")
		}
		if e.GetPassState() == State_PassState_PENDING {
			if len(e.GetExecStates()) != 0 {
				return errors.New("exec_states must be empty when pending")
			}
		}
	}

	// Require checking-state exec states to match replicas and succeed.
	if e.GetPassState() == State_PassState_CHECKING {
		// Require checking-state exec states to match replicas and succeed.
		execStates := e.GetExecStates()
		if len(execStates) != int(e.GetReplicas()) {
			return errors.New("exec_states len must match replicas in checking state")
		}
		for i, execState := range execStates {
			if !execState.GetResult().IsSuccessful() {
				return errors.Errorf("exec_states[%d]: must be successful in checking state", i)
			}
		}
	}

	return nil
}

// IsComplete checks if the execution is in the COMPLETE state.
func (e *Pass) IsComplete() bool {
	return e.GetPassState() == State_PassState_COMPLETE
}

// FollowTargetRef follows the reference to the pass target.
// bcs should point to the pass.
func (e *Pass) FollowTargetRef(ctx context.Context, bcs *block.Cursor) (*forge_target.Target, *block.Cursor, error) {
	tgtCs := bcs.FollowRef(3, e.GetTargetRef())
	tgt, err := forge_target.UnmarshalTarget(ctx, tgtCs)
	if err != nil {
		return nil, nil, err
	}
	return tgt, tgtCs, nil
}

// parsePeerID parses the peer ID field.
// Returns empty if not set.
func (e *Pass) parsePeerID() (peer.ID, error) {
	return confparse.ParsePeerID(e.GetPeerId())
}

// ApplySubBlock applies a sub-block change with a field id.
func (e *Pass) ApplySubBlock(id uint32, next block.SubBlock) error {
	switch id {
	case 4:
		v, ok := next.(*forge_target.ValueSet)
		if !ok {
			return block.ErrUnexpectedType
		}
		e.ValueSet = v
	case 5:
		v, ok := next.(*forge_value.Result)
		if !ok {
			return block.ErrUnexpectedType
		}
		e.Result = v
	case 8:
		// no-op
	}
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (e *Pass) GetSubBlocks() map[uint32]block.SubBlock {
	// Collect the value set, result, and exec state sub-blocks.
	m := make(map[uint32]block.SubBlock)
	m[4] = e.GetValueSet()
	m[5] = e.GetResult()
	m[8] = sbset.NewNamedSubBlockSet(&e.ExecStates, nil)
	return m
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (e *Pass) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	switch id {
	case 4:
		return forge_target.NewValueSetSubBlockCtor(&e.ValueSet)
	case 5:
		return forge_value.NewResultSubBlockCtor(&e.Result)
	case 8:
		return func(create bool) block.SubBlock {
			return sbset.NewNamedSubBlockSet(&e.ExecStates, nil)
		}
	}
	return nil
}

// ApplyBlockRef applies a ref change with a field id.
// The reference may be nil if the child block is nil.
func (e *Pass) ApplyBlockRef(id uint32, ptr *block.BlockRef) error {
	switch id {
	case 3:
		e.TargetRef = ptr
	}
	return nil
}

// GetBlockRefs returns all block references by ID.
// May return nil, and values may also be nil.
// Note: the returned references do not include pending references
// (in a cursor).
func (e *Pass) GetBlockRefs() (map[uint32]*block.BlockRef, error) {
	m := make(map[uint32]*block.BlockRef)
	m[3] = e.GetTargetRef()
	return m, nil
}

// GetBlockRefCtor returns the constructor for the block at the ref id.
// Return nil to indicate invalid ref ID or unknown.
func (e *Pass) GetBlockRefCtor(id uint32) block.Ctor {
	switch id {
	case 3:
		return forge_target.NewTargetBlock
	}
	return nil
}

// ComputeOutputs validates replica completion and computes unanimous declared outputs.
// replicas is the threshold of the Pass or the Task accepting its result.
func (e *Pass) ComputeOutputs(outputs []*forge_target.Output, replicas int) (forge_value.ValueSlice, error) {
	// Require enough execution snapshots for the accepting replica threshold.
	execStates := e.GetExecStates()
	if len(execStates) == 0 {
		return nil, errors.New("exec_states cannot be empty")
	}
	if len(execStates) < replicas && replicas != 0 {
		return nil, errors.Errorf("expected %d replicas but got %d", replicas, len(execStates))
	}

	// Validate each exec state and collect its output values.
	execOutputValues := make([]forge_value.ValueSlice, len(execStates))
	for i, execState := range execStates {
		if err := execState.GetExecutionState().EnsureMatches(forge_execution.State_ExecutionState_COMPLETE); err != nil {
			return nil, errors.Wrapf(err, "exec_states[%d]", i)
		}
		execOutputValues[i] = execState.GetValueSet().GetOutputs()
	}

	// Compute the execution outputs.
	return forge_execution.ComputeExecutionOutputs(outputs, execOutputValues)
}

// ApplyExecStates updates the exec states field with the list of Executions.
// bcs can be nil.
func (e *Pass) ApplyExecStates(
	bcs *block.Cursor,
	execObjKeys []string,
	execObjs []*forge_execution.Execution,
) error {
	// Build and validate an exec state for each execution.
	if len(execObjKeys) != len(execObjs) {
		return errors.New("apply exec states: exec objects slice len must match keys slice")
	}

	// Build an exec state for each execution and validate it. A placed Pass
	// accepts results only from Executions at its placement; any other attempt
	// keeps its lifecycle, so the Pass still drains and completes, but none of
	// its outputs.
	states := make([]*ExecState, len(execObjs))
	for i, obj := range execObjs {
		objKey := execObjKeys[i]
		states[i] = newExecState(objKey, obj)
		if placement := e.GetPlacement(); placement.SizeVT() != 0 && !placement.EqualVT(obj.GetPlacement()) {
			states[i].refuseResult(ErrExecutionMisplaced)
		}
		if err := states[i].Validate(); err != nil {
			return errors.Wrapf(err, "executions[%d]", i)
		}
	}

	// Clear the exec state sub-block refs and assign the new states.
	if bcs != nil {
		sbcs := bcs.FollowSubBlock(8)
		sbcs.ClearAllRefs()
	}
	e.ExecStates = states
	return nil
}

// _ is a type assertion
var (
	_ block.Block              = (*Pass)(nil)
	_ block.BlockWithSubBlocks = (*Pass)(nil)
	_ block.BlockWithRefs      = (*Pass)(nil)
)
