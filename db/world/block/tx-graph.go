package world_block

import (
	"context"

	"github.com/s4wave/spacewave/db/world"
)

// AccessCayleyGraph calls a callback with a temporary Cayley graph handle.
// All accesses of the handle should complete before returning cb.
// Try to make access (queries) as short as possible.
// Write operations will fail if the store is read-only. A writer holds the
// write lock for the whole callback, so cb must not call back into the Tx.
func (t *Tx) AccessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h world.CayleyHandle) error) error {
	return t.locked(ctx, write, func() error {
		return t.state.AccessCayleyGraph(ctx, write, cb)
	})
}

// lookupGraphQuads searches for graph quads in the store. LookupGraphQuads
// wraps it with the startup trace when that build tag is set.
func (t *Tx) lookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	return lockedValue(ctx, t, false, func() ([]world.GraphQuad, error) {
		return t.state.LookupGraphQuads(ctx, filter, limit)
	})
}

// IterateGraphQuads streams graph quads under one locked read. cb runs while
// the lock is held and must not call back into the Tx.
func (t *Tx) IterateGraphQuads(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) error {
	return t.locked(ctx, false, func() error {
		return t.state.IterateGraphQuads(ctx, filter, cb)
	})
}

// LookupGraphQuadsBatch searches for graph quads for each filter in one locked read.
func (t *Tx) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	return lockedValue(ctx, t, false, func() ([][]world.GraphQuad, error) {
		return t.state.LookupGraphQuadsBatch(ctx, filters, limitPerFilter)
	})
}

// ListGraphEdgeBuckets lists edge buckets in one locked read.
func (t *Tx) ListGraphEdgeBuckets(ctx context.Context, query *world.GraphEdgeBucketQuery) ([]*world.GraphEdgeBucket, error) {
	return lockedValue(ctx, t, false, func() ([]*world.GraphEdgeBucket, error) {
		return t.state.ListGraphEdgeBuckets(ctx, query)
	})
}

// QueryGraphPath executes a bounded graph traversal.
func (t *Tx) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	return lockedValue(ctx, t, false, func() (*world.GraphPathQueryResult, error) {
		return t.state.QueryGraphPath(ctx, query)
	})
}

// ListObjectsWithType retains the transaction lock for one typed subject page.
func (t *Tx) ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) (keys []string, more bool, err error) {
	err = t.locked(ctx, false, func() error {
		keys, more, err = t.state.ListObjectsWithType(ctx, typeID, startAfter, limit)
		return err
	})
	return keys, more, err
}

// ReadObjectTypes maps every live object of any type in typeIDs to its type ID
// under one locked read.
func (t *Tx) ReadObjectTypes(
	ctx context.Context,
	typeIDs []string,
	onProgress func(ObjectTypeProgress),
) (objects map[string]string, failed []string, err error) {
	err = t.locked(ctx, false, func() error {
		objects, failed, err = t.state.ReadObjectTypes(ctx, typeIDs, onProgress)
		return err
	})
	return objects, failed, err
}

// ListTypeCounts retains the transaction lock to read the type counts.
func (t *Tx) ListTypeCounts(ctx context.Context) (counts []*world.TypeCount, err error) {
	err = t.locked(ctx, false, func() error {
		counts, err = t.state.ListTypeCounts(ctx)
		return err
	})
	return counts, err
}

// SetGraphQuad sets a quad in the graph store.
// Subject: must be an existing object IRI: <object-key>
// Predicate: a predicate string, e.x. IRI: <ref>
// Object: an object IRI: <object-key>, whose object may be written later
// If already exists, returns nil.
func (t *Tx) SetGraphQuad(ctx context.Context, q world.GraphQuad) error {
	return t.locked(ctx, true, func() error {
		return t.state.SetGraphQuad(ctx, q)
	})
}

// DeleteGraphQuad deletes a quad from the graph store.
// Note: if quad did not exist, returns nil.
func (t *Tx) DeleteGraphQuad(ctx context.Context, q world.GraphQuad) error {
	return t.locked(ctx, true, func() error {
		return t.state.DeleteGraphQuad(ctx, q)
	})
}

// DeleteGraphObject deletes all quads with Subject or Object set to value.
// May also remove objects with <predicate> or <value> set to the value.
func (t *Tx) DeleteGraphObject(ctx context.Context, value string) error {
	return t.locked(ctx, true, func() error {
		return t.state.DeleteGraphObject(ctx, value)
	})
}

// _ is a type assertion
var (
	_ world.WorldStateGraph = (*Tx)(nil)
)
