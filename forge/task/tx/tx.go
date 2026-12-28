package task_tx

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	forge_target "github.com/s4wave/spacewave/forge/target"
	forge_task "github.com/s4wave/spacewave/forge/task"
	forge_value "github.com/s4wave/spacewave/forge/value"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// Transaction is an instance of a transaction object.
type Transaction interface {
	// MarshalVT marshals to binary.
	MarshalVT() ([]byte, error)
	// UnmarshalVT unmarshals from binary.
	UnmarshalVT(data []byte) error

	// GetTxType returns the transaction's type.
	GetTxType() TxType
	// Validate checks the transaction cursorily.
	// Note: Validate should not fetch network data.
	Validate() error
	// ExecuteTx executes the transaction against the task instance.
	// bcs is located at the task state root.
	// The result is written into bcs.
	ExecuteTx(
		ctx context.Context,
		worldState world.WorldState,
		sender peer.ID,
		objKey string,
		bcs *block.Cursor,
		root *forge_task.Task,
	) error
}

// Validate checks the transaction cursorily.
func (t *Tx) Validate() error {
	// Validate the object key, tx type, and the located transaction.
	if len(t.GetTaskObjectKey()) == 0 {
		return errors.Wrap(world.ErrEmptyObjectKey, "task_object_key")
	}
	if err := t.GetTxType().Validate(); err != nil {
		return err
	}
	ttx, err := t.LocateTx()
	if err != nil {
		return err
	}
	return ttx.Validate()
}

// Validate checks the execution tx type is in range.
func (t TxType) Validate() error {
	switch t {
	case TxType_TxType_UPDATE_INPUTS:
		return nil
	case TxType_TxType_START:
		return nil
	case TxType_TxType_UPDATE_WITH_PASS_STATE:
		return nil
	case TxType_TxType_COMPLETE:
		return nil
	case TxType_TxType_RETRY:
		return nil
	case TxType_TxType_COMPLETE_CACHED:
		return nil
	default:
		return errors.Wrap(world.ErrUnhandledOp, t.String())
	}
}

// LocateTx returns the sub-block for the transaction.
func (t *Tx) LocateTx() (Transaction, error) {
	switch t.GetTxType() {
	case TxType_TxType_UPDATE_INPUTS:
		return t.GetTxUpdateInputs(), nil
	case TxType_TxType_START:
		return t.GetTxStart(), nil
	case TxType_TxType_UPDATE_WITH_PASS_STATE:
		return t.GetTxUpdateWithPassState(), nil
	case TxType_TxType_COMPLETE:
		return t.GetTxComplete(), nil
	case TxType_TxType_RETRY:
		return t.GetTxRetry(), nil
	case TxType_TxType_COMPLETE_CACHED:
		return t.GetTxCompleteCached(), nil
	default:
		return nil, errors.Wrap(world.ErrUnhandledOp, t.String())
	}
}

// ApplyWorldOp applies the operation as a world operation.
func (t *Tx) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Locate the concrete transaction for this type.
	ttx, err := t.LocateTx()
	if err != nil {
		return false, err
	}

	// Execute the transaction on the task object with a validation hook.
	objKey := t.GetTaskObjectKey()
	_, _, err = world.AccessWorldObject(ctx, worldHandle, objKey, true, func(bcs *block.Cursor) error {
		// Unmarshal the task and execute the transaction on it.
		ps, err := forge_task.UnmarshalTask(ctx, bcs)
		if err != nil {
			return err
		}
		err = ttx.ExecuteTx(ctx, worldHandle, sender, objKey, bcs, ps)
		if err != nil {
			return err
		}
		bcs.SetPreWriteHook(func(b any) error {
			v, vOk := b.(*forge_task.Task)
			if !vOk {
				return world.NewOpRefusedError(block.ErrUnexpectedType)
			}
			return world.NewOpRefusedError(v.Validate())
		})
		return nil
	})
	return false, err
}

// GetPayloadRefs returns the references carried by the transaction's value sets
// that the Task block holds as its own: each block ref, each object ref's
// transform config, and each object ref's root without a bucket ID. A root with
// a bucket ID is in another bucket, so replay does not hold it. The bucket ID of
// the World's own bucket is peer-local, so whoever builds the transaction clears
// it (forge_value.Value.WithoutBucketID).
func (t *Tx) GetPayloadRefs() []*block.BlockRef {
	// Collect the payload references of every value set the Task block holds.
	var refs []*block.BlockRef
	refs = appendValueSetPayloadRefs(refs, t.GetTxUpdateInputs().GetValueSet())
	refs = appendValueSetPayloadRefs(refs, t.GetTxRetry().GetNextInputs())
	refs = appendValueSetPayloadRefs(refs, t.GetTxComplete().GetValueSet())
	return refs
}

// PayloadRefsVersion identifies what GetPayloadRefs returns.
func (t *Tx) PayloadRefsVersion() uint32 {
	return 2
}

// appendValueSetPayloadRefs appends the payload references of each value of vs,
// inputs before outputs.
func appendValueSetPayloadRefs(refs []*block.BlockRef, vs *forge_target.ValueSet) []*block.BlockRef {
	if vs == nil {
		return refs
	}
	for _, val := range vs.GetInputs() {
		refs = appendValuePayloadRefs(refs, val)
	}
	for _, val := range vs.GetOutputs() {
		refs = appendValuePayloadRefs(refs, val)
	}
	return refs
}

// appendValuePayloadRefs appends the payload references of val: its block ref,
// then those of its bucket ref and of its snapshot's root.
func appendValuePayloadRefs(refs []*block.BlockRef, val *forge_value.Value) []*block.BlockRef {
	if val == nil {
		return refs
	}
	if ref := val.GetBlockRef(); !ref.GetEmpty() {
		refs = append(refs, ref)
	}
	refs = appendObjectPayloadRefs(refs, val.GetBucketRef())
	return appendObjectPayloadRefs(refs, val.GetWorldObjectSnapshot().GetRootRef())
}

// appendObjectPayloadRefs appends the non-empty references a block holding ref
// holds in its own bucket, as bucket.ObjectRef.GetBlockRefs reports them: the
// root unless ref names a bucket, then the transform config.
func appendObjectPayloadRefs(refs []*block.BlockRef, ref *bucket.ObjectRef) []*block.BlockRef {
	if ref.GetBucketId() == "" && !ref.GetRootRef().GetEmpty() {
		refs = append(refs, ref.GetRootRef())
	}
	if !ref.GetTransformConfRef().GetEmpty() {
		refs = append(refs, ref.GetTransformConfRef())
	}
	return refs
}

// _ is a type assertion
var (
	_ world.Operation        = (*Tx)(nil)
	_ world.PayloadOperation = (*Tx)(nil)
)
