package world

import (
	"context"
	"strings"

	"github.com/aperturerobotics/cayley/graph"
	"github.com/aperturerobotics/cayley/quad"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/net/peer"
)

// AccessWorldStateFunc is a function to access world state.
// Ref can be nil to indicate accessing context-specific default.
type AccessWorldStateFunc = func(
	ctx context.Context,
	ref *bucket.ObjectRef,
	cb func(*bucket_lookup.Cursor) error,
) error

// WorldStorage allows accessing the world storage via bucket lookup.
type WorldStorage interface {
	// BuildStorageCursor builds a cursor to the world storage with an empty ref.
	// The cursor should be released independently of the WorldState.
	// Be sure to call Release on the cursor when done.
	BuildStorageCursor(ctx context.Context) (*bucket_lookup.Cursor, error)

	// AccessWorldState builds a bucket lookup cursor with an optional ref.
	// If the ref is empty, returns a cursor pointing to the root world state.
	// The lookup cursor will be released after cb returns.
	//
	// It may run cb again, even after cb returned nil, when the engine behind
	// the storage is replaced during the call. cb must be safe to replay: it
	// must create or reset its per-attempt state.
	AccessWorldState(
		ctx context.Context,
		ref *bucket.ObjectRef,
		cb func(*bucket_lookup.Cursor) error,
	) error
}

// WorldWaitSeqno allows readers to wait for a minimum state sequence number.
type WorldWaitSeqno interface {
	// GetSeqno returns the current seqno of the world state.
	// This is also the sequence number of the most recent change.
	// Initializes at 0 for initial world state.
	GetSeqno(ctx context.Context) (uint64, error)

	// WaitSeqno waits for the seqno of the world state to be >= value.
	// Returns the seqno when the condition is reached.
	// If value == 0, this might return immediately unconditionally.
	WaitSeqno(ctx context.Context, value uint64) (uint64, error)
}

// WorldState is the state read/write operations interface.
type WorldState interface {
	// GetReadOnly returns if the state is read-only.
	GetReadOnly() bool

	// Sync fences the block writes made through this state durable.
	// Returns true if a durability fence was applied, false if the
	// underlying store is always-durable. Advancing the durable head is the
	// Engine's responsibility (see Engine.Sync). A bare WorldState only
	// fences blocks.
	Sync(ctx context.Context) (bool, error)

	// ListObjectsWithType returns distinct typed keys in graph-index order,
	// strictly after startAfter. Limit must be non-zero. more marks another
	// page.
	// The World must remain unchanged for exactly-once traversal across
	// pages.
	ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) ([]string, bool, error)

	// ListTypeCounts returns the number of objects of each type that has any,
	// sorted by type ID. It reads the World root alone, so its cost grows with
	// the number of types and never with the number of objects. A write
	// transaction's counts include its own uncommitted writes.
	ListTypeCounts(ctx context.Context) ([]*TypeCount, error)

	// WorldStorage accesses the world storage.
	WorldStorage

	// StageWorldState opens a staging scope for writes outside a transaction.
	// Build through the stage, adopt the result through this state, then
	// release the stage after the adopting call returns. An engine-level state
	// opens an engine stage. A write transaction adopts the build only when it
	// commits, after the adopting call returns, so its stage writes through the
	// transaction's own storage and Release does nothing. A read-only state
	// returns tx.ErrNotWrite.
	StageWorldState(ctx context.Context) (WorldStage, error)

	// WorldStateObject contains the object APIs.
	WorldStateObject
	// WorldStateGraph contains the graph APIs.
	WorldStateGraph
	// WorldStateOp contains the operation APIs.
	WorldStateOp

	// WorldWaitSeqno waits for the world state to change.
	WorldWaitSeqno
}

// ForkableWorldState adds a Fork function to the WorldState, which returns an
// independent WorldState with a new underlying tx.
type ForkableWorldState interface {
	WorldState

	// Fork forks the current state into a new state.
	Fork(ctx context.Context) (WorldState, error)
}

