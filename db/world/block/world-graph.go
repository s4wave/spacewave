package world_block

import (
	"context"

	"github.com/aperturerobotics/cayley"
	"github.com/aperturerobotics/cayley/graph"
	"github.com/aperturerobotics/cayley/graph/iterator"
	"github.com/aperturerobotics/cayley/graph/refs"
	"github.com/aperturerobotics/cayley/quad"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/tx"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// graphQuadStreamer streams the quads matching a filter from the store's own
// cursor, one at a time, holding a bounded part of the result.
type graphQuadStreamer interface {
	// IterateFilteredQuads calls cb with each quad matching the filter until
	// cb returns false or an error.
	IterateFilteredQuads(ctx context.Context, filter quad.Quad, cb func(quad.Quad) (bool, error)) error
}

// graphQuadBatchCollector resolves filters within one underlying transaction.
type graphQuadBatchCollector interface {
	// CollectFilteredQuadsBatch resolves each filter with an independent limit.
	CollectFilteredQuadsBatch(ctx context.Context, filters []quad.Quad, limitPerFilter uint32) ([][]quad.Quad, error)
}

// graphPathReadOperation shares graph lookups within one World read operation.
type graphPathReadOperation struct {
	// WorldState supplies the immutable World data for this traversal.
	*WorldState

	// graphHd retains cached graph lookups for the read operation.
	graphHd world.CayleyHandle
}

// readGraphHandle is a graph handle lent for reading. It forwards each read
// to the lender's handle, held unexported so a borrower cannot reach it, and
// refuses each write with tx.ErrNotWrite, so a caller that asked for a read
// handle cannot write the graph past the World's changelog and guards.
type readGraphHandle struct {
	hd world.CayleyHandle
}

// ValueOf forwards the read.
func (h readGraphHandle) ValueOf(ctx context.Context, v quad.Value) (graph.Ref, error) {
	return h.hd.ValueOf(ctx, v)
}

// NameOf forwards the read.
func (h readGraphHandle) NameOf(ctx context.Context, ref graph.Ref) (quad.Value, error) {
	return h.hd.NameOf(ctx, ref)
}

// Quad forwards the read.
func (h readGraphHandle) Quad(ctx context.Context, ref graph.Ref) (quad.Quad, error) {
	return h.hd.Quad(ctx, ref)
}

// QuadIterator forwards the read.
func (h readGraphHandle) QuadIterator(ctx context.Context, d quad.Direction, ref graph.Ref) iterator.Shape {
	return h.hd.QuadIterator(ctx, d, ref)
}

// QuadIteratorSize forwards the read.
func (h readGraphHandle) QuadIteratorSize(ctx context.Context, d quad.Direction, ref graph.Ref) (refs.Size, error) {
	return h.hd.QuadIteratorSize(ctx, d, ref)
}

// QuadDirection forwards the read.
func (h readGraphHandle) QuadDirection(ctx context.Context, id graph.Ref, d quad.Direction) (graph.Ref, error) {
	return h.hd.QuadDirection(ctx, id, d)
}

// Stats forwards the read.
func (h readGraphHandle) Stats(ctx context.Context, exact bool) (graph.Stats, error) {
	return h.hd.Stats(ctx, exact)
}

// NodesAllIterator forwards the read.
func (h readGraphHandle) NodesAllIterator(ctx context.Context) iterator.Shape {
	return h.hd.NodesAllIterator(ctx)
}

// QuadsAllIterator forwards the read.
func (h readGraphHandle) QuadsAllIterator(ctx context.Context) iterator.Shape {
	return h.hd.QuadsAllIterator(ctx)
}

// ApplyDeltas refuses the write.
func (readGraphHandle) ApplyDeltas(context.Context, []graph.Delta, graph.IgnoreOpts) error {
	return tx.ErrNotWrite
}

// NewQuadWriter refuses the writer.
func (readGraphHandle) NewQuadWriter(context.Context) (quad.WriteCloser, error) {
	return nil, tx.ErrNotWrite
}

// Close does nothing: the lender owns the handle and closes it.
func (readGraphHandle) Close() error {
	return nil
}

// accessCayleyGraph lends the current handle for the callback's lifetime,
// refusing its writes unless write is set.
func (t *WorldState) accessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h world.CayleyHandle) error) error {
	// Reject access after the World state has been discarded.
	if err := t.discardErr(); err != nil {
		return err
	}

	// Refuse graph writers before lending a handle from an immutable snapshot.
	if write && !t.write {
		return tx.ErrNotWrite
	}

	// Direct graph mutations bypass the World changelog.
	graphHd, err := t.graph(ctx)
	if err != nil {
		return err
	}
	if !write {
		return cb(ctx, readGraphHandle{hd: graphHd})
	}
	return cb(ctx, graphHd)
}

