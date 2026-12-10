package world

import (
	"context"

	"github.com/pkg/errors"
)

// ObjectRevWaiter is a WorldState that waits for object revisions through a
// key-scoped watch instead of rereading the object after every World commit.
type ObjectRevWaiter interface {
	// WaitObjectRev waits until the object at key reaches rev and returns its
	// revision, with the contract of Engine.WaitObjectRev.
	WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error)
}

// WaitObjectRev waits until the object at key reaches rev on ws and returns its
// revision. It returns ErrObjectNotFound if the object does not exist, unless
// ignoreNotFound is set, in which case it waits for the object to appear. An
// ObjectRevWaiter waits through its watch. Any other WorldState waits on the
// object's own WaitRev, and rereads a missing object after each seqno. That
// reread is right only for a state whose seqno moves on every change. A pending
// write transaction's seqno does not, since a run of same-type changes shares
// one, so a transaction and each wrapper around one is an ObjectRevWaiter.
func WaitObjectRev(ctx context.Context, ws WorldState, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	if waiter, ok := ws.(ObjectRevWaiter); ok {
		return waiter.WaitObjectRev(ctx, key, rev, ignoreNotFound)
	}
	for {
		// Read the seqno before the object, so a creation after the read
		// ends the wait below.
		seqno, err := ws.GetSeqno(ctx)
		if err != nil {
			return 0, err
		}
		obj, found, err := ws.GetObject(ctx, key)
		if err != nil {
			ReleaseObjectState(obj)
			return 0, err
		}

		// Wait on an existing object through its handle.
		if found {
			currRev, err := obj.WaitRev(ctx, rev, ignoreNotFound)
			ReleaseObjectState(obj)
			return currRev, err
		}
		if !ignoreNotFound {
			return 0, ErrObjectNotFound
		}

		// Wait for a later commit, which may create the object.
		if _, err := ws.WaitSeqno(ctx, seqno+1); err != nil {
			return 0, err
		}
	}
}

// WaitObjectChange waits until an object differs from the root a reader saw in
// seen: another root or revision, its deletion, or, for an object seen missing,
// its creation. A replay that installs a reordered World can give an object a
// different root at the same or a lower revision, and that ends the wait on a
// World whose state is an ObjectRootWaiter. A view reads seen with
// GetObjectRootRefsBatch or GetObjectRoot before it reads the objects, so a
// change after the read ends the wait. A seen that exists must carry the root
// read with its revision: one without it never matches, and its wait returns
// at once. A caller that waits long after its read compares the
// roots first. With no objects it waits until ctx ends.
func WaitObjectChange(ctx context.Context, ws WorldState, seen ...*ObjectRootRef) error {
	// Wait on one object directly.
	if len(seen) == 1 {
		return waitObjectRootChange(ctx, ws, seen[0])
	}

	// Wait on every object at once.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	done := make(chan error, len(seen))
	for _, ref := range seen {
		go func() {
			done <- waitObjectRootChange(ctx, ws, ref)
		}()
	}

	// Take the first change, or the end of ctx when there are no objects.
	var err error
	pending := len(seen)
	select {
	case <-ctx.Done():
		err = ctx.Err()
	case err = <-done:
		pending--
	}

	// Cancel the other waits and let them finish before returning.
	cancel()
	for range pending {
		<-done
	}
	return err
}

// waitObjectRootChange waits until the object differs from ref.
func waitObjectRootChange(ctx context.Context, ws WorldState, ref *ObjectRootRef) error {
	if waiter, ok := ws.(ObjectRootWaiter); ok {
		return waiter.WaitObjectRoot(ctx, ref)
	}
	return waitObjectRevChange(ctx, stateRevWaiter{ws}, ref)
}

// ObjectRootWaiter is a WorldState or Engine that wakes a waiter when a
// published head changes an object's root, whatever its revision.
type ObjectRootWaiter interface {
	// WaitObjectRoot waits until the object at seen.ObjectKey differs from
	// seen, as SameObjectRoot compares them.
	WaitObjectRoot(ctx context.Context, seen *ObjectRootRef) error
}

// SameObjectRoot reports whether a and b describe the same object state: both
// missing, or both present at the same revision and root. A nil state, one
// never read, matches only another nil state.
func SameObjectRoot(a, b *ObjectRootRef) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.Exists != b.Exists {
		return false
	}
	return !a.Exists || (a.Rev == b.Rev && a.RootRef.EqualVT(b.RootRef))
}

