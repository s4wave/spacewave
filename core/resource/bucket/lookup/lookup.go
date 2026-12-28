package resource_bucket_lookup

import (
	"context"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/starpc/srpc"
	"github.com/pkg/errors"
	resource_server "github.com/s4wave/spacewave/bldr/resource/server"
	resource_block_cursor "github.com/s4wave/spacewave/core/resource/block/cursor"
	resource_block_transaction "github.com/s4wave/spacewave/core/resource/block/transaction"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_rpc_server "github.com/s4wave/spacewave/db/block/rpc/server"
	"github.com/s4wave/spacewave/db/blocktype"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	s4wave_bucket_lookup "github.com/s4wave/spacewave/sdk/bucket/lookup"
	"github.com/sirupsen/logrus"
)

// BucketLookupCursorResource wraps a bucket_lookup.Cursor for resource access.
type BucketLookupCursorResource struct {
	// le annotates operations on this mounted cursor.
	le *logrus.Entry
	// b resolves block types and resources requested through the cursor.
	b bus.Bus
	// mux serves decoded cursor operations and encoded bucket storage.
	mux srpc.Invoker
	// cursor holds the mounted bucket and its transformation configuration.
	cursor *bucket_lookup.Cursor
}

// NewBucketLookupCursorResource creates a new BucketLookupCursorResource.
func NewBucketLookupCursorResource(le *logrus.Entry, b bus.Bus, cursor *bucket_lookup.Cursor) *BucketLookupCursorResource {
	// Register the bucket cursor service on a dedicated RPC mux.
	blcResource := &BucketLookupCursorResource{le: le, b: b, cursor: cursor}
	mux := srpc.NewMux()
	_ = s4wave_bucket_lookup.SRPCRegisterBucketLookupCursorResourceService(mux, blcResource)

	// Local cursors use the bucket's encoded StoreOps contract. Decoded cursor
	// methods remain available to callers that delegate transforms to the host.
	// A stored existence check asks the cursor's raw bucket, beneath a
	// transaction store that keeps blocks until a commit lands them.
	_ = block_rpc.SRPCRegisterBlockStore(mux, block_rpc_server.NewKeepingBlockStore(cursor.GetBlockStore(), cursor.GetRawBucket()))
	blcResource.mux = mux
	return blcResource
}

// GetMux returns the cursor Resource's RPC mux.
func (r *BucketLookupCursorResource) GetMux() srpc.Invoker {
	return r.mux
}

// GetRef returns the current object reference.
func (r *BucketLookupCursorResource) GetRef(ctx context.Context, req *s4wave_bucket_lookup.GetRefRequest) (*s4wave_bucket_lookup.GetRefResponse, error) {
	ref := r.cursor.GetRefWithOpArgs()
	return &s4wave_bucket_lookup.GetRefResponse{
		Ref:              ref,
		BucketIdOverride: r.cursor.GetBucketIDOverride(),
	}, nil
}

// FollowRef follows an object reference and returns a new cursor.
func (r *BucketLookupCursorResource) FollowRef(ctx context.Context, req *s4wave_bucket_lookup.FollowRefRequest) (*s4wave_bucket_lookup.FollowRefResponse, error) {
	// Find the Resource client that will retain the followed cursor.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Follow the requested bucket object reference.
	newCursor, err := r.cursor.FollowRef(ctx, req.GetRef())
	if err != nil {
		return nil, err
	}

	// Register the followed bucket cursor with its release callback.
	newResource := NewBucketLookupCursorResource(r.le, r.b, newCursor)
	id, err := resourceCtx.AddResource(newResource.GetMux(), newCursor.Release)
	if err != nil {
		newCursor.Release()
		return nil, err
	}

	return &s4wave_bucket_lookup.FollowRefResponse{ResourceId: id}, nil
}

// GetBlock gets a block by reference.
func (r *BucketLookupCursorResource) GetBlock(ctx context.Context, req *s4wave_bucket_lookup.GetBlockRequest) (*s4wave_bucket_lookup.GetBlockResponse, error) {
	data, found, err := r.cursor.GetBlock(ctx, req.GetRef())
	if err != nil {
		return nil, err
	}
	block.ContextReadCounter(ctx).RecordResourceGetBlock(req.GetRef(), found, len(data))
	return &s4wave_bucket_lookup.GetBlockResponse{
		Data:  data,
		Found: found,
	}, nil
}

