package world_block

import (
	"context"
	"iter"
	"maps"
	"slices"

	"github.com/aperturerobotics/cayley/graph"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	kvtx_block "github.com/s4wave/spacewave/db/kvtx/block"
	kvtx_block_okra "github.com/s4wave/spacewave/db/kvtx/block/okra"
	"github.com/s4wave/spacewave/db/kvtx/hashmap"
	trace "github.com/s4wave/spacewave/db/traceutil"
	"github.com/s4wave/spacewave/db/world"
)

// graphImportBatchSize is the number of relationships an import applies to
// its staged graph index per Cayley call.
const graphImportBatchSize = 8192

// ImportSnapshot writes a new World from its complete contents and syncs it
// into storage. Objects must arrive in strictly increasing key order. Each body
// becomes the root block of its object in the storage bucket. Relationships
// must be unique and join objects of the import. Revisions and the World
// sequence match creating the same objects and relationships with ordinary
// mutations. Individual change records are omitted.
//
// Every block of an import is reachable from its root, so blocks drain into
// storage as the write buffer fills and each object body is released once
// written. A failed import can leave unpublished blocks in storage. The caller
// publishes the returned reference in its enclosing World transaction. No
// reference is returned on failure.
func ImportSnapshot(
	ctx context.Context,
	storage world.WorldStorage,
	objects iter.Seq2[string, block.Block],
	quads []world.GraphQuad,
) (*bucket.ObjectRef, error) {
	// Trace the snapshot import for the whole operation.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/import-snapshot")
	defer task.End()

	// Run the import inside one access scope on the destination storage.
	var result *bucket.ObjectRef
	err := storage.AccessWorldState(ctx, nil, func(bucketCursor *bucket_lookup.Cursor) error {
		// Drain with the bounds of ordinary World writes. Sync fences the
		// remainder through the destination's normal durability path.
		writes := block.NewBufferedStore(ctx, bucketCursor.GetBlockStore())
		bucketCursor.SetTransactionStore(writes)

		// Import the objects and relationships into that buffered store.
		root, err := importWorld(ctx, bucketCursor, objects, quads)
		if err != nil {
			return err
		}

		// Sync the buffered writes and capture the resulting reference.
		if _, err := writes.Sync(ctx); err != nil {
			return errors.Wrap(err, "sync snapshot")
		}
		result = bucketCursor.GetRefWithOpArgs()
		result.RootRef = root
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// importFormat is the format an imported World takes: the format a World
// engine creates when its config selects none, the zero format. It stays
// there while NewestWorldFormat advances, so an import still gives a World
// that every build reads.
const importFormat = WorldFormat_WORLD_FORMAT_CAYLEY_KV

// importWorld builds the World blocks of an import and returns its root. The
// object index is built from the object stream in one pass, so no mutable
// index is staged.
func importWorld(
	ctx context.Context,
	bucketCursor *bucket_lookup.Cursor,
	objects iter.Seq2[string, block.Block],
	quads []world.GraphQuad,
) (*block.BlockRef, error) {
	// Validate every relationship and collect the objects it references, so
	// the object pass can confirm each exists.
	for _, q := range quads {
		if _, err := world.GraphQuadToCayleyQuad(q, true); err != nil {
			return nil, err
		}
	}
	if err := requireUniqueGraphQuads(quads); err != nil {
		return nil, err
	}
	ends := make(map[string]struct{})
	for _, q := range quads {
		for _, value := range [2]string{q.GetSubject(), q.GetObj()} {
			key, err := world.GraphValueToKey(value)
			if err != nil {
				return nil, err
			}
			ends[key] = struct{}{}
		}
	}

	// Build the object index from the stream. Each body is written by its own
	// transaction and referenced within the World, as CreateObject does for
	// same-bucket bodies.
	transaction, worldCursor := bucketCursor.BuildTransactionAtRef(nil, nil)
	worldRoot := NewWorld(importFormat, true)
	worldCursor.SetBlock(worldRoot, true)
	objectCursor := worldCursor.Detach(false)
	objectCursor.SetBlock(kvtx_block.NewKeyValueStore(kvtx_block.KVImplType_KV_IMPL_TYPE_OKRA), true)
	objectTx, err := kvtx_block.BuildKvTransaction(ctx, objectCursor, true)
	if err != nil {
		return nil, err
	}

	// Prepare the body reference and counters for the object pass.
	objectTree := objectTx.(*kvtx_block_okra.Tx)

	// Write each object body as its own transaction and yield its record.
	bodyRef := bucketCursor.GetRefWithOpArgs()
	bodyRef.BucketId = ""
	var count uint64
	var bodyErr error

	// Stream each object body through its own write transaction.
	err = objectTree.ReplaceAllBlocks(ctx, func(yield func([]byte, block.Block) bool) {
		for key, body := range objects {
			btx, cursor := bucketCursor.BuildTransactionAtRef(nil, nil)
			cursor.SetBlock(body, true)
			ref := bodyRef.CloneVT()
			ref.RootRef, _, bodyErr = btx.Write(ctx, true)
			if bodyErr != nil {
				bodyErr = errors.Wrapf(bodyErr, "write object %s", key)
				return
			}
			// Number the objects in import order. The import's
			// history starts after its last change, so the object
			// sequence numbers need only precede that seqno. The
			// object sequence numbers do not match a replay of the
			// source World.
			count++
			obj := NewObject(key, ref)
			obj.ModSeqno = count
			delete(ends, key)
			if !yield([]byte(objectKeyPrefix+key), obj) {
				return
			}
		}
	})
	if err == nil {
		err = bodyErr
	}
	if err == nil {
		err = objectCursor.SetAsSubBlock(1, worldCursor)
	}
	if err != nil {
		objectTx.Discard()
		return nil, err
	}
	if len(ends) != 0 {
		return nil, errors.Wrapf(world.ErrObjectNotFound, "relationship endpoint %s", slices.Sorted(maps.Keys(ends))[0])
	}

	// Build the graph index once all objects exist, then record one change per
	// object and relationship.
	index, err := buildGraphIndex(ctx, quads)
	if err != nil {
		return nil, err
	}
	if err := writeGraphIndex(ctx, worldCursor, index); err != nil {
		return nil, errors.Wrap(err, "write graph index")
	}
	worldRoot.TypeCounts = world.CountTypeQuads(quads)
	worldCursor.FollowSubBlock(3).SetBlock(&ChangeLogLL{Seqno: count + uint64(len(quads))}, true)
	root, _, err := transaction.Write(ctx, true)
	if err != nil {
		return nil, errors.Wrap(err, "write snapshot")
	}
	return root, nil
}

// buildGraphIndex applies unique relationships to an in-memory Cayley index.
// Bounded batches keep Cayley's per-call delta indexes small. Each batch
// resolves the nodes written by the batches before it.
func buildGraphIndex(ctx context.Context, quads []world.GraphQuad) (*hashmap.BTreeMap[[]byte], error) {
	// Trace the graph index build.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/import-snapshot/build-graph")
	defer task.End()

	// Create the in-memory graph index and stage the graph in one write
	// transaction over it.
	index := hashmap.NewBTreeMap[[]byte]()
	stage, err := hashmap.NewHashmapKvtx(index).NewTransaction(ctx, true)
	if err != nil {
		return nil, errors.Wrap(err, "create graph index")
	}
	defer stage.Discard()
	staged, err := openGraph(ctx, importFormat, nil, stage)
	if err != nil {
		return nil, errors.Wrap(err, "create graph index")
	}
	defer staged.Close()

	// Apply relationships to the index in bounded batches.
	for batch := range slices.Chunk(quads, graphImportBatchSize) {
		deltas := make([]graph.Delta, len(batch))
		for i, q := range batch {
			cq, err := world.GraphQuadToCayleyQuad(q, false)
			if err != nil {
				return nil, err
			}
			deltas[i] = graph.Delta{Quad: cq, Action: graph.Add}
		}
		if err := staged.ApplyDeltas(ctx, deltas, graph.IgnoreOpts{}); err != nil {
			return nil, errors.Wrap(err, "build graph index")
		}
	}
	if err := stage.Commit(ctx); err != nil {
		return nil, errors.Wrap(err, "build graph index")
	}
	return index, nil
}

// writeGraphIndex packs a built graph index into the World's graph sub-block.
func writeGraphIndex(ctx context.Context, worldCursor *block.Cursor, index *hashmap.BTreeMap[[]byte]) error {
	// Trace the graph index write.
	ctx, task := trace.NewTask(ctx, "hydra/world-block/import-snapshot/write-graph")
	defer task.End()

	// Open an okra-inline transaction over the World's graph sub-block, tagged
	// with the import format's graph implementation.
	cursor := worldCursor.Detach(false)
	cursor.SetBlock(kvtx_block.NewKeyValueStore(importFormat.graphImpl()), true)
	graphTx, err := kvtx_block.BuildKvTransaction(ctx, cursor, true)
	if err != nil {
		return err
	}

	// Copy the built index into the transaction and attach it to the World.
	err = graphTx.(*kvtx_block_okra.Tx).ReplaceAll(ctx, func(yield func([]byte, []byte) bool) {
		// Iterate fails only when yield stops it or ctx ends, and ReplaceAll
		// reports both.
		_ = index.Iterate(ctx, func(_ context.Context, key, value []byte) error {
			if !yield(key, value) {
				return context.Canceled
			}
			return nil
		})
	})
	if err == nil {
		err = cursor.SetAsSubBlock(2, worldCursor)
	}
	if err != nil {
		graphTx.Discard()
	}
	return err
}
