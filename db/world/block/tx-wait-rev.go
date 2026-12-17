package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
)

// WaitObjectRev waits until the object at key reaches rev and returns its
// revision. It returns ErrObjectNotFound if the object does not exist, unless
// ignoreNotFound is set, in which case it waits for the object to appear.
//
// Only a change that references key wakes the wait, so a change to another
// object costs it nothing, and a create of a missing key wakes it although a
// run of same-type changes leaves the seqno where it was. A read snapshot
// cannot advance: its wait ends with ctx or the snapshot's discard.
func (t *Tx) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	for {
		// Read the revision under the read lock, which a writer's change holds
		// the write lock against.
		var woken *revWait
		var currRev uint64
		var found bool
		err := t.lockedLive(ctx, func() error {
			// Take the wake first, so a later change closes it.
			woken = t.state.objectWake(key)

			// Read the object's revision, if it exists.
			obj, ok, err := t.state.getObject(ctx, key)
			if err != nil || !ok {
				return err
			}
			found = true
			_, currRev, err = obj.GetRootRef(ctx)
			return err
		})
		if err != nil {
			woken.Leave()
			return 0, err
		}

		// Return a satisfied revision or a missing object the caller rejects.
		if found && currRev >= rev {
			woken.Leave()
			return currRev, nil
		}
		if !found && !ignoreNotFound {
			woken.Leave()
			return 0, world.ErrObjectNotFound
		}

		// Wait for the next change to key.
		if err := t.state.waitRev(ctx, woken); err != nil {
			return 0, err
		}
	}
}

// WaitObjectRoot waits until the object at seen.ObjectKey differs from seen:
// another root or revision, its deletion or its creation.
//
// Only a change that references seen.ObjectKey wakes the wait. A read snapshot
// cannot advance: its wait ends with ctx or the snapshot's discard.
func (t *Tx) WaitObjectRoot(ctx context.Context, seen *world.ObjectRootRef) error {
	key := seen.ObjectKey
	for {
		// Read the object's root under the read lock, which a writer's change
		// holds the write lock against.
		var woken *revWait
		var curr *world.ObjectRootRef
		err := t.lockedLive(ctx, func() error {
			// Take the wake first, so a later change closes it.
			woken = t.state.objectWake(key)

			// Read the object's root ref, if it exists.
			refs, err := t.state.GetObjectRootRefsBatch(ctx, []string{key})
			if err != nil {
				return err
			}
			curr = refs[0]
			return nil
		})
		if err != nil {
			woken.Leave()
			return err
		}

		// Return once the object's root differs from seen.
		if !world.SameObjectRoot(curr, seen) {
			woken.Leave()
			return nil
		}

		// Wait for the next change to key.
		if err := t.state.waitRev(ctx, woken); err != nil {
			return err
		}
	}
}

// WaitObjectRev waits until the object at key reaches rev, with the contract
// of Tx.WaitObjectRev, on the transaction's pending writer or read snapshot.
//
// A read snapshot's wait can end in two ways besides its context. A discard
// that carries no reason, as when a storage invalidation replaces the
// snapshot's reader, wraps tx.ErrDiscarded, and the wait runs again on the
// replacement. The retirement of the engine is final: it reports
// world.ErrEngineRetired, which the wait returns instead of retrying.
func (e *EngineTx) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	return performOpValue(ctx, e, func(tx *Tx) (uint64, error) {
		return tx.WaitObjectRev(ctx, key, rev, ignoreNotFound)
	})
}

// WaitObjectRoot waits until the object at seen.ObjectKey differs from seen,
// with the contract of Tx.WaitObjectRoot, on the transaction's pending writer
// or read snapshot.
func (e *EngineTx) WaitObjectRoot(ctx context.Context, seen *world.ObjectRootRef) error {
	return e.performOp(ctx, func(tx *Tx) error {
		return tx.WaitObjectRoot(ctx, seen)
	})
}

// _ is a type assertion
var (
	_ world.ObjectRevWaiter  = (*Tx)(nil)
	_ world.ObjectRevWaiter  = (*EngineTx)(nil)
	_ world.ObjectRootWaiter = (*Tx)(nil)
	_ world.ObjectRootWaiter = (*EngineTx)(nil)
	_ world.ObjectRootWaiter = (*rehearsalTx)(nil)
	_ world.ObjectRootWaiter = (*recordedTx)(nil)
)