// beginGraphRead opens the graph outside the read operation, whose store the
// handle must not keep, then, for a read-only World, begins the storage read
// operation that the returned context carries until release.
func (t *WorldState) beginGraphRead(ctx context.Context) (context.Context, *cayley.Handle, func(), error) {
	// Open the graph, then the read operation when the World is read-only.
	if err := t.discardErr(); err != nil {
		return ctx, nil, nil, err
	}
	graphHd, err := t.graph(ctx)
	if err != nil {
		return ctx, nil, nil, err
	}
	if t.write || t.store == nil {
		return ctx, graphHd, func() {}, nil
	}
	store, release, err := t.store.BeginReadOperation(ctx)
	if err != nil {
		return ctx, nil, nil, err
	}
	return block.WithReadOperationStore(ctx, store), graphHd, release, nil
}

// lookupGraphQuadsOnWorld resolves one filter through the batch lookup path,
// whose store collector reads each matching quad's primitives in batches.
func (t *WorldState) lookupGraphQuadsOnWorld(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	filters := [1]world.GraphQuad{filter}
	results, err := t.lookupGraphQuadsBatchOnWorld(ctx, filters[:], limit)
	if err != nil {
		return nil, err
	}
	return results[0], nil
}

// iterateGraphQuadsOnWorld streams one filter's quads from the graph store
// within one storage read scope. A store with a streamer bounds what it
// holds: nodegraph holds the current quad, and the Cayley KV store one batch
// of quads read with its collector's batched primitive reads. A store
// without one collects the filter through its batch collector and forwards
// the result: reading each quad's primitives one at a time costs far more
// than holding the slice.
func (t *WorldState) iterateGraphQuadsOnWorld(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) error {
	// Hold one storage read operation for the entire read.
	ctx, worldGraph, release, err := t.beginGraphRead(ctx)
	if err != nil {
		return err
	}
	defer release()

	// Convert the filter, treating nil as a filter that matches every quad.
	if filter == nil {
		filter = world.NewGraphQuad("", "", "", "")
	}
	cfilter, err := world.GraphQuadToCayleyQuad(filter, false)
	if err != nil {
		return err
	}

	// Forward each quad to cb, stopping on cancellation or a callback error.
	forward := func(cq quad.Quad) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		return cb(world.CayleyQuadToGraphQuad(cq))
	}

	// Stream from the store's own cursor when it has one.
	if streamer, ok := worldGraph.QuadStore.(graphQuadStreamer); ok {
		return streamer.IterateFilteredQuads(ctx, cfilter, func(cq quad.Quad) (bool, error) {
			return true, forward(cq)
		})
	}

	// Otherwise collect through the store's batch collector, or a plain
	// handle iterator when the store has none, and forward each quad.
	// The plain handle stays uncached so that no name outlives its quad.
	collector := t.format.batchCollector(worldGraph.QuadStore, 1)
	if collector == nil {
		return world.IterateFilteredFullQuads(ctx, worldGraph, cfilter, forward)
	}
	cresults, err := collector.CollectFilteredQuadsBatch(ctx, []quad.Quad{cfilter}, 0)
	if err != nil {
		return err
	}
	for _, cq := range cresults[0] {
		if err := forward(cq); err != nil {
			return err
		}
	}
	return nil
}

