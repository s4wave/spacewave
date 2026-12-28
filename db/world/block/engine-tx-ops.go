package world_block

import (
	"context"
	stderrors "errors"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/kvtx"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// maxEngineTxTries bounds retries after a transaction is discarded.
const maxEngineTxTries = 10

// BuildStorageCursor builds a cursor to the world storage with an empty ref.
// The cursor should be released independently of the WorldState.
// Be sure to call Release on the cursor when done.
// A write transaction's cursor writes through the transaction's store.
func (e *EngineTx) BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error) {
	if e.writeTx != nil {
		return e.writeTx.BuildStorageCursor(ctx)
	}
	return e.engine.BuildStorageCursor(ctx)
}

// StageWorldState returns a stage over the write transaction's storage.
func (e *EngineTx) StageWorldState(ctx context.Context) (world.WorldStage, error) {
	if e.writeTx == nil {
		return nil, tx.ErrNotWrite
	}
	return e.writeTx.StageWorldState(ctx)
}

// AccessWorldState builds a bucket lookup cursor with an optional ref.
// If the ref is empty, AccessWorldState returns an empty cursor in the
// same bucket + volume as the world.
// The lookup cursor will be released after cb returns.
func (e *EngineTx) AccessWorldState(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error {
	// Pause the writer lease while the caller's callback uses the write state.
	if e.writeTx != nil {
		resume, err := e.pauseLease()
		if err != nil {
			return err
		}
		defer resume()
		return e.writeTx.AccessWorldState(ctx, ref, cb)
	}

	// A read snapshot reads from the head it holds, without the Engine lock
	// every reader would otherwise queue on for each object. The read holds
	// the head so a concurrent detach cannot release it mid-clone.
	if held := e.readHead.Load(); held != nil && !e.rel.Load() && held.tryHold() {
		defer held.release()
		root := held.cloneRoot()
		defer root.Release()
		return e.engine.accessFrom(ctx, root, ref, func(cursor *bucket_lookup.Cursor) error {
			setReadOnlyCursor(ctx, cursor)
			return cb(cursor)
		})
	}
	return e.engine.AccessWorldState(ctx, ref, cb)
}

// ApplyWorldOp applies a batch operation at the world level.
// The handling of the operation is operation-type specific.
// Returns the seqno following the operation execution.
// If nil is returned for the error, the operation succeeded.
func (e *EngineTx) ApplyWorldOp(
	ctx context.Context,
	op world.Operation,
	opSender peer.ID,
) (seqno uint64, sysErr bool, err error) {
	err = e.performOp(ctx, func(tx *Tx) error {
		seqno, sysErr, err = tx.ApplyWorldOp(ctx, op, opSender)
		return err
	})
	return seqno, sysErr, err
}

// CreateObject creates an object with a key and initial root ref.
// Returns ErrObjectExists if the object already exists.
func (e *EngineTx) CreateObject(ctx context.Context, key string, rootRef *bucket.ObjectRef) (world.ObjectState, error) {
	obj, err := performOpValue(ctx, e, func(tx *Tx) (world.ObjectState, error) {
		return tx.CreateObject(ctx, key, rootRef)
	})
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, err
	}
	return newEngineTxObjectState(e, key, obj), nil
}

// GetObject looks up an object by key.
// Returns nil, false if not found.
func (e *EngineTx) GetObject(ctx context.Context, key string) (obj world.ObjectState, found bool, err error) {
	// Look up the object in the transaction.
	err = e.performOp(ctx, func(tx *Tx) error {
		obj, found, err = tx.GetObject(ctx, key)
		return err
	})
	if err != nil || !found {
		return nil, found, err
	}

	// Keep the handle only for a write transaction: a read snapshot's Tx can
	// be replaced, so its object handles load the object for each call.
	if e.writeTx == nil {
		world.ReleaseObjectState(obj)
		obj = nil
	}
	return newEngineTxObjectState(e, key, obj), true, nil
}

