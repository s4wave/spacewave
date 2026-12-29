package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// ObjectState implements the ObjectState interface attached to block cursor.
type ObjectState struct {
	// w owns this object's transaction and change records.
	w *WorldState
	// bcs points to the object's metadata in the World index.
	bcs *block.Cursor
	// key identifies the object within the World.
	key string
}

// NewObjectState constructs a new ObjectState from a block cursor and world state.
func NewObjectState(ctx context.Context, w *WorldState, bcs *block.Cursor) (*ObjectState, error) {
	// Unmarshal the object and require a key.
	s := &ObjectState{w: w, bcs: bcs}
	obj, err := UnmarshalObject(ctx, bcs)
	if err != nil {
		return nil, err
	}
	s.key = obj.GetKey()
	if s.key == "" {
		return nil, world.ErrEmptyObjectKey
	}
	return s, nil
}

// GetKey returns the key this state object is for.
func (o *ObjectState) GetKey() string {
	return o.key
}

// GetWorldState returns the World state that holds the object.
func (o *ObjectState) GetWorldState() world.WorldState {
	return o.w
}

// GetRootRef returns the root reference of the object.
func (o *ObjectState) GetRootRef(ctx context.Context) (*bucket.ObjectRef, uint64, error) {
	root, err := o.GetRoot(ctx)
	if err != nil {
		return nil, 0, err
	}
	return o.w.externalObjectRef(root.GetRootRef()), root.GetRev(), nil
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref is empty, AccessWorldState defaults to the object RootRef.
// If the ref Bucket ID is empty, AccessWorldState uses the same bucket +
// volume as the world.
// The lookup cursor will be released after cb returns.
func (o *ObjectState) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	var err error
	if ref.GetEmpty() {
		ref, _, err = o.GetRootRef(ctx)
		if err != nil {
			return err
		}
	}
	return o.w.AccessWorldState(ctx, ref, cb)
}

// SetRootRef changes the root reference of the object.
func (o *ObjectState) SetRootRef(ctx context.Context, nref, expectedRootRef *bucket.ObjectRef) (uint64, error) {
	// Validate the new root ref and return the current revision when it is unchanged.
	if err := nref.Validate(); err != nil {
		return 0, err
	}
	nref = o.w.localObjectRef(nref)
	root, err := o.GetRoot(ctx)
	if err != nil {
		return 0, err
	}

	// Compare under the existing transaction lock, before even a no-op set.
	// Same-bucket refs compare in their World-local form, so replicas need
	// no participant-local bucket ID. This compares refs, not stored bodies.
	// A present expectation is always checked, whatever this process's
	// switch says, so every replica replays a stored record alike.
	if expected := o.w.localObjectRef(expectedRootRef); expected != nil &&
		!root.GetRootRef().EqualsRef(expected) {
		return 0, o.w.failWrite(&world.ObjectRootMovedError{
			Key:      o.key,
			Expected: expected,
			Held:     root.GetRootRef(),
		})
	}

	// Preserve a matching no-op without incrementing its revision.
	if root.GetRootRef().EqualsRef(nref) {
		// no-op
		return root.GetRev(), nil
	}

	// Keep the previous root when the changelog will link it.
	rebuilt := world.RebuiltRoot(ctx)
	var prevBlk *Object
	if !rebuilt {
		prevBlk = root.Clone()
	}

	// Clone the root, store the new ref, and advance the revision.
	root = root.Clone()
	root.RootRef = nref
	root.Rev++
	r := root.Rev

	// Store the updated root.
	if err := o.setRoot(ctx, root); err != nil {
		return 0, err
	}
	o.w.noteSetRoot(ctx, o.key, nref)

	// Log a rebuilt root without linking either Object block, so the changelog
	// holds neither the new version nor the one it replaced. Invariant: the
	// live root stays reachable through the object tree at checkpoint time,
	// operations above the checkpoint rebuild it on replay, and GC may reclaim
	// any replaced rebuilt root once no live World or pin holds it.
	if rebuilt {
		_, err := o.w.queueWorldChange(ctx, &WorldChange{
			Key:        o.key,
			ChangeType: WorldChangeType_WorldChange_OBJECT_REBUILD,
			ObjectRev:  r,
		})
		return r, err
	}

	// Queue the object-set change and link the current and previous roots.
	changeBcs, err := o.w.queueWorldChange(ctx, &WorldChange{
		Key:        o.key,
		ChangeType: WorldChangeType_WorldChange_OBJECT_SET,
	})
	if err != nil {
		return r, err
	}
	if changeBcs != nil {
		nbcs := o.bcs
		changeBcs.SetRef(5, nbcs)
		prevBcs := o.bcs.Detach(false) // clone bcs for previous revision
		prevBcs.SetBlock(prevBlk, true)
		changeBcs.SetRef(6, prevBcs)
		o.w.noteLoggedRoot(ctx, nref)
	}

	return r, nil
}