// lookupGraphQuadsBatchOnWorld shares a storage read scope for read-only Worlds.
func (t *WorldState) lookupGraphQuadsBatchOnWorld(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	// Hold one storage read operation for the entire read.
	ctx, worldGraph, release, err := t.beginGraphRead(ctx)
	if err != nil {
		return nil, err
	}
	defer release()

	// Use the store's own collector, or share a cached handle across filters.
	var graphHd world.CayleyHandle = worldGraph
	collector := t.format.batchCollector(worldGraph.QuadStore, len(filters))
	if collector == nil {
		graphHd = world.NewReadOperationCayleyHandle(graphHd)
	}
	return lookupGraphQuadsBatch(ctx, graphHd, filters, limitPerFilter, collector)
}

// lookupGraphQuadsBatch preserves filter order and applies limits independently.
func lookupGraphQuadsBatch(
	ctx context.Context,
	h world.CayleyHandle,
	filters []world.GraphQuad,
	limitPerFilter uint32,
	collector graphQuadBatchCollector,
) ([][]world.GraphQuad, error) {
	// Convert each filter while preserving empty-filter and input-order behavior.
	cfilters := make([]quad.Quad, len(filters))
	for i, filter := range filters {
		if filter == nil {
			filter = world.NewGraphQuad("", "", "", "")
		}
		cq, err := world.GraphQuadToCayleyQuad(filter, false)
		if err != nil {
			return nil, err
		}
		cfilters[i] = cq
	}

	// The store's collector reads the native transaction. Otherwise the
	// handle's cached iterators and names serve the filters.
	collect := func() ([][]quad.Quad, error) {
		if collector != nil {
			return collector.CollectFilteredQuadsBatch(ctx, cfilters, limitPerFilter)
		}
		return world.CollectFilteredFullQuadsBatch(ctx, h, cfilters, limitPerFilter)
	}
	cresults, err := collect()
	if err != nil {
		return nil, err
	}

	// Convert collected quads into the World graph representation.
	results := make([][]world.GraphQuad, len(cresults))
	for i, cquads := range cresults {
		results[i] = make([]world.GraphQuad, len(cquads))
		for j, cq := range cquads {
			results[i][j] = world.CayleyQuadToGraphQuad(cq)
		}
	}
	return results, nil
}

// queryGraphPathOnWorld retains one storage read scope for the traversal.
func (t *WorldState) queryGraphPathOnWorld(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	// Hold one storage read operation for the entire read.
	ctx, graphHd, release, err := t.beginGraphRead(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return t.queryGraphPath(ctx, graphHd, query)
}

// queryGraphPath shares cached graph lookups throughout a bounded traversal.
func (t *WorldState) queryGraphPath(ctx context.Context, graphHd world.CayleyHandle, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	// Share one cached Cayley handle across every step in the path query.
	graphHd = world.NewReadOperationCayleyHandle(graphHd)
	graph := &graphPathReadOperation{
		WorldState: t,
		graphHd:    graphHd,
	}
	return world.QueryGraphPathWithLookups(ctx, graph, query)
}

// AccessCayleyGraph lends the scoped handle for read callbacks.
func (g *graphPathReadOperation) AccessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h world.CayleyHandle) error) error {
	if write {
		return g.WorldState.AccessCayleyGraph(ctx, write, cb)
	}
	return cb(ctx, readGraphHandle{hd: g.graphHd})
}

// LookupGraphQuads resolves one filter using the scoped handle.
func (g *graphPathReadOperation) LookupGraphQuads(ctx context.Context, filter world.GraphQuad, limit uint32) ([]world.GraphQuad, error) {
	// Resolve the single filter through the scoped batch implementation.
	filters := [1]world.GraphQuad{filter}
	results, err := g.LookupGraphQuadsBatch(ctx, filters[:], limit)
	if err != nil {
		return nil, err
	}
	return results[0], nil
}

