package s4wave_bucket_lookup

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/controller"
	resource_client "github.com/s4wave/spacewave/bldr/resource/client"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_client "github.com/s4wave/spacewave/db/block/rpc/client"
	block_transform "github.com/s4wave/spacewave/db/block/transform"
	transform_all "github.com/s4wave/spacewave/db/block/transform/all"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
)

// NewCursor wraps a bucket lookup cursor resource reference in a local
// bucket_lookup.Cursor backed by RPC calls to the cursor resource.
// The returned cursor releases the reference when released.
func NewCursor(
	ctx context.Context,
	ref resource_client.ResourceRef,
) (*bucket_lookup.Cursor, error) {
	// Acquire the RPC client for the cursor Resource reference.
	srpcClient, err := ref.GetClient()
	if err != nil {
		return nil, err
	}

	// Read the server cursor object reference and bucket override.
	service := NewSRPCBucketLookupCursorResourceServiceClient(srpcClient)
	resp, err := service.GetRef(ctx, &GetRefRequest{})
	if err != nil {
		return nil, err
	}

	// Resolve the cursor transform against its RPC block store.
	objRef := resp.GetRef()
	store := &cursorStore{StoreOps: block_rpc_client.NewBlockStore(block_rpc.NewSRPCBlockStoreClient(srpcClient), 0, false)}
	conf, xfrm, err := buildCursorTransform(ctx, store, objRef)
	if err != nil {
		return nil, err
	}

	// Wrap the server cursor with a release callback for its Resource
	// reference. It constructs the transform of a ref it follows, such as an
	// object written before its World replaced its block key.
	var once sync.Once
	cursor := bucket_lookup.NewCursorWithRelease(
		ctx,
		nil,
		nil,
		transform_all.BuildFactorySet(),
		store,
		xfrm,
		objRef,
		&bucket.BucketOpArgs{BucketId: objRef.GetBucketId()},
		conf,
		func() {
			once.Do(ref.Release)
		}, resp.GetBucketIdOverride(),
	)

	return cursor, nil
}

// AccessCursor resolves a cursor resource ID, invokes cb with the wrapped
// cursor, and releases the reference after cb returns.
func AccessCursor(
	ctx context.Context,
	client resource_client.ReferenceCreator,
	resourceID uint32,
	cb func(*bucket_lookup.Cursor) error,
) error {
	// Acquire a cursor Resource reference for the callback lifetime.
	ref := client.CreateResourceReference(resourceID)
	cursor, err := NewCursor(ctx, ref)
	if err != nil {
		ref.Release()
		return err
	}
	defer cursor.Release()

	return cb(cursor)
}

// buildCursorTransform resolves the transform configuration and transformer
// for the referenced object.
func buildCursorTransform(
	ctx context.Context,
	store block.StoreOps,
	objRef *bucket.ObjectRef,
) (*block_transform.Config, block.Transformer, error) {
	// Resolve an external transform configuration when the object embeds none.
	conf := objRef.GetTransformConf()
	if conf.GetEmpty() && !objRef.GetTransformConfRef().GetEmpty() {
		var err error
		conf, err = bucket_lookup.FetchTransformConf(ctx, store, objRef.GetTransformConfRef(), nil)
		if err != nil {
			return nil, nil, err
		}
	}

	// Leave untransformed objects without a cursor transformer.
	if conf.GetEmpty() && objRef.GetTransformConfId() == 0 {
		return nil, nil, nil
	}

	// Construct the cursor transformer from the resolved configuration and
	// the earlier transform confs the object lists.
	xfrm, err := block_transform.NewTransformerSet(
		controller.ConstructOpts{},
		transform_all.BuildFactorySet(),
		conf,
		objRef.GetTransformConfId(),
		objRef.GetEarlierTransformConfs(),
	)
	if err != nil {
		return nil, nil, err
	}

	return conf, xfrm, nil
}

// cursorStore records Resource reads while the shared RPC client carries encoded blocks.
type cursorStore struct {
	block.StoreOps
}

// BeginReadOperation keeps Resource read accounting within the borrowed scope.
func (s *cursorStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// GetStoredStore returns a cursorStore over the stored view of the underlying
// store, so existence checks, stats, and reads see only stored blocks while
// reads still count as the cursor's Resource reads and mark durable reads.
func (s *cursorStore) GetStoredStore() block.StoreOps {
	return &cursorStore{StoreOps: block.StoredStore(s.StoreOps)}
}

// GetBlock returns stored bytes without applying the cursor transform, and
// lets the reading transaction keep the decoded block.
//
// Invariant: a decoded block this read admits is served only to the
// transaction that read it, and only for the ref whose bytes it decoded. The
// RPC client checks the served bytes against ref, and a ref identifies its
// content, so an entry is never a page of another snapshot nor a page whose
// block changed. The cursor borrows no decoded-block scope, so a read-only
// transaction keeps the block in its own private scope, which no other
// transaction or cursor reads and which ends with the transaction. This
// process never sees the serving process remove a block. The private scope
// bounds that to blocks the transaction already read, as its cursor positions
// already hold them. A writable transaction has no scope here and decodes
// each read.
func (s *cursorStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Take the removal generation before the read, so a removal racing it
	// keeps the decoded block out of the cache.
	gen := block.DurableReadGeneration()
	data, found, err := s.StoreOps.GetBlock(ctx, ref)
	if err != nil {
		return nil, false, err
	}
	block.ContextReadCounter(ctx).RecordResourceGetBlock(ref, found, len(data))
	if found {
		block.MarkDurableRead(ctx, ref, gen)
	}
	return data, found, nil
}

// StatBlock reports the transformed size, or nil when the block is absent.
func (s *cursorStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	data, found, err := s.GetBlock(ctx, ref)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, nil
	}
	return &block.BlockStat{Ref: ref, Size: int64(len(data))}, nil
}

// GetStoredBlockBatch passes the batch read to the RPC client, as
// GetStoredBlock does.
func (s *cursorStore) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	return block.GetStoredBlockBatch(ctx, s.StoreOps, refs, fn)
}

// _ verifies the mounted bucket contract.
var (
	_ bucket.BucketOps  = (*cursorStore)(nil)
	_ block.KeepsBlocks = (*cursorStore)(nil)
)