// ApplyObjectOp applies a batch operation at the object level.
// The handling of the operation is operation-type specific.
// Returns the revision after the operation executes.
// If nil is returned for the error, the operation succeeded.
func (o *ObjectState) ApplyObjectOp(
	rctx context.Context,
	op world.Operation,
	opSender peer.ID,
) (uint64, bool, error) {
	// Reject an empty operation.
	if op == nil {
		return 0, false, world.ErrEmptyOp
	}
	if err := world.ValidateOp(op); err != nil {
		return 0, false, err
	}

	// Cancel the apply context when the operation returns.
	ctx, subCtxCancel := context.WithCancel(rctx)
	defer subCtxCancel()

	// Apply the object operation within the write's budget, through a handle
	// that carries the guards of the guarded states the op came through, and
	// fail it with any guard error its tree recorded, so no commit keeps it.
	ctx = world.WithWriteBudget(ctx, o.w.budget)
	sysErr, err := world.ApplyWorldObjectOp(ctx, o.w.le, op, world.GuardOpObjectState(ctx, o, o.w), opSender)
	sysErr, err = world.GuardOpResult(ctx, sysErr, err)
	if err != nil {
		return 0, sysErr, err
	}

	// Read the revision after the operation.
	_, rev, err := o.GetRootRef(ctx)
	if err != nil {
		return rev, true, err
	}

	return rev, false, nil
}

// IncrementRev increments the revision of the object.
// Returns the new latest revision.
func (o *ObjectState) IncrementRev(ctx context.Context) (uint64, error) {
	return o.incrementRev(ctx, true)
}

// incrementRev increments the object rev optionally adding a changelog entry.
func (o *ObjectState) incrementRev(ctx context.Context, addToChangelog bool) (uint64, error) {
	return o.incrementRevBy(ctx, 1, addToChangelog)
}

// incrementRevBy applies a batch's revision delta with one immutable root copy.
func (o *ObjectState) incrementRevBy(ctx context.Context, count uint64, addToChangelog bool) (uint64, error) {
	// Read the root and queue a revision change when requested.
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	root, err := o.GetRoot(ctx)
	if err != nil {
		return 0, err
	}
	nrev := root.Rev + count
	if addToChangelog {
		_, err = o.w.queueWorldChange(ctx, &WorldChange{
			Key:        o.key,
			ChangeType: WorldChangeType_WorldChange_OBJECT_INC_REV,
			ObjectRev:  nrev,
		})
		if err != nil {
			return 0, err
		}
	}

	// Copy the root and store the new revision.
	root = root.Clone()
	root.Rev = nrev
	if err := o.setRoot(ctx, root); err != nil {
		return 0, err
	}
	return nrev, nil
}

// setRoot updates both the metadata and its content-derived index entry.
// IAVL follows mutable cursors directly. Okra and the page tree must rebuild the entry's hash
// and page boundaries after its value changes.
func (o *ObjectState) setRoot(ctx context.Context, root *Object) error {
	// Write the root block and rebuild a packed index entry.
	cursor, err := o.getCursor(ctx)
	if err != nil {
		return err
	}
	cursor.SetBlock(root, true)
	o.bcs = cursor
	o.w.markObjectWritten(o.key, cursor)
	if replacesRecords(o.w.objTree) {
		return o.w.objTree.SetCursorAtKey(ctx, []byte(objectKeyPrefix+o.key), cursor, false)
	}
	return nil
}

// WaitRev waits until the object rev is >= the specified rev.
// Returns ErrObjectNotFound if the object is deleted.
// If ignoreNotFound is set, waits for the object to exist.
// Returns the new rev. Only a change to this object's key wakes the wait.
func (o *ObjectState) WaitRev(
	ctx context.Context,
	rev uint64,
	ignoreNotFound bool,
) (uint64, error) {
	for {
		if err := ctx.Err(); err != nil {
			return 0, err
		}

		// Take the key's wake before reading the revision.
		woken := o.w.objectWake(o.key)

		_, currRev, err := o.GetRootRef(ctx)
		if err != nil && (err != world.ErrObjectNotFound || !ignoreNotFound) {
			woken.Leave()
			return 0, err
		}
		if err == nil && currRev >= rev {
			woken.Leave()
			return currRev, nil
		}

		if err := o.w.waitRev(ctx, woken); err != nil {
			return 0, err
		}
	}
}

// GetRoot unmarshals the root from the block cursor.
func (o *ObjectState) GetRoot(ctx context.Context) (*Object, error) {
	cursor, err := o.getCursor(ctx)
	if err != nil {
		return nil, err
	}
	return UnmarshalObject(ctx, cursor)
}

// getCursor resolves replaced packed pages without mutating a read handle.
func (o *ObjectState) getCursor(ctx context.Context) (*block.Cursor, error) {
	// Packed writes replace pages. Resolve the current entry so retained
	// handles see this writer's changes. Readonly handles keep their
	// immutable cursor.
	if replacesRecords(o.w.objTree) && o.w.write {
		cursor, err := o.w.objTree.GetCursorAtKey(ctx, []byte(objectKeyPrefix+o.key))
		if err != nil {
			return nil, err
		}
		if cursor == nil {
			return nil, world.ErrObjectNotFound
		}
		return cursor, nil
	}
	return o.bcs, nil
}

// _ is a type assertion.
var (
	_ world.ObjectState      = (*ObjectState)(nil)
	_ world.WorldStateGetter = (*ObjectState)(nil)
)