// WorldStateOp contains the operation APIs on WorldState.
type WorldStateOp interface {
	// ApplyWorldOp applies a batch operation at the world level.
	// The handling of the operation is operation-type specific.
	// Returns the seqno following the operation execution.
	// If nil is returned for the error, implies success.
	// If sysErr is set, the error is treated as a transient system error.
	// Must support recursive calls to ApplyWorldOp / ApplyObjectOp.
	// Returns seqno, sysErr, err.
	ApplyWorldOp(
		ctx context.Context,
		op Operation,
		opSender peer.ID,
	) (seqno uint64, sysErr bool, err error)
}

// WorldStateObject contains the object APIs on WorldState.
type WorldStateObject interface {
	// GetObject looks up an object by key.
	// Returns nil, false if not found.
	GetObject(ctx context.Context, key string) (ObjectState, bool, error)

	// IterateObjects returns an iterator with the given object key prefix.
	// The prefix is NOT clipped from the output keys.
	// Keys are returned in sorted order.
	// Must call Next() or Seek() before valid.
	// Call Close when done with the iterator.
	// Any init errors will be available via the iterator's Err() method.
	IterateObjects(ctx context.Context, prefix string, reversed bool) ObjectIterator

	// CreateObject creates a object with a key and initial root ref.
	// Returns ErrObjectExists if the object already exists.
	// Appends a OBJECT_SET change to the changelog.
	CreateObject(ctx context.Context, key string, rootRef *bucket.ObjectRef) (ObjectState, error)

	// RenameObject renames an object key and updates associated graph quads.
	// If descendants is true, all objects under oldKey + "/" are renamed
	// to the matching newKey + "/" prefix in the same operation.
	// Returns ErrObjectNotFound if the old object key does not exist.
	// Returns ErrObjectExists if the new object key already exists.
	RenameObject(ctx context.Context, oldKey, newKey string, descendants bool) (ObjectState, error)

	// DeleteObject deletes an object and associated graph quads by ID.
	// Calls DeleteGraphObject internally.
	// Returns false, nil if not found.
	DeleteObject(ctx context.Context, key string) (bool, error)

	// DeleteObjects deletes a batch of objects and their graph quads with the
	// result of calling DeleteObject on each distinct key in ascending key
	// order (see SortDeleteObjectKeys), so a replica that replays one delete
	// per removed key reaches the same World. Deleted holds one flag per
	// input key: true where the key named an object and is the first
	// occurrence of that key in keys.
	DeleteObjects(ctx context.Context, keys []string) (deleted []bool, err error)

	// HasObject reports whether an object exists at key. Implementations
	// may answer from transaction-local knowledge without a storage read.
	// On a miss they fall back to the underlying object lookup.
	HasObject(ctx context.Context, key string) (bool, error)

	// GetObjectBodiesBatchPage reads one page of root bodies for a prefix
	// of keys, in key order, with the World seqno the page was read at. A
	// page holds entries until the next would pass byteBudget encoded bytes
	// and always holds at least one. An entry that alone exceeds the budget
	// is withheld (see ObjectBody.WithheldSize). Consumed is the number of
	// keys the page answers, or zero when it answers all. A store without a
	// batch read implements it with LookupObjectBodiesPage.
	GetObjectBodiesBatchPage(ctx context.Context, keys []string, byteBudget int) (bodies []*ObjectBody, consumed uint32, seqno uint64, err error)
}

// ObjectIterator iterates over objects in a WorldState.
// Always call Close when done with the iterator.
// ObjectIterator functions are NOT thread safe, use it from one goroutine at a time.
type ObjectIterator interface {
	// Err returns any error that has closed the iterator.
	// May return context.Canceled if closed.
	Err() error

	// Valid returns if the iterator points to a valid entry.
	//
	// If err is set, returns false.
	Valid() bool

	// Key returns the current entry key, or nil if not valid.
	Key() string

	// Next advances to the next entry and returns Valid.
	Next() bool

	// Seek moves the iterator to the first key >= the provided key (or <= in reverse mode).
	// Pass an empty string to seek to the beginning (or end if reversed).
	// Seek has two failure modes:
	//  - return an error without modifying the iterator.
	//  - set the iterator Err to the error and return nil.
	Seek(k string) error

	// Close releases the iterator.
	Close()
}

