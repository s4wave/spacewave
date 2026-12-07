package block_rpc_client

import (
	"context"
	"errors"
	"sync"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/s4wave/spacewave/db/block"
	block_rpc "github.com/s4wave/spacewave/db/block/rpc"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/net/hash"
)

// ErrBatchExistenceMismatch is returned when a batch response reports a
// different number of existence results than the request held entries.
var ErrBatchExistenceMismatch = errors.New("put block batch: existence results do not match entries")

// BlockStore implements a BlockStore backed by a BlockStore service.
type BlockStore struct {
	// client carries the remote store operations.
	client block_rpc.SRPCBlockStoreClient
	// hashType is the preferred hash type for writes.
	hashType hash.HashType
	// readOnly disables write calls.
	readOnly bool
	// featuresOnce guards the lazy lookup of supportedFeatures.
	featuresOnce sync.Once
	// supportedFeatures caches the remote feature bitmask after the first call.
	supportedFeatures block.StoreFeature
}

// NewBlockStore constructs a new BlockStore.
func NewBlockStore(
	client block_rpc.SRPCBlockStoreClient,
	hashType hash.HashType,
	readOnly bool,
) *BlockStore {
	return &BlockStore{
		client:   client,
		hashType: hashType,
		readOnly: readOnly,
	}
}

// GetHashType returns the preferred hash type for the store.
// This should return as fast as possible (called frequently).
// If 0 is returned, uses a default defined by Hydra.
func (v *BlockStore) GetHashType() hash.HashType {
	return v.hashType
}

// GetSupportedFeatures returns the native feature bitmask for the remote store.
// The result is cached after the first call: the remote feature set is static
// for the lifetime of the store, and this method is on the hot path.
func (v *BlockStore) GetSupportedFeatures() block.StoreFeature {
	// Fetch and cache the remote feature set once for this store lifetime.
	v.featuresOnce.Do(func() {
		// Retrieve the remote store capabilities before caching them.
		resp, err := v.client.GetSupportedFeatures(context.Background(), &block_rpc.GetSupportedFeaturesRequest{})
		if err != nil {
			v.supportedFeatures = block.StoreFeature_STORE_FEATURE_UNKNOWN
			return
		}

		// Remove write capabilities from the read-only store view.
		features := resp.GetFeatures()
		if v.readOnly {
			features &^= block.StoreFeatureNativeBatchPut
		}
		v.supportedFeatures = features
	})

	return v.supportedFeatures
}

// BeginReadOperation returns the remote store as the scoped read handle.
func (v *BlockStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return v, func() {}, nil
}

// PutBlock puts a block into the store.
// The ref should not be modified after return.
// The second return value can optionally indicate if the block already existed.
func (v *BlockStore) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	// Reject writes from a read-only client before issuing the RPC.
	if v.readOnly {
		return nil, false, block_store.ErrReadOnly
	}

	// A context does not cross the process boundary, so carry its
	// background class on the options the serving store reads.
	if block.IsBackground(ctx) && !opts.GetBackground() {
		opts = opts.CloneVT()
		if opts == nil {
			opts = &block.PutOpts{}
		}
		opts.Background = true
	}

	// Send the put and return the serving store's result.
	resp, err := v.client.PutBlock(ctx, &block_rpc.PutBlockRequest{
		Data:    data,
		PutOpts: opts,
	})
	if err != nil {
		return nil, false, err
	}
	if err := responseError(resp.GetError(), resp.GetErrorCodes()); err != nil {
		return nil, false, err
	}
	addedRef := resp.GetRef()
	if err := addedRef.Validate(false); err != nil {
		return nil, false, err
	}
	return addedRef, resp.GetExisted(), nil
}