// PutBlock puts a block.
func (r *BucketLookupCursorResource) PutBlock(ctx context.Context, req *s4wave_bucket_lookup.PutBlockRequest) (*s4wave_bucket_lookup.PutBlockResponse, error) {
	// The bytes come from another process: check a forced ref first.
	if err := block.VerifyPutOpts(req.GetData(), req.GetOpts()); err != nil {
		return nil, err
	}
	ref, existed, err := r.cursor.PutBlock(ctx, req.GetData(), req.GetOpts())
	if err != nil {
		return nil, err
	}
	return &s4wave_bucket_lookup.PutBlockResponse{
		Ref:     ref,
		Existed: existed,
	}, nil
}

// PutBlockBatch puts a batch of blocks.
func (r *BucketLookupCursorResource) PutBlockBatch(
	ctx context.Context,
	req *s4wave_bucket_lookup.PutBlockBatchRequest,
) (*s4wave_bucket_lookup.PutBlockBatchResponse, error) {
	// The bytes come from another process, so each entry's data must hash to
	// the entry's ref before the cursor takes any of the batch.
	entries := make([]*block.PutBatchEntry, len(req.GetEntries()))
	for i, entry := range req.GetEntries() {
		if !entry.GetTombstone() && !entry.GetRef().GetEmpty() {
			if err := block.VerifyPut(entry.GetRef(), entry.GetData()); err != nil {
				return nil, err
			}
		}
		entries[i] = &block.PutBatchEntry{
			Ref:       entry.GetRef(),
			Data:      entry.GetData(),
			Refs:      entry.GetRefs(),
			HeldRefs:  entry.GetHeldRefs(),
			Tombstone: entry.GetTombstone(),
			RefsKnown: entry.GetRefsKnown(),
		}
	}
	if _, err := r.cursor.PutBlockBatch(ctx, entries); err != nil {
		return nil, err
	}
	return &s4wave_bucket_lookup.PutBlockBatchResponse{}, nil
}

// GetBlockExistsBatch checks whether each block exists.
func (r *BucketLookupCursorResource) GetBlockExistsBatch(
	ctx context.Context,
	req *s4wave_bucket_lookup.GetBlockExistsBatchRequest,
) (*s4wave_bucket_lookup.GetBlockExistsBatchResponse, error) {
	found, err := r.cursor.GetBlockExistsBatch(ctx, req.GetRefs())
	if err != nil {
		return nil, err
	}
	return &s4wave_bucket_lookup.GetBlockExistsBatchResponse{Found: found}, nil
}

// BuildTransaction builds a transaction at the current position.
func (r *BucketLookupCursorResource) BuildTransaction(
	ctx context.Context,
	req *s4wave_bucket_lookup.BuildTransactionRequest,
) (*s4wave_bucket_lookup.BuildTransactionResponse, error) {
	// Find the Resource client that will retain the transaction.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Open a block transaction at the bucket cursor.
	tx, rootCursor := r.cursor.BuildTransaction(req.GetPutOpts())

	// Register the block transaction with the Resource client.
	txResource := resource_block_transaction.NewBlockTransactionResource(r.le, r.b, tx, rootCursor)
	txID, err := resourceCtx.AddResource(txResource.GetMux(), func() {})
	if err != nil {
		return nil, err
	}

	// Register the root cursor and release the transaction if registration fails.
	cursorResource := resource_block_cursor.NewBlockCursorResource(r.le, r.b, tx, rootCursor)
	cursorID, err := resourceCtx.AddResource(cursorResource.GetMux(), func() {})
	if err != nil {
		resourceCtx.ReleaseResource(txID)
		return nil, err
	}

	return &s4wave_bucket_lookup.BuildTransactionResponse{
		TransactionResourceId: txID,
		CursorResourceId:      cursorID,
	}, nil
}