// WorldStateGraph contains the graph APIs on WorldState.
type WorldStateGraph interface {
	// AccessCayleyGraph calls a callback with a temporary Cayley graph handle.
	// All accesses of the handle should complete before returning cb.
	// Try to make access (queries) as short as possible.
	// Write operations will fail if the store is read-only.
	// Remote WorldState implementations may reject this local-only Cayley
	// handle access. Use QueryGraphPath or exact graph lookup for remote
	// traversal.
	AccessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h CayleyHandle) error) error

	// LookupGraphQuads searches for graph quads in the store.
	// If the filter fields are empty, matches any for that field.
	// If not found, returns nil, nil
	// If limit is set, stops after finding that number of matching quads.
	LookupGraphQuads(ctx context.Context, filter GraphQuad, limit uint32) ([]GraphQuad, error)

	// IterateGraphQuads calls cb with each graph quad matching filter, one at
	// a time, without collecting them. Empty filter fields match any value
	// for that field, and a nil filter matches every quad. It matches the
	// quads LookupGraphQuads returns with limit 0, and calls cb in the order
	// LookupGraphQuads lists them.
	//
	// Iteration stops at the first error cb returns, and IterateGraphQuads
	// returns that error unchanged, so a callback stops early by returning an
	// error of its own and the caller tells it apart with errors.Is. A
	// canceled ctx ends the iteration with the context's error. cb must not
	// retain the quad past its return, and must not call back into the same
	// WorldState or Tx: the read can hold a transaction lock until
	// IterateGraphQuads returns. A callback that fails or stops leaves no
	// state behind. Finding no matching quad returns nil without calling cb.
	//
	// A WorldState that retries a read on a replacement snapshot after cb ran
	// returns an error rather than report a quad twice. A WorldState backed by
	// a remote service without a streaming RPC collects the result first and
	// then calls cb for each quad.
	IterateGraphQuads(ctx context.Context, filter GraphQuad, cb func(GraphQuad) error) error

	// LookupGraphQuadsBatch searches for graph quads for each filter in one
	// World graph read operation. Each result set preserves the corresponding
	// filter index and applies the limit independently.
	LookupGraphQuadsBatch(ctx context.Context, filters []GraphQuad, limitPerFilter uint32) ([][]GraphQuad, error)

	// ListGraphEdgeBuckets lists grouped inbound and outbound graph edges for
	// object keys, one page per origin direction. A store that cannot page
	// natively uses CollectGraphEdgeBuckets. Each store keeps its own endpoint
	// order, creation order in a node graph and quad text order otherwise, so
	// an After cursor is valid only on the store that issued it.
	ListGraphEdgeBuckets(ctx context.Context, query *GraphEdgeBucketQuery) ([]*GraphEdgeBucket, error)

	// QueryGraphPath executes a bounded graph traversal without exposing a Cayley handle.
	QueryGraphPath(ctx context.Context, query *GraphPathQuery) (*GraphPathQueryResult, error)

	// SetGraphQuad sets a quad in the graph store.
	// Subject: must be an existing object IRI: <object-key>
	// Predicate: a predicate string, e.x. IRI: <ref>
	// Object: an object IRI: <object-key>, whose object may be written
	// later
	// If already exists, returns nil.
	// The subject holds the relationship, so it must exist. The target may
	// be created later in the transaction or after it, so a record can
	// reference an object not yet written. DeleteObject removes the key's
	// quads in both directions, including those written before its object
	// existed.
	SetGraphQuad(ctx context.Context, q GraphQuad) error

	// DeleteGraphQuad deletes a quad from the graph store.
	// Note: if quad did not exist, returns nil.
	DeleteGraphQuad(ctx context.Context, q GraphQuad) error

	// DeleteGraphObject deletes all quads with Subject or Object set to value.
	// Note: value should be the object key, NOT the object key <iri> format.
	DeleteGraphObject(ctx context.Context, value string) error
}

