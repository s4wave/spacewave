package world

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/net/peer"
)

// engineWorldStateObject is a ObjectState attached to an EngineWorldState.
type engineWorldStateObject struct {
	e   *engineWorldState
	key string
}

// newEngineWorldStateObject creates an object attached to an EngineWorldState.
func newEngineWorldStateObject(e *engineWorldState, key string) *engineWorldStateObject {
	return &engineWorldStateObject{e: e, key: key}
}

// GetKey returns the key this state object is for.
func (e *engineWorldStateObject) GetKey() string {
	return e.key
}

// GetRootRef returns the root reference.
func (e *engineWorldStateObject) GetRootRef(ctx context.Context) (*bucket.ObjectRef, uint64, error) {
	var outRef *bucket.ObjectRef
	var outRev uint64
	err := e.e.performOp(ctx, false, func(tx Tx) error {
		// Acquire the transaction object and read its root and revision.
		obj, err := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		outRef, outRev, err = obj.GetRootRef(ctx)
		return err
	})
	return outRef, outRev, err
}

// GetModSeqno returns the World seqno after the last commit that changed the
// object.
func (e *engineWorldStateObject) GetModSeqno(ctx context.Context) (uint64, error) {
	var seqno uint64
	err := e.e.performOp(ctx, false, func(tx Tx) error {
		// Read the object's ModSeqno in a read transaction.
		obj, err := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		seqno, err = obj.GetModSeqno(ctx)
		return err
	})
	return seqno, err
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref is empty, will default to the object RootRef.
// If the ref Bucket ID is empty, uses the same bucket + volume as the world.
// The lookup cursor will be released after cb returns.
func (e *engineWorldStateObject) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	return e.e.performOp(ctx, false, func(tx Tx) error {
		if ref.GetEmpty() {
			obj, err := MustGetObject(ctx, tx, e.key)
			defer ReleaseObjectState(obj)
			if err != nil {
				return err
			}
			rootRef, _, err := obj.GetRootRef(ctx)
			if err != nil {
				return err
			}
			ref = rootRef
		}
		return tx.AccessWorldState(ctx, ref, cb)
	})
}

// SetRootRef changes the root reference of the object.
func (e *engineWorldStateObject) SetRootRef(ctx context.Context, nref, expectedRootRef *bucket.ObjectRef) (uint64, error) {
	// A prepared replacement cannot rebuild itself after supersession. Return
	// that decision to its writer instead of retrying the same stale bytes.
	if !e.e.write {
		return 0, tx.ErrNotWrite
	}
	ctx, _ = withWrite(ctx, true)
	expectedRootRef = ObjectSetExpectation(expectedRootRef)
	perform := e.e.performOp
	if expectedRootRef != nil {
		perform = e.e.performOpOnce
	}

	// Carry the writer's exact base into the publication transaction.
	var outRev uint64
	err := perform(ctx, true, func(tx Tx) error {
		obj, berr := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if berr == nil {
			outRev, berr = obj.SetRootRef(ctx, nref, expectedRootRef)
		}
		return berr
	})
	return outRev, err
}

// errRootRefChanged reports that another writer changed the object between
// the read and the publication of an accessObjectState attempt.
var errRootRefChanged = errors.New("object root changed during access")

// stagedAccessAttempts is how many times accessObjectState builds off the
// writer before it builds under it. Each lost race costs the caller one build.
// Past this many, steady writers to the object could starve the caller, so the
// last attempt holds the writer for one build and always publishes.
const stagedAccessAttempts = 3

// accessObjectState applies cb to the object root and publishes the result
// only when the object still has the revision cb read. Reading and publishing
// are separate transactions so cb runs off the engine writer. A concurrent
// change replays cb against the new root instead of overwriting it. After
// stagedAccessAttempts lost races, cb runs once more inside a write
// transaction, where no other writer can move the root.
//
// Invariants: the object publishes the whole result of one cb run or nothing,
// and cb's result is published only onto the root that run read, so an
// attempt never overwrites a write it did not merge onto. cb runs once per
// attempt and must check against the root it is given whatever it requires
// of the object.
//
// A stage that retired during the build counts as a lost race.
//
// Without updateWorld the caller publishes the returned root itself, so the
// build is not staged here. A staged attempt builds through build when it is
// set, and the caller holds its writes. Otherwise each attempt opens a stage
// of its own. The attempt under the writer builds through its transaction.
func (e *engineWorldStateObject) accessObjectState(
	ctx context.Context,
	updateWorld bool,
	build AccessWorldStateFunc,
	cb AccessObjectCb,
) (*bucket.ObjectRef, bool, error) {
	// Build against the current root for a caller that publishes it.
	if !updateWorld {
		initRef, _, err := e.GetRootRef(ctx)
		if err != nil {
			return nil, false, err
		}
		return accessObjectRoot(ctx, e.AccessWorldState, initRef, cb)
	}

	// Build off the writer until the build publishes onto the revision it
	// read, or it has lost stagedAccessAttempts races.
	for range stagedAccessAttempts {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		outRef, dirty, err := e.publishObjectState(ctx, build, cb)
		if !errors.Is(err, errRootRefChanged) {
			return outRef, dirty, err
		}
	}

	// Build and publish under the writer, which no other writer can race.
	var outRef *bucket.ObjectRef
	var dirty bool
	err := e.e.performOp(ctx, true, func(tx Tx) error {
		// Build onto the transaction's object, which publishes with the commit.
		obj, err := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if err != nil {
			return err
		}
		outRef, dirty, err = AccessObjectState(ctx, obj, true, cb)
		return err
	})
	return outRef, dirty, err
}