// IterateObjects returns an iterator with the given object key prefix.
// The prefix is NOT clipped from the output keys.
// Keys are returned in sorted order.
// Must call Next() or Seek() before valid.
// Call Close when done with the iterator.
// Any init errors will be available via the iterator's Err() method.
func (e *EngineTx) IterateObjects(ctx context.Context, prefix string, reversed bool) world.ObjectIterator {
	// Each step opens its own state iterator in the Tx of its performOp
	// attempt, so a retry never reuses one the previous attempt closed.
	run := func(fn func(world.ObjectIterator) error) error {
		return e.performOp(ctx, func(tx *Tx) error {
			return tx.visitObjects(ctx, prefix, reversed, fn)
		})
	}
	return &lockedObjectIterator{run: run, reopens: true}
}

// DeleteObject deletes an object and associated graph quads by ID.
// Calls DeleteGraphObject internally.
// Returns false, nil if not found.
func (e *EngineTx) DeleteObject(ctx context.Context, key string) (bool, error) {
	return performOpValue(ctx, e, func(tx *Tx) (bool, error) {
		return tx.DeleteObject(ctx, key)
	})
}

// DeleteObjects deletes a batch of objects and their graph quads in one
// sorted pass.
func (e *EngineTx) DeleteObjects(ctx context.Context, keys []string) ([]bool, error) {
	return performOpValue(ctx, e, func(tx *Tx) ([]bool, error) {
		return tx.DeleteObjects(ctx, keys)
	})
}

// PurgeObject removes the object entry and its graph quads without reading
// the object's record. Returns false, nil if not found.
func (e *EngineTx) PurgeObject(ctx context.Context, key string) (bool, error) {
	return performOpValue(ctx, e, func(tx *Tx) (bool, error) {
		return tx.PurgeObject(ctx, key)
	})
}

// RenameObject renames an object key and updates associated graph quads.
func (e *EngineTx) RenameObject(ctx context.Context, oldKey, newKey string, descendants bool) (world.ObjectState, error) {
	obj, err := performOpValue(ctx, e, func(tx *Tx) (world.ObjectState, error) {
		return tx.RenameObject(ctx, oldKey, newKey, descendants)
	})
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, err
	}
	return newEngineTxObjectState(e, newKey, obj), nil
}

// AccessCayleyGraph calls a callback with a temporary Cayley graph handle.
// All accesses of the handle should complete before returning cb.
// Try to make access (queries) as short as possible.
// Write operations will fail if the store is read-only.
func (e *EngineTx) AccessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h world.CayleyHandle) error) error {
	return e.performOp(ctx, func(tx *Tx) error {
		return tx.AccessCayleyGraph(ctx, write, cb)
	})
}

// LookupGraphQuads searches for graph quads in the store.
func (e *EngineTx) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	return performOpValue(ctx, e, func(tx *Tx) ([]world.GraphQuad, error) {
		return tx.LookupGraphQuads(ctx, filter, limit)
	})
}

// IterateGraphQuads streams graph quads from one transaction operation. A read
// snapshot that is replaced after cb ran replays the iteration on the same
// root, whose quad order is fixed, so the replay skips the quads already
// delivered. The iteration ends as the engine begins to close.
func (e *EngineTx) IterateGraphQuads(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) error {
	// Count the quads cb has seen across attempts of the operation.
	var delivered, seen uint64
	return e.performScan(ctx, func(ctx context.Context, tx *Tx) error {
		// Skip the quads an earlier attempt delivered, then stream the rest.
		seen = 0
		return tx.IterateGraphQuads(ctx, filter, func(q world.GraphQuad) error {
			// Stop before delivering another quad once the scan or engine ends.
			if err := ctx.Err(); err != nil {
				return err
			}
			if e.engine.closing.Err() != nil {
				return context.Canceled
			}

			// Skip quads already delivered on a previous attempt, then forward q.
			seen++
			if seen <= delivered {
				return nil
			}
			delivered++
			return cb(q)
		})
	})
}

// LookupGraphQuadsBatch searches for graph quads for each filter in one transaction operation.
func (e *EngineTx) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	return performOpValue(ctx, e, func(tx *Tx) ([][]world.GraphQuad, error) {
		return tx.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
	})
}

// ListGraphEdgeBuckets lists edge buckets in one transaction operation.
func (e *EngineTx) ListGraphEdgeBuckets(ctx context.Context, query *world.GraphEdgeBucketQuery) ([]*world.GraphEdgeBucket, error) {
	return performOpValue(ctx, e, func(tx *Tx) ([]*world.GraphEdgeBucket, error) {
		return tx.ListGraphEdgeBuckets(ctx, query)
	})
}