// LookupGraphQuadsBatch shares the scoped handle across filters.
func (g *graphPathReadOperation) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	collector := g.format.batchCollector(g.WorldState.graphHd.QuadStore, len(filters))
	return lookupGraphQuadsBatch(ctx, g.graphHd, filters, limitPerFilter, collector)
}

// QueryGraphPath continues traversal within the existing read operation.
func (g *graphPathReadOperation) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	return world.QueryGraphPathWithLookups(ctx, g, query)
}

// setGraphQuad validates endpoints and records newly inserted relationships.
func (t *WorldState) setGraphQuad(ctx context.Context, q world.GraphQuad) error {
	// Treat an existing relationship as a successful no-op.
	err := t.InsertGraphQuads(ctx, []world.GraphQuad{q})
	if err != nil && graph.IsQuadExist(err) {
		return nil
	}
	return err
}

// deleteGraphQuadEntry validates a requested relationship before deletion.
func (t *WorldState) deleteGraphQuadEntry(ctx context.Context, q world.GraphQuad) error {
	return t.deleteGraphQuad(ctx, q, true)
}

// deleteGraphQuad removes a relationship and records the change when present.
func (t *WorldState) deleteGraphQuad(ctx context.Context, q world.GraphQuad, validate bool) error {
	// Reject invalid requests before changing graph or object state.
	if q == nil {
		return world.ErrNilQuad
	}
	if !t.write {
		return tx.ErrNotWrite
	}
	if err := t.discardErr(); err != nil {
		return err
	}

	// Decode endpoint IRIs before any graph mutation.
	cq, err := world.GraphQuadToCayleyQuad(q, validate)
	if err != nil {
		return err
	}

	// Remove the relationship. A missing relationship is a no-op. The
	// records of the objects the relationship references keep their
	// revisions.
	graphHd, err := t.graph(ctx)
	if err != nil {
		return err
	}
	err = graphHd.RemoveQuad(ctx, cq)
	if err != nil {
		if graph.IsQuadNotExist(err) {
			return nil
		}
		return t.failGraphCall(err)
	}

	// Record the removed relationship.
	_, err = t.queueWorldChange(ctx, &WorldChange{
		ChangeType: WorldChangeType_WorldChange_GRAPH_DELETE,
		Quad:       world.GraphQuadToQuad(q),
	})
	return t.failWrite(err)
}

// deleteGraphObject removes outgoing and incoming relationships for an object.
func (t *WorldState) deleteGraphObject(ctx context.Context, objKey string) error {
	// Reject writes outside a live transaction and ignore an empty key.
	if !t.write {
		return tx.ErrNotWrite
	}
	if objKey == "" {
		return nil
	}
	if err := t.discardErr(); err != nil {
		return err
	}

	// Collect outgoing and incoming relationships before deleting shared nodes.
	valueStr := world.KeyToGraphValue(objKey).String()
	subjQuads, err := t.LookupGraphQuads(ctx, world.NewGraphQuad(valueStr, "", "", ""), 0)
	if err != nil {
		return err
	}
	objQuads, err := t.LookupGraphQuads(ctx, world.NewGraphQuad("", "", valueStr, ""), 0)
	if err != nil {
		return err
	}
	if len(subjQuads) == 0 && len(objQuads) == 0 {
		return nil
	}

	// Delete each quad individually via DeleteGraphQuad which handles
	// ErrQuadNotExist gracefully. Using RemoveNode here is unsafe: it
	// interleaves reading and deleting across direction passes, and
	// decNodes in one pass can delete shared node log entries that
	// subsequent passes need to resolve quads.
	for _, q := range subjQuads {
		if err := t.deleteGraphQuad(ctx, q, false); err != nil {
			return err
		}
	}
	for _, q := range objQuads {
		if err := t.deleteGraphQuad(ctx, q, false); err != nil {
			return err
		}
	}
	return nil
}

