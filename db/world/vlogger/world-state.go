package world_vlogger

import (
	"context"
	"strconv"

	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// WorldState implements a WorldState wrapped with verbose logging.
type WorldState struct {
	// WorldState is the underlying WorldState object.
	world.WorldState

	// le is the logger.
	le *logrus.Entry
}

// NewWorldState constructs a new world state vlogger.
func NewWorldState(le *logrus.Entry, worldState world.WorldState) *WorldState {
	return &WorldState{
		WorldState: worldState,
		le:         le,
	}
}

// WaitObjectRev waits through the underlying WorldState.
func (w *WorldState) WaitObjectRev(ctx context.Context, key string, rev uint64, ignoreNotFound bool) (uint64, error) {
	return world.WaitObjectRev(ctx, w.WorldState, key, rev, ignoreNotFound)
}

// WaitObjectRoot waits through the underlying WorldState.
func (w *WorldState) WaitObjectRoot(ctx context.Context, seen *world.ObjectRootRef) error {
	return world.WaitObjectChange(ctx, w.WorldState, seen)
}

// GetObjectBodiesBatchPageConditional forwards conditional object body reads
// through the underlying WorldState.
func (w *WorldState) GetObjectBodiesBatchPageConditional(
	ctx context.Context,
	keys []string,
	known []world.ObjectBodyVersion,
	byteBudget int,
) ([]*world.ObjectBody, uint32, uint64, error) {
	return world.GetObjectBodiesBatchPageConditional(ctx, w.WorldState, keys, known, byteBudget)
}

// DecodeObjectBodies decodes object bodies through the wrapped state.
func (w *WorldState) DecodeObjectBodies(ctx context.Context, keys []string, ctor func() block.Block) ([]*world.ObjectBody, bool, error) {
	return world.DecodeObjectBodies(ctx, w.WorldState, keys, ctor)
}

func objectKeyForLogging(key string) string {
	return "len=" + strconv.Itoa(len(key))
}

func objectRefForLogging(ref *bucket.ObjectRef) string {
	if ref == nil {
		return "<nil>"
	}
	return ref.MarshalString()
}

func graphQuadForLogging(q world.GraphQuad) string {
	if q == nil {
		return "<nil>"
	}
	return "subject(" + objectKeyForLogging(q.GetSubject()) + ") predicate(" +
		objectKeyForLogging(q.GetPredicate()) + ") object(" +
		objectKeyForLogging(q.GetObj()) + ") label(" +
		objectKeyForLogging(q.GetLabel()) + ")"
}

// ApplyWorldOp applies a batch operation at the world level.
// The handling of the operation is operation-type specific.
// Returns the seqno following the operation execution.
// If nil is returned for the error, implies success.
// If sysErr is set, the error is treated as a transient system error.
// Must support recursive calls to ApplyWorldOp / ApplyObjectOp.
// Returns seqno, sysErr, err.
func (w *WorldState) ApplyWorldOp(
	ctx context.Context,
	op world.Operation,
	opSender peer.ID,
) (seqno uint64, sysErr bool, err error) {
	if op == nil {
		return 0, false, world.ErrEmptyOp
	}
	defer func() {
		w.le.Debugf(
			"ApplyWorldOp(%s, %s) => seqno(%v) sysErr(%v) err(%v)",
			op.TypeID(),
			opSender.String(),
			seqno, sysErr, err,
		)
	}()
	return w.WorldState.ApplyWorldOp(ctx, NewOperation(w.le, op), opSender)
}

// CreateObject creates a object with a key and initial root ref.
// Returns ErrObjectExists if the object already exists.
// Appends a OBJECT_SET change to the changelog.
func (w *WorldState) CreateObject(ctx context.Context, key string, rootRef *bucket.ObjectRef) (objs world.ObjectState, err error) {
	defer func() {
		if objs != nil {
			objs = NewObjectState(w.le, objs)
		}
		w.le.Debugf(
			"CreateObject(%s, %s) => err(%v)",
			objectKeyForLogging(key), objectRefForLogging(rootRef),
			err,
		)
	}()
	return w.WorldState.CreateObject(ctx, key, rootRef)
}

// GetObject looks up an object by key.
// Returns nil, false if not found.
func (w *WorldState) GetObject(ctx context.Context, key string) (objs world.ObjectState, found bool, err error) {
	defer func() {
		if objs != nil {
			objs = NewObjectState(w.le, objs)
		}
		w.le.Debugf(
			"GetObject(%s) => found(%v) err(%v)",
			objectKeyForLogging(key), found, err,
		)
	}()
	return w.WorldState.GetObject(ctx, key)
}

// DeleteObject deletes an object and associated graph quads by ID.
// Calls DeleteGraphObject internally.
// Returns false, nil if not found.
func (w *WorldState) DeleteObject(ctx context.Context, key string) (found bool, err error) {
	defer func() {
		w.le.Debugf(
			"DeleteObject(%s) => found(%v) err(%v)",
			objectKeyForLogging(key), found, err,
		)
	}()
	return w.WorldState.DeleteObject(ctx, key)
}

// DeleteObjects deletes a batch of objects and their graph quads.
func (w *WorldState) DeleteObjects(ctx context.Context, keys []string) (deleted []bool, err error) {
	defer func() {
		w.le.Debugf(
			"DeleteObjects(%d keys) => deleted(%d) err(%v)",
			len(keys), countTrue(deleted), err,
		)
	}()
	return w.WorldState.DeleteObjects(ctx, keys)
}

// countTrue counts the set flags in a DeleteObjects result.
func countTrue(flags []bool) int {
	var n int
	for _, f := range flags {
		if f {
			n++
		}
	}
	return n
}

// LookupGraphQuads searches for graph quads in the store.
// If the filter fields are empty, matches any for that field.
// If filter is nil, matches all quads.
// If not found, returns nil, nil
// If limit is set, stops after finding that number of matching quads.
func (w *WorldState) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) (qs []world.GraphQuad, err error) {
	defer func() {
		w.le.Debugf(
			"LookupGraphQuads(%s, %d) => found(%d) err(%v)",
			graphQuadForLogging(filter), limit, len(qs), err,
		)
	}()
	return w.WorldState.LookupGraphQuads(ctx, filter, limit)
}

