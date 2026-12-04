package world

import (
	"context"

	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/net/peer"
)

// ObjectState contains the object state interface.
// Represents a handle a object in the store.
type ObjectState interface {
	// GetKey returns the key this state object is for.
	GetKey() string

	// GetRootRef returns the root reference.
	// Returns the revision number.
	GetRootRef(ctx context.Context) (*bucket.ObjectRef, uint64, error)

	// AccessWorldState builds a bucket lookup cursor with an optional ref.
	// If the ref is empty, will default to the object RootRef.
	// If the ref Bucket ID is empty, uses the same bucket + volume as the world.
	// The lookup cursor will be released after cb returns.
	AccessWorldState(
		ctx context.Context,
		ref *bucket.ObjectRef,
		cb func(*bucket_lookup.Cursor) error,
	) error

	// SetRootRef changes the root only if expectedRootRef still matches.
	// A prepared replacement must carry the exact root its writer read.
	// Nil requests transaction-local capture, not an unconditional replay;
	// RPC clients must supply an explicit ref, including for an empty body.
	// Increments the revision of the object if changed.
	// Returns revision just after the change was applied.
	SetRootRef(ctx context.Context, nref, expectedRootRef *bucket.ObjectRef) (uint64, error)

	// ApplyObjectOp applies a batch operation at the object level.
	// The handling of the operation is operation-type specific.
	// Returns the revision following the operation execution.
	// If nil is returned for the error, implies success.
	// If sysErr is set, the error is treated as a transient system error.
	// Returns rev, sysErr, err.
	ApplyObjectOp(
		ctx context.Context,
		op Operation,
		opSender peer.ID,
	) (rev uint64, sysErr bool, err error)

	// IncrementRev increments the revision of the object.
	// Returns revision just after the change was applied.
	IncrementRev(ctx context.Context) (uint64, error)

	// WaitRev waits until the object rev is >= the specified rev.
	// Returns ErrObjectNotFound if the object is deleted.
	// If ignoreNotFound is set, waits for the object to exist.
	// Returns the new rev.
	WaitRev(ctx context.Context, rev uint64, ignoreNotFound bool) (uint64, error)

	// ObjectModSeqnoReader orders the object's changes with the rest of the
	// World. A wrapper forwards it to the state it wraps.
	ObjectModSeqnoReader
}

// ObjectRootExpectation preserves a captured read root as an explicit
// expectation, including when the object body was cleared to nil. Call this
// after reading, never to fill an omitted prepared request at the server.
func ObjectRootExpectation(ref *bucket.ObjectRef) *bucket.ObjectRef {
	if ref == nil {
		return &bucket.ObjectRef{}
	}
	return ref
}

// ObjectModSeqnoReader reports the World seqno after the last commit that
// changed an object. Rev counts the object's own changes. ModSeqno orders them
// with every other change in the World, so a reader can watch for changes
// after it.
type ObjectModSeqnoReader interface {
	// GetModSeqno returns the World seqno after the last commit that changed
	// the object.
	GetModSeqno(ctx context.Context) (uint64, error)
}