// QueryGraphPath executes a bounded graph traversal.
func (e *EngineTx) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	return performOpValue(ctx, e, func(tx *Tx) (*world.GraphPathQueryResult, error) {
		return tx.QueryGraphPath(ctx, query)
	})
}

// ListObjectsWithType reads one typed subject page through the transaction.
func (e *EngineTx) ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) (keys []string, more bool, err error) {
	err = e.performOp(ctx, func(tx *Tx) error {
		keys, more, err = tx.ListObjectsWithType(ctx, typeID, startAfter, limit)
		return err
	})
	return keys, more, err
}

// ReadObjectTypes maps every live object of any type in typeIDs to its type ID
// through the transaction. The read ends as the engine begins to close.
func (e *EngineTx) ReadObjectTypes(
	ctx context.Context,
	typeIDs []string,
	onProgress func(ObjectTypeProgress),
) (objects map[string]string, failed []string, err error) {
	err = e.performScan(ctx, func(ctx context.Context, tx *Tx) error {
		objects, failed, err = tx.ReadObjectTypes(ctx, typeIDs, onProgress)
		return err
	})
	return objects, failed, err
}

// ListTypeCounts reads the type counts through the transaction.
func (e *EngineTx) ListTypeCounts(ctx context.Context) (counts []*world.TypeCount, err error) {
	err = e.performOp(ctx, func(tx *Tx) error {
		counts, err = tx.ListTypeCounts(ctx)
		return err
	})
	return counts, err
}

// SetGraphQuad sets a quad in the graph store.
// Subject: must be an existing object IRI: <object-key>
// Predicate: a predicate string, e.x. IRI: <ref>
// Object: an object IRI: <object-key>, whose object may be written later
// If already exists, returns nil.
func (e *EngineTx) SetGraphQuad(ctx context.Context, q world.GraphQuad) error {
	return e.performOp(ctx, func(tx *Tx) error {
		return tx.SetGraphQuad(ctx, q)
	})
}

// DeleteGraphQuad deletes a quad from the graph store.
// Note: if quad did not exist, returns nil.
func (e *EngineTx) DeleteGraphQuad(ctx context.Context, q world.GraphQuad) error {
	return e.performOp(ctx, func(tx *Tx) error {
		return tx.DeleteGraphQuad(ctx, q)
	})
}

// DeleteGraphObject deletes all quads with Subject or Object set to value.
// May also remove objects with <predicate> or <value> set to the value.
func (e *EngineTx) DeleteGraphObject(ctx context.Context, value string) error {
	return e.performOp(ctx, func(tx *Tx) error {
		return tx.DeleteGraphObject(ctx, value)
	})
}

// HasObject reports whether an object exists at key. It routes through the
// transaction like GetObject, so a write transaction can answer from its
// transaction-local object memo.
func (e *EngineTx) HasObject(ctx context.Context, key string) (bool, error) {
	return performOpValue(ctx, e, func(tx *Tx) (bool, error) {
		return tx.HasObject(ctx, key)
	})
}

// performScan runs cb through performOp under a context that also ends when the
// engine begins to close. Close waits for each operation in progress, and a
// scan can read as much as the World holds, so a background scan under a
// context nobody cancels would hold Close up. An operation bounded by what it
// looks up runs through performOp under its caller's context alone, which costs
// no registration with the engine.
func (e *EngineTx) performScan(ctx context.Context, cb func(ctx context.Context, tx *Tx) error) error {
	// Stop before starting if the engine is already closing.
	if ctx.Err() == nil && e.engine.closing.Err() != nil {
		return e.endedErr()
	}

	// Follow the engine's close beside the caller's context. A non-cancelable
	// caller context reads the closing channel directly without an AfterFunc
	// goroutine.
	var scanCtx context.Context
	if ctx.Done() == nil {
		scanCtx = closeScanContext{Context: ctx, closing: e.engine.closing}
	} else {
		var cancel context.CancelFunc
		scanCtx, cancel = context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(e.engine.closing, cancel)()
	}

	// Report a scan the close ended as any operation on an ended transaction.
	err := e.performOp(scanCtx, func(tx *Tx) error { return cb(scanCtx, tx) })
	if errors.Is(err, context.Canceled) && ctx.Err() == nil && e.engine.closing.Err() != nil {
		return e.endedErr()
	}
	return err
}

