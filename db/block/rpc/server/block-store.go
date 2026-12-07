package block_rpc_server

import (
	"context"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
)

// BlockStore implements the BlockStore RPC service.
type BlockStore struct {
	// store owns block storage and its lifetime.
	store block.StoreOps
	// stored is the view of store that reports a block only once it is
	// stored, which answers a batch existence check that sets stored.
	stored block.StoreOps
	// policy applies to every read this service serves.
	policy ReadPolicy
}

// NewBlockStore constructs a new BlockStore from a Store.
func NewBlockStore(store block.StoreOps) *BlockStore {
	return NewBlockStoreWithPolicy(store, ReadPolicy{})
}

// NewBlockStoreWithPolicy constructs a service that applies policy to every
// read. Each incoming RPC retains its own cancellation and deadline. A stored
// existence check asks block.StoredStore(store).
func NewBlockStoreWithPolicy(store block.StoreOps, policy ReadPolicy) *BlockStore {
	return &BlockStore{store: store, stored: block.StoredStore(store), policy: policy}
}

// NewKeepingBlockStore constructs a service over store, which may keep blocks
// in memory until a commit lands them, such as a cursor's transaction store.
// A stored existence check asks stored, the store beneath it, such as the
// cursor's GetRawBucket, so a client proves only what is stored.
func NewKeepingBlockStore(store, stored block.StoreOps) *BlockStore {
	return &BlockStore{store: store, stored: stored}
}

// GetHashType returns the preferred hash type for the store.
func (s *BlockStore) GetHashType(
	_ context.Context,
	_ *block_rpc.GetHashTypeRequest,
) (*block_rpc.GetHashTypeResponse, error) {
	return &block_rpc.GetHashTypeResponse{HashType: s.store.GetHashType()}, nil
}

// GetSupportedFeatures returns the native feature bitmask for the store.
func (s *BlockStore) GetSupportedFeatures(
	context.Context,
	*block_rpc.GetSupportedFeaturesRequest,
) (*block_rpc.GetSupportedFeaturesResponse, error) {
	return &block_rpc.GetSupportedFeaturesResponse{Features: s.store.GetSupportedFeatures()}, nil
}

// PutBlock stores a block into the store.
func (s *BlockStore) PutBlock(
	ctx context.Context,
	req *block_rpc.PutBlockRequest,
) (*block_rpc.PutBlockResponse, error) {
	// The bytes come from another process, so they must hash to the ref they
	// force before the store takes them.
	resp := &block_rpc.PutBlockResponse{}
	if err := block.VerifyPutOpts(req.GetData(), req.GetPutOpts()); err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
		return resp, nil
	}
	ctx = block.WithPutOpts(ctx, req.GetPutOpts())
	outRef, existed, err := s.store.PutBlock(ctx, req.GetData(), req.GetPutOpts())
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	} else {
		resp.Ref = outRef
		resp.Existed = existed
	}
	return resp, nil
}

// PutBlockBatch stores blocks into the store as a batch.
func (s *BlockStore) PutBlockBatch(
	ctx context.Context,
	req *block_rpc.PutBlockBatchRequest,
) (*block_rpc.PutBlockBatchResponse, error) {
	// Convert wire entries without dropping references or tombstones. The
	// bytes come from another process, so each must hash to its ref before
	// the store takes any of the batch.
	resp := &block_rpc.PutBlockBatchResponse{}
	entries := make([]*block.PutBatchEntry, 0, len(req.GetEntries()))
	for _, entry := range req.GetEntries() {
		if !entry.GetTombstone() {
			if err := block.VerifyPut(entry.GetRef(), entry.GetData()); err != nil {
				resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
				return resp, nil
			}
		}
		entries = append(entries, &block.PutBatchEntry{
			Ref:       entry.GetRef(),
			Data:      entry.GetData(),
			Refs:      entry.GetRefs(),
			HeldRefs:  entry.GetHeldRefs(),
			RefsKnown: entry.GetRefsKnown(),
			Tombstone: entry.GetTombstone(),
		})
	}

	// Restore the caller's background class so the store can schedule the
	// batch behind foreground writes, then report the batch result.
	if req.GetBackground() {
		ctx = block.WithBackground(ctx)
	}
	existed, err := s.store.PutBlockBatch(ctx, entries)
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	} else {
		resp.Existed = existed
	}
	return resp, nil
}