// IterateGraphQuads streams graph quads matching filter to cb.
// If the filter fields are empty, matches any for that field.
func (w *WorldState) IterateGraphQuads(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) (err error) {
	var n int
	defer func() {
		w.le.Debugf(
			"IterateGraphQuads(%s) => yielded(%d) err(%v)",
			graphQuadForLogging(filter), n, err,
		)
	}()
	return w.WorldState.IterateGraphQuads(ctx, filter, func(q world.GraphQuad) error {
		n++
		return cb(q)
	})
}

// LookupGraphQuadsBatch searches for graph quads for each filter in one graph read.
func (w *WorldState) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) (qs [][]world.GraphQuad, err error) {
	defer func() {
		var total int
		for _, quads := range qs {
			total += len(quads)
		}
		w.le.Debugf(
			"LookupGraphQuadsBatch(filters=%d, limit=%d) => found(%d) err(%v)",
			len(filters), limitPerFilter, total, err,
		)
	}()
	return w.WorldState.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
}

// ListGraphEdgeBuckets lists grouped graph edge buckets for object keys.
func (w *WorldState) ListGraphEdgeBuckets(ctx context.Context, query *world.GraphEdgeBucketQuery) (buckets []*world.GraphEdgeBucket, err error) {
	defer func() {
		var total int
		for _, bucket := range buckets {
			total += len(bucket.Outgoing) + len(bucket.Incoming)
		}
		w.le.Debugf("ListGraphEdgeBuckets(buckets=%d) => found(%d) err(%v)", len(buckets), total, err)
	}()
	return w.WorldState.ListGraphEdgeBuckets(ctx, query)
}

// SetGraphQuad sets a quad in the graph store.
// Subject: must be an existing object IRI: <object-key>
// Predicate: a predicate string, e.x. IRI: <ref>
// Object: an object IRI: <object-key>, whose object may be written later
// If already exists, returns nil.
func (w *WorldState) SetGraphQuad(ctx context.Context, q world.GraphQuad) (err error) {
	defer func() {
		w.le.Debugf(
			"SetGraphQuad(%s) => err(%v)",
			graphQuadForLogging(q), err,
		)
	}()
	return w.WorldState.SetGraphQuad(ctx, q)
}

// DeleteGraphQuad deletes a quad from the graph store.
// Note: if quad did not exist, returns nil.
func (w *WorldState) DeleteGraphQuad(ctx context.Context, q world.GraphQuad) (err error) {
	defer func() {
		w.le.Debugf(
			"DeleteGraphQuad(%s) => err(%v)",
			graphQuadForLogging(q), err,
		)
	}()
	return w.WorldState.DeleteGraphQuad(ctx, q)
}

// DeleteGraphObject deletes all quads with Subject or Object set to value.
// Note: value should be the object key, NOT the object key <iri> format.
func (w *WorldState) DeleteGraphObject(ctx context.Context, value string) (err error) {
	defer func() {
		w.le.Debugf(
			"DeleteGraphObject(%s) => err(%v)",
			objectKeyForLogging(value), err,
		)
	}()
	return w.WorldState.DeleteGraphObject(ctx, value)
}

// ListObjectsWithType forwards a bounded typed page to the wrapped World.
func (w *WorldState) ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) ([]string, bool, error) {
	return w.WorldState.ListObjectsWithType(ctx, typeID, startAfter, limit)
}

// _ is a type assertion
var (
	_ world.WorldState       = (*WorldState)(nil)
	_ world.ObjectRootWaiter = (*WorldState)(nil)
)