// CayleyHandle is a cayley graph handle.
// Note: QuadWriter is not included, writes must be done with WorldStateGraph.
type CayleyHandle interface {
	graph.QuadStore
	// graph.QuadWriter
}

// KeyToGraphValue is the string representation of the key for a graph IRI.
func KeyToGraphValue(key string) quad.Value {
	if key == "" {
		return nil
	}
	return quad.IRI(key)
}

// GraphValueToString calls String() on the GraphValue if it's not nil.
func GraphValueToString(gv quad.Value) string {
	if gv == nil {
		return ""
	}
	return gv.String()
}

// QuadValueToKey converts a graph value to an object key.
// Use with GraphQuadStringToCayleyValue.
func QuadValueToKey(gv quad.Value) (string, error) {
	if gv == nil {
		return "", nil
	}
	iri, ok := gv.(quad.IRI)
	if ok {
		return string(iri), nil
	}
	return GraphValueToKey(gv.String())
}

// GraphValueToKey converts a graph value string to an object key.
// Use with GraphQuadStringToCayleyValue.
func GraphValueToKey(gv string) (string, error) {
	iri, err := GraphEnsureIsIRI(gv)
	if err != nil {
		return "", err
	}
	return string(iri), nil
}

// LookupGraphObjectKey returns the object key targeted by the first graph quad
// matching (subject, pred, *). It reports false when no such edge is set.
func LookupGraphObjectKey(ctx context.Context, ws WorldStateGraph, subject, pred string) (string, bool, error) {
	// Look up the first edge from the subject with the predicate.
	gqs, err := ws.LookupGraphQuads(ctx, NewGraphQuadWithKeys(subject, pred, "", ""), 1)
	if err != nil {
		return "", false, errors.Wrapf(err, "look up graph edge %s on %s", pred, subject)
	}
	if len(gqs) == 0 {
		return "", false, nil
	}

	// Decode the edge target as an object key.
	targetKey, err := GraphValueToKey(gqs[0].GetObj())
	if err != nil {
		return "", false, errors.Wrapf(err, "parse graph edge %s target on %s", pred, subject)
	}
	return targetKey, true, nil
}

// GraphEnsureIsIRI confirms that a string is an IRI.
func GraphEnsureIsIRI(val string) (quad.IRI, error) {
	if !strings.HasPrefix(val, "<") || !strings.HasSuffix(val, ">") {
		return quad.IRI(""), ErrNotIRI
	}
	return quad.IRI(val[1 : len(val)-1]), nil
}

// MustGetObject looks up an object in a world state or returns ErrObjectNotFound.
func MustGetObject(ctx context.Context, w WorldStateObject, key string) (ObjectState, error) {
	obj, found, err := w.GetObject(ctx, key)
	if err == nil && !found {
		err = ErrObjectNotFound
	}
	if err != nil {
		ReleaseObjectState(obj)
		return nil, err
	}
	return obj, nil
}

// AccessObjectCb is a callback to access a block cursor.
type AccessObjectCb func(bcs *block.Cursor) error