// WaitEngineObjectRoot is WaitObjectRoot on an Engine, for the wrappers that
// forward it.
func WaitEngineObjectRoot(ctx context.Context, e Engine, seen *ObjectRootRef) error {
	if waiter, ok := e.(ObjectRootWaiter); ok {
		return waiter.WaitObjectRoot(ctx, seen)
	}
	return waitObjectRevChange(ctx, e, seen)
}

// waitObjectRevChange waits for a later revision of the object, its deletion
// or its creation. It is the wait of a World without an ObjectRootWaiter,
// whose object revisions only rise.
func waitObjectRevChange(ctx context.Context, w ObjectRevWaiter, ref *ObjectRootRef) error {
	if !ref.Exists {
		_, err := w.WaitObjectRev(ctx, ref.ObjectKey, 0, true)
		return err
	}
	_, err := w.WaitObjectRev(ctx, ref.ObjectKey, ref.Rev+1, false)
	if errors.Is(err, ErrObjectNotFound) {
		return nil
	}
	return err
}

// stateRevWaiter waits on a WorldState's object revisions through
// WaitObjectRev.
type stateRevWaiter struct {
	// ws is the waited state.
	ws WorldState
}

// WaitObjectRev waits through WaitObjectRev on ws.
func (s stateRevWaiter) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	return WaitObjectRev(ctx, s.ws, key, rev, ignoreNotFound)
}

// WaitObjectRevBySeqno waits for an object revision by rereading the object
// after every World revision. Engines without a key-scoped change watch use
// WaitObjectRevBySeqno.
// Each World commit costs every waiter one read transaction.
func WaitObjectRevBySeqno(
	ctx context.Context,
	e Engine,
	key string,
	rev uint64,
	ignoreNotFound bool,
) (uint64, error) {
	// Reuse the World operation retry policy for each reread.
	ws := &engineWorldState{e: e}
	for {
		// Read the object revision together with the World revision it was read at.
		var seqno, currRev uint64
		var found bool
		err := ws.performOp(ctx, false, func(tx Tx) error {
			// Read the World revision the next wait starts after.
			var err error
			seqno, err = tx.GetSeqno(ctx)
			if err != nil {
				return err
			}

			// Read the object revision from the same snapshot.
			currRev, found, err = GetObjectRev(ctx, tx, key)
			return err
		})
		if err != nil {
			return 0, err
		}

		// Return a satisfied revision or a missing object the caller rejects.
		if found && currRev >= rev {
			return currRev, nil
		}
		if !found && !ignoreNotFound {
			return 0, ErrObjectNotFound
		}

		// Wait for any later World revision, then reread.
		if _, err := e.WaitSeqno(ctx, seqno+1); err != nil {
			return 0, err
		}
	}
}

// GetObjectRoot reads the root of the object at key in the form
// WaitObjectChange compares: its revision and root, or Exists false.
func GetObjectRoot(ctx context.Context, ws WorldState, key string) (*ObjectRootRef, error) {
	refs, err := GetObjectRootRefsBatch(ctx, ws, []string{key})
	if err != nil {
		return nil, err
	}
	return refs[0], nil
}

// GetObjectRev returns the revision of the object at key and whether it exists.
func GetObjectRev(ctx context.Context, ws WorldState, key string) (uint64, bool, error) {
	// Look up the object, releasing its state after the read.
	obj, found, err := ws.GetObject(ctx, key)
	defer ReleaseObjectState(obj)
	if err != nil || !found {
		return 0, false, err
	}

	// Read the revision from the object's root reference.
	_, rev, err := obj.GetRootRef(ctx)
	if err != nil {
		return 0, false, err
	}
	return rev, true, nil
}

// _ is a type assertion
var (
	_ ObjectRootWaiter = (*engineWorldState)(nil)
	_ ObjectRootWaiter = (*guardedEngine)(nil)
	_ ObjectRootWaiter = (*guardedWorldState)(nil)
	_ ObjectRootWaiter = (*readSetWorldState)(nil)
	_ ObjectRootWaiter = (*ReadTrackingEngine)(nil)
	_ ObjectRootWaiter = (*RefCountEngine)(nil)
	_ ObjectRootWaiter = (*RefCountTx)(nil)
)
