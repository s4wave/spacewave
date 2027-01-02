package world

import (
	"context"
	"errors"

	"github.com/aperturerobotics/util/ccontainer"
	"github.com/aperturerobotics/util/refcount"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/net/peer"
)

// RefCountEngine is an engine backed by a reference counter.
type RefCountEngine struct {
	// rc retains the resolved engine while an operation or transaction uses it.
	rc *refcount.RefCount[*Engine]
}

// OperationAuthor resolves the current engine's signing device and person.
func (e *RefCountEngine) OperationAuthor(ctx context.Context) (peer.ID, string, error) {
	var device peer.ID
	var person string
	err := e.access(ctx, func(ctx context.Context, val *Engine) error {
		var err error
		device, person, err = (*val).OperationAuthor(ctx)
		return err
	})
	return device, person, err
}

// NewRefCountEngine constructs a new refcount engine.
//
// keepUnref sets if the engine should be kept if there are zero references.
// ctx is used to resolve the value when a reference is added.
// ctx can be nil and updated with SetContext or ClearContext.
func NewRefCountEngine(ctx context.Context, keepUnref bool, resolver EngineResolver) *RefCountEngine {
	return NewRefCountEngineWithCtr(ctx, keepUnref, resolver, nil, nil)
}

// NewRefCountEngineWithCtr builds a new refcount engine that stores the engine
// in the target ccontainers. Either of the ccontainers can be nil.
//
// keepUnref sets if the engine should be kept if there are zero references.
func NewRefCountEngineWithCtr(
	ctx context.Context,
	keepUnref bool,
	resolver EngineResolver,
	target *ccontainer.CContainer[*Engine],
	targetErr *ccontainer.CContainer[*error],
) *RefCountEngine {
	return &RefCountEngine{
		rc: refcount.NewRefCount(ctx, keepUnref, target, targetErr, resolver),
	}
}

// SetContext updates the context used for fetching the bus engine.
//
// Can be nil to prevent / cancel looking up the engine.
func (e *RefCountEngine) SetContext(ctx context.Context) {
	e.rc.SetContext(ctx)
}

// ClearContext clears the context used for fetching the bus engine.
func (e *RefCountEngine) ClearContext() {
	e.rc.ClearContext()
}

// NewTransaction returns a new transaction against the store.
// Indicate write if the transaction will not be read-only.
// Always call Discard() after the caller is done with the transaction.
// Check GetReadOnly, might not return a write tx if write=true.
// The returned transaction retains the resolved engine until Discard.
func (e *RefCountEngine) NewTransaction(ctx context.Context, write bool) (Tx, error) {
	for tries := 0; ; tries++ {
		// Retain the resolved engine for the transaction's lifetime.
		engine, ref, err := e.rc.Wait(ctx)
		if err != nil {
			return nil, err
		}

		// Transfer the engine reference to the transaction after
		// construction, or open it on the successor of a retired engine.
		tx, err := (*engine).NewTransaction(ctx, write)
		if err == nil {
			return NewRefCountTx(tx, ref), nil
		}
		ref.Release()
		if !e.retired(err, tries) {
			return nil, err
		}
	}
}

// NewRehearsalTransaction opens a rehearsal on the resolved engine, which it
// retains until the rehearsal ends. It returns ErrRehearsalUnsupported when
// that engine cannot rehearse.
func (e *RefCountEngine) NewRehearsalTransaction(ctx context.Context) (Tx, error) {
	for tries := 0; ; tries++ {
		// Retain the resolved engine for the rehearsal's lifetime.
		engine, ref, err := e.rc.Wait(ctx)
		if err != nil {
			return nil, err
		}
		re, ok := (*engine).(RehearsalEngine)
		if !ok {
			ref.Release()
			return nil, ErrRehearsalUnsupported
		}

		// Transfer the engine reference to the rehearsal, or open it on the
		// successor of a retired engine.
		tx, err := re.NewRehearsalTransaction(ctx)
		if err == nil {
			return NewRefCountTx(tx, ref), nil
		}
		ref.Release()
		if !e.retired(err, tries) {
			return nil, err
		}
	}
}

// access runs cb on the resolved engine, and again on its successor when the
// engine retired, so a call made across a remount reaches the engine that
// serves the World.
func (e *RefCountEngine) access(ctx context.Context, cb func(ctx context.Context, val *Engine) error) error {
	return e.accessSuccessor(ctx, func(ctx context.Context, val *Engine, _ bool) error {
		return cb(ctx, val)
	})
}

// accessSuccessor is access, telling cb whether it runs on the successor of an
// engine that retired during an earlier run of cb.
func (e *RefCountEngine) accessSuccessor(ctx context.Context, cb func(ctx context.Context, val *Engine, successor bool) error) error {
	successor := false
	for tries := 0; ; tries++ {
		err := e.rc.Access(ctx, func(ctx context.Context, val *Engine) error {
			return cb(ctx, val, successor)
		})
		if !e.retired(err, tries) {
			return err
		}
		successor = true
	}
}