// AccessObject is a utility for AccessWorldState to access or create an ObjectRef.
// Ref can be nil to indicate creating a new object.
// The block transaction is written upon completion and updated ObjectRef returned.
//
// Returns the updated object ref and any error.
func AccessObject(
	ctx context.Context,
	access AccessWorldStateFunc,
	ref *bucket.ObjectRef,
	cb AccessObjectCb,
) (*bucket.ObjectRef, error) {
	// Trace object access and retain its resulting root reference.
	ctx, task := trace.NewTask(ctx, "hydra/world/access-object")
	defer task.End()
	var outRef *bucket.ObjectRef

	// Build the block transaction for the accessed object.
	err := access(ctx, ref, func(bls *bucket_lookup.Cursor) error {
		// Trace construction of the accessed object block transaction.
		_, subtask := trace.NewTask(ctx, "hydra/world/access-object/build-transaction")
		btx, bcs := bls.BuildTransaction(nil)
		subtask.End()

		// Initialize an empty object root before invoking the caller operation.
		if ref.GetRootRef().GetEmpty() {
			_, subtask = trace.NewTask(ctx, "hydra/world/access-object/init-empty-root")

			// bcs.SetBlock(nil, false)
			bcs.SetRefAtCursor(nil, true)
			subtask.End()
		}

		// Apply the caller operation to the object cursor.
		_, subtask = trace.NewTask(ctx, "hydra/world/access-object/callback")
		berr := cb(bcs)
		subtask.End()
		if berr != nil {
			return berr
		}

		// Capture the updated object reference before writing the transaction.
		_, subtask = trace.NewTask(ctx, "hydra/world/access-object/clone-out-ref")
		outRef = bls.GetRefWithOpArgs()
		subtask.End()

		// Persist the block transaction and return its result.
		_, subtask = trace.NewTask(ctx, "hydra/world/access-object/write-transaction")
		outRef.RootRef, _, berr = btx.Write(ctx, true)
		subtask.End()
		return berr
	})
	return outRef, err
}

