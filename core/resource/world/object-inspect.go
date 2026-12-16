package resource_world

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/refscan"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	s4wave_world "github.com/s4wave/spacewave/sdk/world"
)

const (
	// defaultInspectMaxBlocks is the block cap of a storage inspection that
	// names none.
	defaultInspectMaxBlocks = 10000
	// maxInspectMaxBlocks is the largest block cap a caller may request.
	maxInspectMaxBlocks = 100000
	// inspectMissingSample is how many missing refs an inspection reports.
	inspectMissingSample = 16
	// inspectStorageBudget bounds the time one storage walk reads blocks. The
	// walk reads the published root outside the Engine lock.
	inspectStorageBudget = 5 * time.Second
	// inspectFetchTimeout bounds one network read of a missing block.
	inspectFetchTimeout = 10 * time.Second
)

// InspectObjectStorage walks the object's block graph in local storage and
// reports how much of it is stored and which blocks are missing.
func (r *WorldStateResource) InspectObjectStorage(
	ctx context.Context,
	req *s4wave_world.InspectObjectStorageRequest,
) (*s4wave_world.InspectObjectStorageResponse, error) {
	return inspectObjectStorage(ctx, r.ws, req.GetObjectKey(), req.GetMaxBlocks(), req.GetFetchMissing())
}

// inspectObjectStorage walks the block graph under one object's root ref
// through local-only reads. With fetchMissing it first asks the network for
// the sampled missing blocks, then walks again.
func inspectObjectStorage(
	ctx context.Context,
	ws world.WorldState,
	key string,
	maxBlocks uint32,
	fetchMissing bool,
) (*s4wave_world.InspectObjectStorageResponse, error) {
	// Resolve the object's root ref and release the object handle.
	rootRef, err := lookupInspectRootRef(ctx, ws, key)
	if err != nil {
		return nil, err
	}
	if rootRef.GetRootRef().GetEmpty() {
		return &s4wave_world.InspectObjectStorageResponse{EmptyRoot: true, OfflineComplete: true}, nil
	}

	// Clamp the block cap to the default and the hard ceiling.
	limit := int(maxBlocks)
	if limit == 0 {
		limit = defaultInspectMaxBlocks
	}
	limit = min(limit, maxInspectMaxBlocks)

	// Walk local storage, fetching sampled holes on request.
	var resp *s4wave_world.InspectObjectStorageResponse
	err = ws.AccessWorldState(ctx, rootRef, func(cursor *bucket_lookup.Cursor) error {
		var err error
		resp, err = inspectCursorStorage(ctx, cursor, rootRef.GetRootRef(), limit, fetchMissing)
		return err
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

// inspectCursorStorage walks root through local-only reads at cursor. With
// fetchMissing and holes found, it reads the sampled missing refs through
// cursor, which may ask peers, and walks again.
func inspectCursorStorage(
	ctx context.Context,
	cursor *bucket_lookup.Cursor,
	root *block.BlockRef,
	limit int,
	fetchMissing bool,
) (*s4wave_world.InspectObjectStorageResponse, error) {
	// Walk the blocks local storage holds.
	local := cursor.CloneWithLocalOnlyReads()
	resp, missing, err := walkObjectBlocks(ctx, local.GetRawBucket(), local.GetTransformer(), root, limit)
	if err != nil || !fetchMissing || len(missing) == 0 {
		return resp, err
	}

	// Fetch the sampled holes, then walk again over what arrived.
	fetched := fetchMissingBlocks(ctx, cursor.GetBlockStore(), missing)
	resp, _, err = walkObjectBlocks(ctx, local.GetRawBucket(), local.GetTransformer(), root, limit)
	if err != nil {
		return nil, err
	}
	resp.FetchedBlocks = fetched
	return resp, nil
}

// lookupInspectRootRef returns the root ref of the object at key.
func lookupInspectRootRef(ctx context.Context, ws world.WorldState, key string) (*bucket.ObjectRef, error) {
	// Require an object key.
	if key == "" {
		return nil, world.ErrEmptyObjectKey
	}

	// Look up the object, reporting an absent key.
	obj, found, err := ws.GetObject(ctx, key)
	if err != nil {
		world.ReleaseObjectState(obj)
		return nil, err
	}
	if !found {
		return nil, world.ErrObjectNotFound
	}
	defer world.ReleaseObjectState(obj)

	// Read the root ref the object holds.
	rootRef, _, err := obj.GetRootRef(ctx)
	return rootRef, err
}

// walkObjectBlocks walks the block graph under root breadth first, reading
// each block from store and scanning its decoded bytes for child refs. A block
// that does not decode or holds no message is a leaf. The walk visits at most
// limit distinct blocks within inspectStorageBudget, and returns the report
// and every missing ref it saw, up to inspectMissingSample.
func walkObjectBlocks(
	ctx context.Context,
	store block.StoreOps,
	xfrm block.Transformer,
	root *block.BlockRef,
	limit int,
) (*s4wave_world.InspectObjectStorageResponse, []*block.BlockRef, error) {
	// Seed the queue and visited set with the root ref.
	resp := &s4wave_world.InspectObjectStorageResponse{}
	seen := map[string]struct{}{root.MarshalString(): {}}
	type queued struct {
		// ref is the block to read.
		ref *block.BlockRef
		// xfrm decodes the block that holds ref, and so ref's block unless
		// ref names another transform conf.
		xfrm block.Transformer
	}
	queue := []queued{{ref: root, xfrm: xfrm}}
	var missing []*block.BlockRef
	deadline := time.Now().Add(inspectStorageBudget)

	// Read blocks until the queue drains, the cap is reached or time runs out.
	visited := 0
	for len(queue) != 0 {
		if visited >= limit || time.Now().After(deadline) {
			resp.Truncated = true
			break
		}
		ref, holder := queue[0].ref, queue[0].xfrm
		queue = queue[1:]
		visited++

		data, found, err := store.GetBlock(ctx, ref)
		if err != nil {
			return nil, nil, errors.Wrapf(err, "read block %s", ref.MarshalString())
		}
		if !found {
			resp.MissingCount++
			if len(missing) < inspectMissingSample {
				missing = append(missing, ref)
			}
			continue
		}
		resp.StoredBlocks++
		resp.StoredBytes += uint64(len(data))

		// Decode under the conf the ref names among those of its holder, so
		// a block an earlier transform conf wrote still gives its children.
		blockXfrm, err := block.ResolveRefTransformer(holder, ref)
		if err != nil {
			continue
		}
		hits, _, err := refscan.Read(blockXfrm, data)
		if err != nil {
			continue
		}
		for _, hit := range hits {
			k := hit.Ref.MarshalString()
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			queue = append(queue, queued{ref: hit.Ref, xfrm: blockXfrm})
		}
	}

	// Report the sampled missing refs and whether every block is stored.
	for _, ref := range missing {
		resp.MissingRefs = append(resp.MissingRefs, ref.MarshalString())
	}
	resp.OfflineComplete = !resp.Truncated && resp.MissingCount == 0
	return resp, missing, nil
}

// fetchMissingBlocks reads each missing ref through store, which may ask
// peers, and returns how many arrived. A network read writes the block back
// to local storage.
func fetchMissingBlocks(ctx context.Context, store block.StoreOps, missing []*block.BlockRef) uint64 {
	var fetched uint64
	for _, ref := range missing {
		fetchCtx, cancel := context.WithTimeout(ctx, inspectFetchTimeout)
		_, found, err := store.GetBlock(fetchCtx, ref)
		cancel()
		if err == nil && found {
			fetched++
		}
	}
	return fetched
}