// retired reports whether err says the resolved engine retired, while tries
// stays below maxEngineWorldStateTries, and then drops the engine so the next
// call resolves its successor.
func (e *RefCountEngine) retired(err error, tries int) bool {
	if !errors.Is(err, ErrEngineRetired) || tries >= maxEngineWorldStateTries {
		return false
	}
	e.rc.Invalidate()
	return true
}

// WaitSettled settles an unknown write through the engine (SettleWaiter). It
// waits outside the engine's reference, so a long wait holds no engine open,
// and returns ErrSettleUnsupported for an engine that cannot settle.
func (e *RefCountEngine) WaitSettled(ctx context.Context, opHash []byte) (Head, bool, error) {
	var waiter SettleWaiter
	err := e.access(ctx, func(_ context.Context, val *Engine) error {
		var ok bool
		if waiter, ok = (*val).(SettleWaiter); !ok {
			return ErrSettleUnsupported
		}
		return nil
	})
	if err != nil {
		return Head{}, false, err
	}
	return waiter.WaitSettled(ctx, opHash)
}

// Sync fences durable storage and advances the durable head via the engine.
func (e *RefCountEngine) Sync(ctx context.Context) (bool, error) {
	var fenced bool
	err := e.access(ctx, func(ctx context.Context, val *Engine) error {
		var err error
		fenced, err = (*val).Sync(ctx)
		return err
	})
	return fenced, err
}

// SyncThrough fences durable storage through seqno via the engine.
//
// Like WaitSeqno, a fence an engine's retirement hands to a successor whose
// head is below seqno does not wait for seqno on the replaced World: it fences
// the successor through its own head and returns that durable seqno, below
// seqno, so the caller reads the World again.
func (e *RefCountEngine) SyncThrough(ctx context.Context, seqno uint64) (uint64, error) {
	var durable uint64
	err := e.accessSuccessor(ctx, func(ctx context.Context, val *Engine, successor bool) error {
		// Fence a replaced World's successor through its own head.
		target := seqno
		if successor {
			head, err := (*val).GetSeqno(ctx)
			if err != nil {
				return err
			}
			target = min(target, head)
		}

		// Fence through the target.
		var err error
		durable, err = (*val).SyncThrough(ctx, target)
		return err
	})
	return durable, err
}

// BuildStorageCursor builds a cursor to the world storage with an empty ref.
// The cursor should be released independently of the WorldState.
// Be sure to call Release on the cursor when done.
func (e *RefCountEngine) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	var bls *bucket_lookup.Cursor
	err := e.access(ctx, func(ctx context.Context, val *Engine) error {
		var err error
		bls, err = (*val).BuildStorageCursor(ctx)
		return err
	})
	if err != nil {
		if bls != nil {
			bls.Release()
		}
		return nil, err
	}
	return bls, nil
}

// StageWorldState opens a stage on the current engine and holds the engine
// until the stage is released.
func (e *RefCountEngine) StageWorldState(ctx context.Context) (WorldStage, error) {
	for tries := 0; ; tries++ {
		// Hold the current engine for the stage lifetime.
		engine, ref, err := e.rc.Wait(ctx)
		if err != nil {
			return nil, err
		}

		// Open the stage and release the engine with it, or open it on the
		// successor of a retired engine.
		stage, err := (*engine).StageWorldState(ctx)
		if err == nil {
			return &heldStage{WorldStage: stage, release: ref.Release}, nil
		}
		ref.Release()
		if !e.retired(err, tries) {
			return nil, err
		}
	}
}

// heldStage releases a held resource after its stage.
type heldStage struct {
	WorldStage
	release func()
}

// Release releases the stage, then the held resource.
func (s *heldStage) Release() {
	s.WorldStage.Release()
	s.release()
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref Bucket ID is empty, uses the same bucket + volume as the world.
// The lookup cursor will be released after cb returns.
func (e *RefCountEngine) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	return e.access(ctx, func(ctx context.Context, val *Engine) error {
		return (*val).AccessWorldState(ctx, ref, cb)
	})
}

// GetSeqno returns the current seqno of the world state.
// This is also the sequence number of the most recent change.
// Initializes at 0 for initial world state.
func (e *RefCountEngine) GetSeqno(ctx context.Context) (uint64, error) {
	var seqno uint64
	err := e.access(ctx, func(ctx context.Context, val *Engine) error {
		var err error
		seqno, err = (*val).GetSeqno(ctx)
		return err
	})
	return seqno, err
}