// CreateWorldObject is a utility for WorldState to create a Object.
//
// Returns the updated object ref and any error.
func CreateWorldObject(
	ctx context.Context,
	ws WorldState,
	objKey string,
	cb AccessObjectCb,
) (ObjectState, *bucket.ObjectRef, error) {
	// Confirm that the object key is not already present.
	obj, exists, err := ws.GetObject(ctx, objKey)
	ReleaseObjectState(obj)
	if err == nil && exists {
		err = ErrObjectExists
	}
	if err != nil {
		return nil, nil, err
	}

	// Build the new object's root block through a stage held until the
	// object references it.
	stage, err := ws.StageWorldState(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer stage.Release()
	objRef, err := AccessObject(ctx, stage.AccessWorldState, nil, cb)
	if err != nil {
		return nil, nil, err
	}

	// Register the new object in world state.
	objs, err := ws.CreateObject(ctx, objKey, objRef)
	return objs, objRef, err
}

// AccessWorldObject tries to look up an object in the world state.
// If the object did not exist, bcs will be empty. With updateWorld the object
// will be created, otherwise the build is discarded.
// If updateWorld=true, and the result is different, will SetRootRef with
// change.
// Note: if updateWorld=true but ws is read-only, sets updateWorld=false.
// Returns the modified object ref, if it was dirty, and any error.
func AccessWorldObject(
	ctx context.Context,
	ws WorldState,
	objKey string,
	updateWorld bool,
	cb AccessObjectCb,
) (*bucket.ObjectRef, bool, error) {
	// Read-only world states cannot publish object updates.
	if ws.GetReadOnly() {
		updateWorld = false
	}

	// Look up the object and release its handle when this access returns.
	obj, existed, err := ws.GetObject(ctx, objKey)
	defer ReleaseObjectState(obj)
	if err != nil {
		return nil, false, err
	}

	// Build a new object's root block through storage held until the object
	// references it. Without updateWorld the build is discarded on return.
	if !existed {
		stage, err := OpenWorldStorage(ctx, ws)
		if err != nil {
			return nil, false, err
		}
		defer stage.Release()
		initRef, err := AccessObject(ctx, stage.AccessWorldState, nil, cb)
		if err != nil || !updateWorld {
			return initRef, true, err
		}
		created, err := ws.CreateObject(ctx, objKey, initRef)
		ReleaseObjectState(created)
		return initRef, true, err
	}

	// Update the existing object's root and publish it when dirty.
	return AccessObjectState(ctx, obj, updateWorld, cb)
}

// AccessObjectState applies cb to the object's current root and, when
// updateWorld is set and the root changed, publishes the result with
// SetRootRef. An object from an engine WorldState publishes only onto the root
// cb read: when another writer changed the object first, cb runs again against
// the new root, so cb must derive every effect from the cursor it is given.
// Returns the updated object ref, whether it changed, and any error.
func AccessObjectState(
	ctx context.Context,
	obj ObjectState,
	updateWorld bool,
	cb AccessObjectCb,
) (*bucket.ObjectRef, bool, error) {
	return accessObjectStateThrough(ctx, obj, updateWorld, nil, cb)
}

// AccessObjectStateThrough is AccessObjectState with updateWorld set, where an
// engine object builds each attempt off the writer through build instead of a
// stage of its own. The caller holds build's writes until the call returns, so
// blocks it wrote before the call, and every attempt's build, stay held across
// the attempts. Puts through one volume stage that reference blocks it holds
// release those roots. Other objects build as AccessObjectState does.
func AccessObjectStateThrough(
	ctx context.Context,
	obj ObjectState,
	build AccessWorldStateFunc,
	cb AccessObjectCb,
) (*bucket.ObjectRef, bool, error) {
	return accessObjectStateThrough(ctx, obj, true, build, cb)
}

// accessObjectStateThrough implements AccessObjectState, building an engine
// object's staged attempts through build when it is set.
func accessObjectStateThrough(
	ctx context.Context,
	obj ObjectState,
	updateWorld bool,
	build AccessWorldStateFunc,
	cb AccessObjectCb,
) (*bucket.ObjectRef, bool, error) {
	// Trace access to the object root through callback completion.
	ctx, task := trace.NewTask(ctx, "hydra/world/access-object-state")
	defer task.End()

	// Reject an absent object before opening its root reference.
	if obj == nil {
		return nil, false, ErrObjectNotFound
	}

	// Engine objects read and publish in separate transactions, so they
	// guard publication against concurrent writers themselves.
	if engineObj, ok := obj.(*engineWorldStateObject); ok {
		return engineObj.accessObjectState(ctx, updateWorld, build, cb)
	}

	// Read the current object root before applying the callback.
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world/access-object-state/get-root-ref")
	initRef, _, err := obj.GetRootRef(taskCtx)
	subtask.End()
	if err != nil {
		return nil, false, err
	}

	// Apply the callback against the current object root.
	outRef, dirty, err := accessObjectRoot(ctx, obj.AccessWorldState, initRef, cb)
	if err != nil {
		return nil, false, err
	}

	// Publish a changed root when the caller requested world updates.
	if updateWorld && dirty {
		taskCtx, subtask = trace.NewTask(ctx, "hydra/world/access-object-state/set-root-ref")
		_, err = obj.SetRootRef(taskCtx, outRef, ObjectRootExpectation(initRef))
		subtask.End()
	}
	return outRef, dirty, err
}

// accessObjectRoot applies cb to the object root initRef and reports whether
// the resulting root differs from it.
func accessObjectRoot(
	ctx context.Context,
	access AccessWorldStateFunc,
	initRef *bucket.ObjectRef,
	cb AccessObjectCb,
) (*bucket.ObjectRef, bool, error) {
	// Apply the object callback and capture its resulting root reference.
	taskCtx, subtask := trace.NewTask(ctx, "hydra/world/access-object-state/access-object")
	outRef, err := AccessObject(taskCtx, access, initRef, cb)
	subtask.End()
	if err != nil {
		return nil, false, err
	}

	// Compare the root and bucket references to detect object changes.
	dirty := !outRef.GetRootRef().EqualsRef(initRef.GetRootRef())
	if initRef.GetBucketId() != "" && initRef.GetBucketId() != outRef.GetBucketId() {
		dirty = true
	}
	return outRef, dirty, nil
}