// performOp preserves the read revision across storage retries and invalidates
// coordinated writes whose backing snapshot is stale.
func (e *EngineTx) performOp(ctx context.Context, cb func(tx *Tx) error) error {
	// Run a write transaction's operation once, on the transaction it holds.
	if e.writeTx != nil {
		// Pause the writer lease while the server runs this operation so the
		// lease measures only the client's idle time between round trips.
		resume, err := e.pauseLease()
		if err != nil {
			return err
		}
		defer resume()

		// Run the operation and map storage invalidation or lease expiry to
		// supersession.
		err = cb(e.writeTx)
		if isCoordinatedWriteSnapshotError(err) && e.engine.authority != nil {
			// Another writer remapped the storage under the base: rebase.
			e.Discard()
			return stderrors.Join(errors.Wrap(world.ErrSuperseded, "coordinated write snapshot"), err)
		}
		if errors.Is(err, tx.ErrDiscarded) {
			// Report why the write ended under the operation: its lease or the
			// engine's retirement, which the caller runs again, or a discard.
			return e.endedErr()
		}
		return err
	}

	// End a reader whose caller has left. A read that the caches answer waits
	// for nothing that would, so a loop over objects would run to its end.
	if err := ctx.Err(); err != nil {
		return err
	}

	// Reopening storage preserves the reader's immutable World root. A concurrent
	// refresh can retire the captured transaction, so retry against its replacement.
	var err error
	for tries := 0; tries <= maxEngineTxTries; tries++ {
		reader := e.readTx.Load()
		if e.rel.Load() || reader == nil {
			return e.endedErr()
		}
		err = cb(reader)
		if errors.Is(err, tx.ErrDiscarded) {
			continue
		}
		if !isCoordinatedWriteSnapshotError(err) {
			return err
		}
		if refreshErr := e.refreshReadSnapshot(ctx, reader); refreshErr != nil {
			return refreshErr
		}
	}
	return err
}

// refreshReadSnapshot reopens storage for the same revision after invalidation.
func (e *EngineTx) refreshReadSnapshot(ctx context.Context, previous *Tx) error {
	// Reopen storage at the transaction's captured read root.
	locked := e.engine.bcast.Lock()
	if e.engine.closed || e.rel.Load() {
		locked.Unlock()
		return e.endedErr()
	}
	if e.readTx.Load() != previous {
		locked.Unlock()
		return nil
	}
	root, err := e.engine.baseRoot.FollowRef(ctx, e.readRoot)
	if err != nil {
		locked.Unlock()
		return err
	}
	state, err := e.engine.buildWorldStateForRoot(ctx, true, root, nil, worldStateHolds{})
	root.Release()
	if err != nil {
		locked.Unlock()
		return err
	}

	// Swap the reader under snapBcast, the lock a concurrent Discard uses to
	// detach the reader, unless that Discard already ran.
	snap := e.engine.snapBcast.Lock()
	if _, ok := e.engine.snapshotTxs[e]; !ok || e.readTx.Load() != previous {
		snap.Unlock()
		locked.Unlock()
		state.Discard()
		return nil
	}

	// Retire the replaced reader and the head it held outside the Engine
	// lock. The held head belongs to the storage it closes, so later object
	// reads go through the Engine.
	retirement := e.engine.beginRetirementLocked(engineRetirement{readTx: previous, readHead: e.readHead.Swap(nil)})
	e.readTx.Store(NewTx(state))
	snap.Unlock()
	locked.Unlock()
	e.engine.drainRetirement(ctx, retirement)
	return nil
}

// performOpValue runs fn through performOp and returns the value of its last
// attempt.
func performOpValue[T any](ctx context.Context, e *EngineTx, fn func(tx *Tx) (T, error)) (T, error) {
	var v T
	err := e.performOp(ctx, func(tx *Tx) error {
		var err error
		v, err = fn(tx)
		return err
	})
	return v, err
}

// isCoordinatedWriteSnapshotError reports whether err says the storage
// snapshot under the transaction was invalidated by another writer.
func isCoordinatedWriteSnapshotError(err error) bool {
	return err != nil && errors.Is(err, kvtx.ErrInvalidSnapshot)
}
