package world_vlogger

import (
	"context"

	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// ObjectState implements ObjectState wrapped with verbose logging.
type ObjectState struct {
	// ObjectState is the underlying ObjectState object.
	world.ObjectState

	// ble is the base logger.
	ble *logrus.Entry
}

// NewObjectState constructs a new object state vlogger.
func NewObjectState(le *logrus.Entry, objectState world.ObjectState) *ObjectState {
	return &ObjectState{
		ObjectState: objectState,
		ble:         le,
	}
}

// Release releases the handle owned by this logging wrapper.
func (o *ObjectState) Release() {
	world.ReleaseObjectState(o.ObjectState)
}

// le returns a logger with object fields.
func (o *ObjectState) le() *logrus.Entry {
	return o.ble.WithField("object-key", objectKeyForLogging(o.GetKey()))
}

// GetModSeqno returns the wrapped object's ModSeqno.
func (o *ObjectState) GetModSeqno(ctx context.Context) (seqno uint64, err error) {
	defer func() {
		o.le().Debugf("GetModSeqno() => seqno(%v) err(%v)", seqno, err)
	}()
	return o.ObjectState.GetModSeqno(ctx)
}

// GetRootRef returns the root reference.
// Returns the revision number.
func (o *ObjectState) GetRootRef(ctx context.Context) (ref *bucket.ObjectRef, rev uint64, err error) {
	defer func() {
		o.le().Debugf(
			"GetRootRef() => ref(%v) rev(%v) err(%v)",
			objectRefForLogging(ref),
			rev,
			err,
		)
	}()

	return o.ObjectState.GetRootRef(ctx)
}

// SetRootRef changes the root reference of the object.
// Increments the revision of the object if changed.
// Returns revision just after the change was applied.
func (o *ObjectState) SetRootRef(ctx context.Context, nref, expectedRootRef *bucket.ObjectRef) (rev uint64, err error) {
	defer func() {
		o.le().Debugf(
			"SetRootRef(%s, expected %s) => rev(%v) err(%v)",
			objectRefForLogging(nref),
			objectRefForLogging(expectedRootRef),
			rev,
			err,
		)
	}()

	return o.ObjectState.SetRootRef(ctx, nref, expectedRootRef)
}

// ApplyObjectOp applies a batch operation at the object level.
// The handling of the operation is operation-type specific.
// Returns the revision following the operation execution.
// If nil is returned for the error, implies success.
// If sysErr is set, the error is treated as a transient system error.
// Returns rev, sysErr, err.
func (o *ObjectState) ApplyObjectOp(ctx context.Context, op world.Operation, opSender peer.ID) (rev uint64, sysErr bool, err error) {
	if op == nil {
		return 0, false, world.ErrEmptyOp
	}

	le := o.le()
	defer func() {
		le.Debugf(
			"ApplyObjectOp(%s, %s) => rev(%v) sysErr(%v) err(%v)",
			op.TypeID(),
			opSender.String(),
			rev, sysErr, err,
		)
	}()
	return o.ObjectState.ApplyObjectOp(ctx, NewOperation(le, op), opSender)
}

// IncrementRev increments the revision of the object.
// Returns revision just after the change was applied.
func (o *ObjectState) IncrementRev(ctx context.Context) (rev uint64, err error) {
	defer func() {
		o.le().Debugf(
			"IncrementRev() => rev(%v) err(%v)",
			rev,
			err,
		)
	}()
	return o.ObjectState.IncrementRev(ctx)
}

// WaitRev waits until the object rev is >= the specified revision.
// Returns ErrObjectNotFound if the object is deleted.
// If ignoreNotFound is set, waits for the object to exist.
// Returns the new rev.
func (o *ObjectState) WaitRev(ctx context.Context, rev uint64, ignoreNotFound bool) (orev uint64, oerr error) {
	defer func() {
		if oerr != context.Canceled {
			o.le().Debugf(
				"WaitRev(%v, %v) => rev(%v) err(%v)",
				rev,
				ignoreNotFound,
				orev,
				oerr,
			)
		}
	}()

	return o.ObjectState.WaitRev(ctx, rev, ignoreNotFound)
}

// _ is a type assertion
var _ world.ObjectState = (*ObjectState)(nil)