// GetBlock returns a block from the store.
func (s *BlockStore) GetBlock(
	ctx context.Context,
	req *block_rpc.GetBlockRequest,
) (*block_rpc.GetBlockResponse, error) {
	// Attach this service's policy and the request's class while retaining
	// the incoming RPC lifetime.
	if s.policy.ReadAheadBytes > 0 {
		ctx = block.WithReadAhead(ctx, s.policy.ReadAheadBytes)
	}
	if s.policy.Background || req.GetBackground() {
		ctx = block.WithBackground(ctx)
	}

	// Read through the underlying owner and encode its result.
	stored, err := block.ReadStoredBlock(ctx, s.store, req.GetRef(), req.GetWithRefs())
	resp := &block_rpc.GetBlockResponse{}
	switch {
	case err != nil:
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	case stored != nil:
		resp.Exists = true
		resp.Data = stored.Data
		resp.Refs = stored.Refs
		resp.RefsKnown = stored.RefsSource.Recorded()
	}
	return resp, nil
}

// GetBlockExists checks if the block exists in the store.
func (s *BlockStore) GetBlockExists(
	ctx context.Context,
	req *block_rpc.GetBlockExistsRequest,
) (*block_rpc.GetBlockExistsResponse, error) {
	existed, err := s.store.GetBlockExists(ctx, req.GetRef())
	resp := &block_rpc.GetBlockExistsResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	} else {
		resp.Exists = existed
	}
	return resp, nil
}

// GetBlockExistsBatch checks if blocks exist in the store.
func (s *BlockStore) GetBlockExistsBatch(
	ctx context.Context,
	req *block_rpc.GetBlockExistsBatchRequest,
) (*block_rpc.GetBlockExistsBatchResponse, error) {
	// A stored check asks the view beneath any store that keeps blocks.
	store := s.store
	if req.GetStored() {
		store = s.stored
	}

	// Report each answer, or the store's error.
	resp := &block_rpc.GetBlockExistsBatchResponse{}
	exists, err := store.GetBlockExistsBatch(ctx, req.GetRefs())
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	} else {
		resp.Exists = exists
	}
	return resp, nil
}

// RmBlock removes the block from the store.
func (s *BlockStore) RmBlock(
	ctx context.Context,
	req *block_rpc.RmBlockRequest,
) (*block_rpc.RmBlockResponse, error) {
	err := s.store.RmBlock(ctx, req.GetRef())
	resp := &block_rpc.RmBlockResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	}
	return resp, nil
}

// StatBlock returns metadata about a block without reading its data.
func (s *BlockStore) StatBlock(
	ctx context.Context,
	req *block_rpc.StatBlockRequest,
) (*block_rpc.StatBlockResponse, error) {
	// Read block metadata and report an error or missing block.
	stat, err := s.store.StatBlock(ctx, req.GetRef())
	resp := &block_rpc.StatBlockResponse{}
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
		return resp, nil
	}
	if stat == nil {
		return resp, nil
	}

	// Encode the existing block metadata in the RPC response.
	resp.Ref = stat.Ref
	resp.Size = stat.Size
	resp.Exists = true
	return resp, nil
}

// Sync drains buffered writes and blocks until prior writes are durable.
func (s *BlockStore) Sync(
	ctx context.Context,
	_ *block_rpc.SyncRequest,
) (*block_rpc.SyncResponse, error) {
	// Drain the store writes and encode the durability fence result.
	resp := &block_rpc.SyncResponse{}
	fenced, err := s.store.Sync(ctx)
	resp.Fenced = fenced
	if err != nil {
		resp.Error, resp.ErrorCodes = err.Error(), srpc.ErrorCodesOf(err)
	}
	return resp, nil
}

// _ verifies the RPC service contract.
var _ block_rpc.SRPCBlockStoreServer = (*BlockStore)(nil)