// AccessCayleyGraph calls a callback with a temporary Cayley graph handle.
func (t *WorldState) AccessCayleyGraph(ctx context.Context, write bool, cb func(ctx context.Context, h world.CayleyHandle) error) error {
	return t.accessCayleyGraph(ctx, write, cb)
}

// IterateGraphQuads streams graph quads from the graph store's cursor.
func (t *WorldState) IterateGraphQuads(ctx context.Context, filter world.GraphQuad, cb func(world.GraphQuad) error) error {
	return t.iterateGraphQuadsOnWorld(ctx, filter, cb)
}

// LookupGraphQuadsBatch searches for graph quads for each filter in one graph read.
func (t *WorldState) LookupGraphQuadsBatch(ctx context.Context, filters []world.GraphQuad, limitPerFilter uint32) ([][]world.GraphQuad, error) {
	return t.lookupGraphQuadsBatchOnWorld(ctx, filters, limitPerFilter)
}

// QueryGraphPath executes a bounded graph traversal.
func (t *WorldState) QueryGraphPath(ctx context.Context, query *world.GraphPathQuery) (*world.GraphPathQueryResult, error) {
	return t.queryGraphPathOnWorld(ctx, query)
}

// ListObjectsWithType reads one bounded subject page from the existing type index.
func (t *WorldState) ListObjectsWithType(ctx context.Context, typeID, startAfter string, limit uint32) ([]string, bool, error) {
	// Hold one storage read operation for the entire read.
	ctx, graphHd, release, err := t.beginGraphRead(ctx)
	if err != nil {
		return nil, false, err
	}
	defer release()

	// Enumerate distinct subjects directly in the store's order.
	return world_types.ListObjectsWithTypeOnGraph(ctx, graphHd.QuadStore, typeID, startAfter, limit)
}

// ListGraphEdgeBuckets pages a single predicate's edges through the graph
// store when it is a world.EdgePager, reading only each page, and otherwise
// collects and orders every matching edge. This method is the one place that
// picks the path, so a store always serves a query, and the After cursors it
// issues, through the same path.
func (t *WorldState) ListGraphEdgeBuckets(ctx context.Context, query *world.GraphEdgeBucketQuery) ([]*world.GraphEdgeBucket, error) {
	// Collect through the batch lookup, which holds its own read operation,
	// unless the store pages the query's predicate.
	if query == nil {
		return nil, nil
	}
	if err := t.discardErr(); err != nil {
		return nil, err
	}
	graphHd, err := t.graph(ctx)
	if err != nil {
		return nil, err
	}
	pager, ok := graphHd.QuadStore.(world.EdgePager)
	if !ok || query.Predicate == "" {
		return world.CollectGraphEdgeBuckets(ctx, t, query)
	}

	// Hold one storage read operation for every page.
	ctx, _, release, err := t.beginGraphRead(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	return world.PageGraphEdgeBuckets(ctx, pager, query)
}

// SetGraphQuad sets a quad in the graph store.
func (t *WorldState) SetGraphQuad(ctx context.Context, q world.GraphQuad) error {
	return t.setGraphQuad(ctx, q)
}

// DeleteGraphQuad removes a relationship and revises its endpoint objects.
// An absent relationship returns nil without changing the World.
func (t *WorldState) DeleteGraphQuad(ctx context.Context, q world.GraphQuad) error {
	return t.deleteGraphQuadEntry(ctx, q)
}

// DeleteGraphObject deletes all quads with Subject or Object set to value.
func (t *WorldState) DeleteGraphObject(ctx context.Context, objKey string) error {
	return t.deleteGraphObject(ctx, objKey)
}

// _ verifies the World graph contracts.
var (
	_ world.WorldStateGraph = (*WorldState)(nil)
	_ world.WorldStateGraph = (*graphPathReadOperation)(nil)
)