// PutBlockBatch preserves operation order across bounded remote requests.
// A failed request stops submission, but earlier requests may have committed.
func (v *BlockStore) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	// Reject read-only clients before building the remote batch request.
	if v.readOnly {
		return nil, block_store.ErrReadOnly
	}

	// Prepare the bounded request buffer and its submission closure.
	// Leave room for the Resource envelope around encoded block messages.
	// Every request carries the batch's background class.
	const batchBytes = 4 << 20
	background := block.IsBackground(ctx)
	req := &block_rpc.PutBlockBatchRequest{Background: background}
	size := 0
	existed := make([]bool, 0, len(entries))
	flush := func() error {
		// Skip empty requests and stop canceled batch writes.
		if len(req.Entries) == 0 {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}

		// Submit the accumulated entries and propagate remote failures.
		resp, err := v.client.PutBlockBatch(ctx, req)
		if err != nil {
			return err
		}
		if err := responseError(resp.GetError(), resp.GetErrorCodes()); err != nil {
			return err
		}
		if len(resp.GetExisted()) != len(req.Entries) {
			return ErrBatchExistenceMismatch
		}

		// Keep the committed results and clear the request before the next batch.
		existed = append(existed, resp.GetExisted()...)
		req = &block_rpc.PutBlockBatchRequest{Background: background}
		size = 0

		return nil
	}

	// Encode entries in order and submit batches within the packet limit.
	for _, entry := range entries {
		// Stop building the next remote entry when the batch is canceled.
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		// Preserve the block data, outgoing references, and tombstone on the wire.
		wireEntry := &block_rpc.PutBlockBatchEntry{
			Ref:       entry.Ref,
			Data:      entry.Data,
			Refs:      entry.Refs,
			HeldRefs:  entry.HeldRefs,
			RefsKnown: entry.RefsKnown,
			Tombstone: entry.Tombstone,
		}

		// Flush the preceding batch when the next entry exceeds the packet limit.
		// Ten bytes cover the repeated field's tag and length prefix.
		entrySize := wireEntry.SizeVT() + 10
		if size+entrySize > batchBytes {
			if err := flush(); err != nil {
				return nil, err
			}
		}

		// Accumulate the encoded entry in the current request.
		req.Entries = append(req.Entries, wireEntry)
		size += entrySize
	}

	// Submit the final partial request.
	if err := flush(); err != nil {
		return nil, err
	}
	return existed, nil
}

// GetBlock gets a block with a cid reference.
// The ref should not be modified or retained by GetBlock.
// Note: the block may not be in the specified bucket.
// The bytes come from another process, so GetBlock checks them against ref and
// returns ErrBlockCorrupt on a mismatch.
func (v *BlockStore) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	// Fetch the block from the remote store.
	resp, err := v.client.GetBlock(ctx, &block_rpc.GetBlockRequest{
		Ref:        ref.Clone(),
		Background: block.IsBackground(ctx),
	})
	if err != nil {
		return nil, false, err
	}
	if err := readFailure(ref, resp); err != nil {
		return nil, false, err
	}
	if !resp.GetExists() {
		return nil, false, nil
	}

	// Check the remote bytes against ref before returning them.
	if err := block.VerifyRead(ref, resp.GetData(), ""); err != nil {
		return nil, false, err
	}
	return resp.GetData(), true, nil
}

// GetStoredBlock gets a block and its outgoing refs.
func (v *BlockStore) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	// Read the remote block with its outgoing references.
	resp, err := v.client.GetBlock(ctx, &block_rpc.GetBlockRequest{
		Ref:        ref.Clone(),
		WithRefs:   true,
		Background: block.IsBackground(ctx),
	})
	if err != nil {
		return nil, err
	}

	// Propagate the remote store failure or absence before constructing the block.
	if err := readFailure(ref, resp); err != nil {
		return nil, err
	}
	if !resp.GetExists() {
		return nil, nil
	}
	if err := block.VerifyRead(ref, resp.GetData(), ""); err != nil {
		return nil, err
	}

	return &block.StoredBlock{
		Data:       resp.GetData(),
		Refs:       resp.GetRefs(),
		RefsSource: block.ListedIf(resp.GetRefsKnown()),
	}, nil
}

// GetBlockExists checks if a block exists with a cid reference.
// The ref should not be modified or retained by GetBlock.
// Note: the block may not be in the specified bucket.
func (v *BlockStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	resp, err := v.client.GetBlockExists(ctx, &block_rpc.GetBlockExistsRequest{
		Ref: ref.Clone(),
	})
	if err != nil {
		return false, err
	}
	if err := responseError(resp.GetError(), resp.GetErrorCodes()); err != nil {
		return false, err
	}
	return resp.GetExists(), nil
}

// GetBlockExistsBatch requests a remote batch existence check.
func (v *BlockStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return v.existsBatch(ctx, refs, false)
}

// GetStoredStore returns the view of the remote store that reports a block
// only once the remote stores it, beneath any store there that keeps blocks
// in memory until a commit lands them.
func (v *BlockStore) GetStoredStore() block.StoreOps {
	return storedStore{v}
}