// BuildTransactionAtRef builds a transaction at a specific block reference.
func (r *BucketLookupCursorResource) BuildTransactionAtRef(
	ctx context.Context,
	req *s4wave_bucket_lookup.BuildTransactionAtRefRequest,
) (*s4wave_bucket_lookup.BuildTransactionAtRefResponse, error) {
	// Find the Resource client that will retain the transaction.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Open a block transaction at the requested bucket reference.
	tx, rootCursor := r.cursor.BuildTransactionAtRef(req.GetPutOpts(), req.GetRef())

	// Register the block transaction with the Resource client.
	txResource := resource_block_transaction.NewBlockTransactionResource(r.le, r.b, tx, rootCursor)
	txID, err := resourceCtx.AddResource(txResource.GetMux(), func() {})
	if err != nil {
		return nil, err
	}

	// Register the root cursor and release the transaction if registration fails.
	cursorResource := resource_block_cursor.NewBlockCursorResource(r.le, r.b, tx, rootCursor)
	cursorID, err := resourceCtx.AddResource(cursorResource.GetMux(), func() {})
	if err != nil {
		resourceCtx.ReleaseResource(txID)
		return nil, err
	}

	return &s4wave_bucket_lookup.BuildTransactionAtRefResponse{
		TransactionResourceId: txID,
		CursorResourceId:      cursorID,
	}, nil
}

// Clone clones the cursor.
func (r *BucketLookupCursorResource) Clone(ctx context.Context, req *s4wave_bucket_lookup.CloneRequest) (*s4wave_bucket_lookup.CloneResponse, error) {
	// Find the Resource client that will retain the cloned cursor.
	resourceCtx, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, err
	}

	// Register a cloned bucket cursor with its release callback.
	cloned := r.cursor.Clone()
	clonedResource := NewBucketLookupCursorResource(r.le, r.b, cloned)
	id, err := resourceCtx.AddResource(clonedResource.GetMux(), cloned.Release)
	if err != nil {
		cloned.Release()
		return nil, err
	}

	return &s4wave_bucket_lookup.CloneResponse{ResourceId: id}, nil
}

// Release releases the cursor resources.
func (r *BucketLookupCursorResource) Release(ctx context.Context, req *s4wave_bucket_lookup.ReleaseRequest) (*s4wave_bucket_lookup.ReleaseResponse, error) {
	r.cursor.Release()
	return &s4wave_bucket_lookup.ReleaseResponse{}, nil
}

// Unmarshal fetches and unmarshals a block at the given reference.
func (r *BucketLookupCursorResource) Unmarshal(ctx context.Context, req *s4wave_bucket_lookup.UnmarshalRequest) (*s4wave_bucket_lookup.UnmarshalResponse, error) {
	// Read the requested block bytes, reference, and type.
	data := req.GetData()
	ref := req.GetRef()
	blockTypeID := req.GetBlockType()

	// Decode the bucket block through its registered block type.
	if blockTypeID != "" && len(data) == 0 {
		bt, btRef, err := blocktype.ExLookupBlockType(ctx, r.b, blockTypeID)
		if err != nil {
			return nil, err
		}
		if bt == nil {
			return nil, errors.New("block type not found: " + blockTypeID)
		}
		if btRef != nil {
			defer btRef.Release()
		}

		cursor := r.cursor
		if ref != nil && !ref.GetEmpty() {
			followed, err := r.cursor.FollowRef(ctx, ref)
			if err != nil {
				return nil, err
			}
			defer followed.Release()
			cursor = followed
		}
		if cursor.GetRef().GetRootRef().GetEmpty() {
			return &s4wave_bucket_lookup.UnmarshalResponse{Found: false}, nil
		}
		blk, err := cursor.Unmarshal(ctx, bt.Constructor)
		if err != nil {
			return nil, err
		}
		if blk == nil {
			return &s4wave_bucket_lookup.UnmarshalResponse{Found: false}, nil
		}
		data, err := blk.MarshalVT()
		if err != nil {
			return nil, err
		}
		return &s4wave_bucket_lookup.UnmarshalResponse{
			Data:  data,
			Found: true,
		}, nil
	}

	// Fetch through the cursor when the caller supplied no decoded data.
	if len(data) == 0 {
		if ref == nil {
			ref = r.cursor.GetRef()
		}
		rootRef := ref.GetRootRef()
		if rootRef.GetEmpty() {
			return &s4wave_bucket_lookup.UnmarshalResponse{Found: false}, nil
		}
		var found bool
		var err error
		data, found, err = r.cursor.GetBlock(ctx, rootRef)
		if err != nil {
			return nil, err
		}
		if !found {
			return &s4wave_bucket_lookup.UnmarshalResponse{Found: false}, nil
		}
	}

	return &s4wave_bucket_lookup.UnmarshalResponse{
		Data:  data,
		Found: true,
	}, nil
}

// _ verifies the cursor Resource service contract.
var _ s4wave_bucket_lookup.SRPCBucketLookupCursorResourceServiceServer = (*BucketLookupCursorResource)(nil)