// publishObjectState builds through build, or a World stage of its own when
// build is nil, and publishes the result onto the revision the build read. The
// stage keeps the build alive until the publishing transaction returns. A
// conflicting or failed publication leaves the build to the sweep once the
// stage is released.
func (e *engineWorldStateObject) publishObjectState(ctx context.Context, build AccessWorldStateFunc, cb AccessObjectCb) (*bucket.ObjectRef, bool, error) {
	// Read the current root and revision.
	initRef, initRev, err := e.GetRootRef(ctx)
	if err != nil {
		return nil, false, err
	}

	// Build through a stage held until publication returns, unless the
	// caller holds the build.
	ownStage := build == nil
	if ownStage {
		stage, err := e.e.e.StageWorldState(ctx)
		if err != nil {
			return nil, false, err
		}
		defer stage.Release()
		build = stage.AccessWorldState
	}

	// Build the object state through the stage.
	outRef, dirty, err := accessObjectRoot(ctx, build, initRef, cb)

	// SRPC preserves only ErrSuperseded for a retired stage. Retry only a
	// build whose stage this attempt owns, never an uncertain publication.
	if ownStage && IsSuperseded(err) {
		return nil, false, errRootRefChanged
	}
	if err != nil || !dirty {
		return outRef, dirty, err
	}

	// Check the object revision and publish the updated root in one transaction.
	err = e.e.performOp(ctx, true, func(tx Tx) error {
		// Read the object's revision inside the transaction.
		obj, berr := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if berr != nil {
			return berr
		}
		_, rev, berr := obj.GetRootRef(ctx)
		if berr != nil {
			return berr
		}

		// Publish only onto the revision the build read.
		if rev != initRev {
			return errRootRefChanged
		}
		_, berr = obj.SetRootRef(ctx, outRef, ObjectSetExpectation(ObjectRootExpectation(initRef)))
		return berr
	})
	return outRef, dirty, err
}

// ApplyObjectOp applies a batch operation at the object level.
// The handling of the operation is operation-type specific.
// Returns the revision following the operation execution.
// If nil is returned for the error, implies success.
func (e *engineWorldStateObject) ApplyObjectOp(
	ctx context.Context,
	op Operation,
	opSender peer.ID,
) (uint64, bool, error) {
	// Prepare the operation before the transaction takes the writer.
	release, err := PrepareOp(ctx, op)
	if err != nil {
		return 0, true, err
	}
	defer release()

	// Apply it to the object in a transaction of its own.
	var outRev uint64
	var outSysErr bool
	err = e.e.performOp(ctx, true, func(tx Tx) error {
		obj, berr := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if berr == nil {
			outRev, outSysErr, berr = obj.ApplyObjectOp(ctx, op, opSender)
		}
		return berr
	})
	return outRev, outSysErr, err
}

// IncrementRev increments the revision of the object.
// Returns the new latest revision.
func (e *engineWorldStateObject) IncrementRev(ctx context.Context) (uint64, error) {
	var val uint64
	err := e.e.performOp(ctx, true, func(tx Tx) error {
		obj, berr := MustGetObject(ctx, tx, e.key)
		defer ReleaseObjectState(obj)
		if berr == nil {
			val, berr = obj.IncrementRev(ctx)
		}
		return berr
	})
	return val, err
}

// WaitRev waits until the object rev is >= the specified revision.
// Returns ErrObjectNotFound if the object is deleted.
// If ignoreNotFound is set, waits for the object to exist.
// Returns the new rev.
func (e *engineWorldStateObject) WaitRev(
	ctx context.Context,
	rev uint64,
	ignoreNotFound bool,
) (uint64, error) {
	return e.e.e.WaitObjectRev(ctx, e.key, rev, ignoreNotFound)
}

// _ is a type assertion
var _ ObjectState = (*engineWorldStateObject)(nil)