// existsBatch asks the remote store whether each block exists, or with stored
// set, whether it is stored.
func (v *BlockStore) existsBatch(ctx context.Context, refs []*block.BlockRef, stored bool) ([]bool, error) {
	// Query the remote store for every requested block reference.
	resp, err := v.client.GetBlockExistsBatch(ctx, &block_rpc.GetBlockExistsBatchRequest{Refs: refs, Stored: stored})
	if err != nil {
		return nil, err
	}

	// Propagate remote failures before validating the existence results.
	if err := responseError(resp.GetError(), resp.GetErrorCodes()); err != nil {
		return nil, err
	}

	// Require one existence result for each requested reference.
	found := resp.GetExists()
	if len(found) != len(refs) {
		return nil, errors.New("block store returned an invalid existence result count")
	}

	return found, nil
}

// StatBlock returns metadata about a block without reading its data.
// Falls back to GetBlockExists and returns Size=-1 (unknown).
// Returns nil, nil if the block does not exist.
func (v *BlockStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	found, err := v.GetBlockExists(ctx, ref)
	if err != nil || !found {
		return nil, err
	}
	return &block.BlockStat{Ref: ref, Size: -1}, nil
}

// RmBlock deletes a block from the bucket.
// Does not return an error if the block was not present.
// In some cases, will return before confirming delete.
func (v *BlockStore) RmBlock(ctx context.Context, ref *block.BlockRef) error {
	// Reject removal from the read-only store view.
	if v.readOnly {
		return block_store.ErrReadOnly
	}

	// Request removal of the remote block and propagate transport failures.
	resp, err := v.client.RmBlock(ctx, &block_rpc.RmBlockRequest{
		Ref: ref.Clone(),
	})
	if err != nil {
		return err
	}

	// Propagate any removal failure reported by the remote store.
	return responseError(resp.GetError(), resp.GetErrorCodes())
}

// Sync requests a remote durability barrier and reports whether the remote
// store applied a fence.
func (v *BlockStore) Sync(ctx context.Context) (bool, error) {
	resp, err := v.client.Sync(ctx, &block_rpc.SyncRequest{})
	if err != nil {
		return false, err
	}
	if err := responseError(resp.GetError(), resp.GetErrorCodes()); err != nil {
		return false, err
	}
	return resp.GetFenced(), nil
}

// readFailure returns the error of a block read response with the identities
// the serving store's error held. A corrupt read becomes a CorruptError for
// ref, so the read-through and fallback layers above take their corrupt branch
// and a health check can name the block, as for a local store.
func readFailure(ref *block.BlockRef, resp *block_rpc.GetBlockResponse) error {
	err := responseError(resp.GetError(), resp.GetErrorCodes())
	if errors.Is(err, block.ErrBlockCorrupt) {
		return &block.CorruptError{Ref: ref}
	}
	return err
}

// responseError returns the error a block response carries in band, with the
// serving store's error text and every registered identity it matched, so
// errors.Is on this side of the RPC equals errors.Is on the serving side.
func responseError(errStr string, codes []srpc.ErrorCode) error {
	if errStr == "" {
		return nil
	}
	return srpc.NewRemoteError(errStr, codes...)
}

// _ verifies the remote store contract.
// storedStore is the stored view of a BlockStore: its existence checks ask
// the remote whether a block is stored. Other calls go to the BlockStore.
type storedStore struct {
	*BlockStore
}

// BeginReadOperation returns the stored view as the scoped read handle.
func (s storedStore) BeginReadOperation(context.Context) (block.StoreOps, func(), error) {
	return s, func() {}, nil
}

// GetBlockExists checks whether the remote stores the block.
func (s storedStore) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	found, err := s.existsBatch(ctx, []*block.BlockRef{ref.Clone()}, true)
	if err != nil {
		return false, err
	}
	return found[0], nil
}

// StatBlock reports a block the remote stores, with Size=-1 (unknown).
// Returns nil, nil if the remote does not store it.
func (s storedStore) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	found, err := s.GetBlockExists(ctx, ref)
	if err != nil || !found {
		return nil, err
	}
	return &block.BlockStat{Ref: ref, Size: -1}, nil
}

// GetBlockExistsBatch checks whether the remote stores each block.
func (s storedStore) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	return s.existsBatch(ctx, refs, true)
}

var (
	_ block.StoreOps    = (*BlockStore)(nil)
	_ block.KeepsBlocks = (*BlockStore)(nil)
	_ block.StoreOps    = storedStore{}
)