// WaitSeqno waits for the seqno of the world state to be >= value and returns
// it. If value == 0, this might return immediately unconditionally.
//
// An engine that retires during the wait hands it to its successor. A
// successor below value serves a World that replaced the old one, such as the
// World a checkpoint installed over a diverged replay, so seqnos at and below
// the old head may name other states. The wait then returns the successor's
// seqno, below value, instead of waiting for value on the replaced World, and
// the caller reads the World again. Single-engine head replacements can also
// repeat or move backward, and callers observe those through WatchChanges or
// WatchView.
func (e *RefCountEngine) WaitSeqno(ctx context.Context, value uint64) (uint64, error) {
	var seqno uint64
	err := e.accessSuccessor(ctx, func(ctx context.Context, val *Engine, successor bool) error {
		// Return a replaced World's seqno instead of waiting past it.
		var err error
		if successor {
			if seqno, err = (*val).GetSeqno(ctx); err != nil || seqno < value {
				return err
			}
		}

		// Wait on the engine.
		seqno, err = (*val).WaitSeqno(ctx, value)
		return err
	})
	return seqno, err
}

// WaitObjectRev waits until the object at key reaches rev. Like WaitSeqno, a
// wait an engine's retirement hands to a successor whose object is below rev
// returns that revision: the successor serves a World that replaced the old one.
func (e *RefCountEngine) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	var objRev uint64
	err := e.accessSuccessor(ctx, func(ctx context.Context, val *Engine, successor bool) error {
		// Return a replaced World's object revision instead of waiting past it.
		var err error
		if successor {
			var found bool
			if objRev, found, err = readObjectRev(ctx, *val, key); err != nil || (found && objRev < rev) {
				return err
			}
		}

		// Wait on the engine.
		objRev, err = (*val).WaitObjectRev(ctx, key, rev, ignoreNotFound)
		return err
	})
	return objRev, err
}

// WaitObjectRoot waits until the object differs from seen. A wait an engine's
// retirement hands to a successor whose object already differs returns: the
// successor serves a World that replaced the old one.
func (e *RefCountEngine) WaitObjectRoot(ctx context.Context, seen *ObjectRootRef) error {
	return e.accessSuccessor(ctx, func(ctx context.Context, val *Engine, successor bool) error {
		// Return when a replaced World already changed the object.
		if successor {
			tx, err := (*val).NewTransaction(ctx, false)
			if err != nil {
				return err
			}
			refs, err := GetObjectRootRefsBatch(ctx, tx, []string{seen.ObjectKey})
			tx.Discard()
			if err != nil || !SameObjectRoot(refs[0], seen) {
				return err
			}
		}

		// Wait on the engine.
		return WaitEngineObjectRoot(ctx, *val, seen)
	})
}

// readObjectRev reads the revision of the object at key on engine.
func readObjectRev(ctx context.Context, engine Engine, key string) (uint64, bool, error) {
	tx, err := engine.NewTransaction(ctx, false)
	if err != nil {
		return 0, false, err
	}
	defer tx.Discard()
	return GetObjectRev(ctx, tx, key)
}

// WatchChanges forwards the change feed of the current engine. A restart on a
// newly resolved engine continues after the last reported seqno, as
// WatchIndexedChanges describes.
func (e *RefCountEngine) WatchChanges(
	ctx context.Context,
	afterSeqno uint64,
	touches ChangeFilter,
	cb func(seqno uint64, changes *ChangeSet) error,
) error {
	return e.WatchIndexedChanges(ctx, afterSeqno, NewChangeInterest(touches), cb)
}

// WatchIndexedChanges forwards the indexed change feed of the current engine.
// A restart on a newly resolved engine continues after the last reported
// seqno. A successor below that seqno serves a World that replaced the old one
// (see WaitSeqno): the feed first reports an Unknown change at the successor's
// seqno, so the consumer reads the World again, and continues after it.
func (e *RefCountEngine) WatchIndexedChanges(
	ctx context.Context,
	afterSeqno uint64,
	interest *ChangeInterest,
	cb func(seqno uint64, changes *ChangeSet) error,
) error {
	return e.accessSuccessor(ctx, func(ctx context.Context, val *Engine, successor bool) error {
		// Report a replaced World as an unknown change at its seqno.
		if successor {
			seqno, err := (*val).GetSeqno(ctx)
			if err != nil {
				return err
			}
			if seqno < afterSeqno {
				if err := cb(seqno, NewUnknownChangeSet(UnknownReplacedWorld)); err != nil {
					return err
				}
				afterSeqno = seqno
			}
		}

		// Forward the engine's feed after the last reported seqno.
		return WatchInterestedChanges(ctx, *val, afterSeqno, interest, func(seqno uint64, changes *ChangeSet) error {
			if err := cb(seqno, changes); err != nil {
				return err
			}
			afterSeqno = seqno
			return nil
		})
	})
}

// _ is a type assertion
var (
	_ Engine               = (*RefCountEngine)(nil)
	_ IndexedChangeWatcher = (*RefCountEngine)(nil)
	_ RehearsalEngine      = (*RefCountEngine)(nil)
	_ SettleWaiter         = (*RefCountEngine)(nil)
)
