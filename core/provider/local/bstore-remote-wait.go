package provider_local

import (
	"context"
	"time"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	"github.com/s4wave/spacewave/db/block"
	block_store "github.com/s4wave/spacewave/db/block/store"
	"github.com/s4wave/spacewave/net/hash"
)

// remoteOpenWait bounds how long a read waits for the placed storage backend
// to open before it fails as unavailable.
const remoteOpenWait = time.Minute

// remoteReads returns the backend store serving reads. While the placement
// selects a backend that has not opened yet, as just after a start,
// remoteReads returns a store whose reads wait for the backend to open, so a
// block eviction dropped from the disk reads from the backend instead of
// failing over to peers. A mount that refuses remote storage reads no
// backend, so a read the local store misses goes on to peers at once.
func (p *placementState) remoteReads() block.StoreOps {
	// Serve an open, matching backend without taking the notification lock.
	backend := p.backend.Load()
	if backend == nil || p.remoteRefused {
		return nil
	}
	if remote := p.remote.Load(); remote != nil && remote.backend.EqualVT(backend) {
		return remote.store
	}
	return &pendingRemote{p: p}
}

// setBackend places the store on next and wakes the backend's waiters when
// that changes the placement.
func (p *placementState) setBackend(next *account_settings.StorageBackend) {
	p.remoteBcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		prev := p.backend.Swap(next)
		if !prev.EqualVT(next) {
			broadcast()
		}
	})
}

// readBackend returns the current backend or its next change channel. A nil
// store and channel mean the mount is unplaced. State and channel are captured
// under the same lock that publishes placement and remote handle changes.
func (p *placementState) readBackend() (block.StoreOps, <-chan struct{}) {
	// Match the open handle to the placement before subscribing to its change.
	var store block.StoreOps
	var changed <-chan struct{}
	p.remoteBcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
		backend := p.backend.Load()
		if backend == nil {
			return
		}
		if remote := p.remote.Load(); remote != nil && remote.backend.EqualVT(backend) {
			store = remote.store
			return
		}
		changed = getWaitCh()
	})
	return store, changed
}

// waitBackend returns the placement's open backend store once it opens, or nil
// once the placement selects no backend. It fails with ErrUnavailable once the
// mount ends, even while ctx stays alive.
func (p *placementState) waitBackend(ctx context.Context) (block.StoreOps, error) {
	for {
		// A remount ends this mount's wait.
		select {
		case <-p.done:
			return nil, errors.Wrap(block.ErrUnavailable, "block store unmounted")
		default:
		}

		// Capture the backend and its notification without a missed transition.
		store, changed := p.readBackend()
		if store != nil || changed == nil {
			return store, nil
		}

		// Wait outside the publication lock for the backend or caller to change.
		select {
		case <-ctx.Done():
			return nil, context.Cause(ctx)
		case <-p.done:
			return nil, errors.Wrap(block.ErrUnavailable, "block store unmounted")
		case <-changed:
		}
	}
}

// pendingRemote is the placed backend store before it opens. Each call waits
// up to remoteOpenWait for it, then forwards to it.
type pendingRemote struct {
	// p is the placement whose backend the calls wait for.
	p *placementState
}

// wait returns the open backend store once it opens, within remoteOpenWait.
func (r *pendingRemote) wait(ctx context.Context) (block.StoreOps, error) {
	// Keep one deadline across notifications and backend retries.
	ctx, cancel := context.WithTimeoutCause(ctx, remoteOpenWait, errors.Wrap(block.ErrUnavailable, "storage backend did not open"))
	defer cancel()

	// A placement that leaves its backend has none to wait for.
	remote, err := r.p.waitBackend(ctx)
	if err == nil && remote == nil {
		err = errors.Wrap(block.ErrUnavailable, "store left its storage backend")
	}
	return remote, err
}

// WatchPause watches the backend once it opens: until then nothing is paused,
// and the channel closes when the backend opens or the placement changes.
func (r *pendingRemote) WatchPause() (bool, <-chan struct{}) {
	remote, changed := r.p.readBackend()
	if remote == nil {
		return false, changed
	}
	if w, ok := remote.(block_store.PauseWatcher); ok {
		return w.WatchPause()
	}
	return false, nil
}

// GetHashType returns zero: the backend has not opened.
func (r *pendingRemote) GetHashType() hash.HashType {
	return 0
}

// GetSupportedFeatures returns no features: the backend has not opened.
func (r *pendingRemote) GetSupportedFeatures() block.StoreFeature {
	return 0
}

// BeginReadOperation opens a read scope on the backend once it opens.
func (r *pendingRemote) BeginReadOperation(ctx context.Context) (block.StoreOps, func(), error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, nil, err
	}
	return remote.BeginReadOperation(ctx)
}

// PutBlock writes the block to the backend once it opens.
func (r *pendingRemote) PutBlock(ctx context.Context, data []byte, opts *block.PutOpts) (*block.BlockRef, bool, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, false, err
	}
	return remote.PutBlock(ctx, data, opts)
}

// PutBlockBatch writes the blocks to the backend once it opens.
func (r *pendingRemote) PutBlockBatch(ctx context.Context, entries []*block.PutBatchEntry) ([]bool, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, err
	}
	return remote.PutBlockBatch(ctx, entries)
}

// GetBlock reads the block from the backend once it opens.
func (r *pendingRemote) GetBlock(ctx context.Context, ref *block.BlockRef) ([]byte, bool, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, false, err
	}
	return remote.GetBlock(ctx, ref)
}

// GetStoredBlock reads the block and its refs from the backend once it opens.
func (r *pendingRemote) GetStoredBlock(ctx context.Context, ref *block.BlockRef) (*block.StoredBlock, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, err
	}
	return remote.GetStoredBlock(ctx, ref)
}

// GetStoredBlockBatch reads the blocks from the backend once it opens.
func (r *pendingRemote) GetStoredBlockBatch(ctx context.Context, refs []*block.BlockRef, fn block.StoredBlockFunc) error {
	remote, err := r.wait(ctx)
	if err != nil {
		return err
	}
	return block.GetStoredBlockBatch(ctx, remote, refs, fn)
}

// GetBlockExists checks the backend for the block once it opens.
func (r *pendingRemote) GetBlockExists(ctx context.Context, ref *block.BlockRef) (bool, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return false, err
	}
	return remote.GetBlockExists(ctx, ref)
}

// GetBlockExistsBatch checks the backend for the blocks once it opens.
func (r *pendingRemote) GetBlockExistsBatch(ctx context.Context, refs []*block.BlockRef) ([]bool, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, err
	}
	return remote.GetBlockExistsBatch(ctx, refs)
}

// RmBlock removes the block from the backend once it opens.
func (r *pendingRemote) RmBlock(ctx context.Context, ref *block.BlockRef) error {
	remote, err := r.wait(ctx)
	if err != nil {
		return err
	}
	return remote.RmBlock(ctx, ref)
}

// StatBlock stats the block on the backend once it opens.
func (r *pendingRemote) StatBlock(ctx context.Context, ref *block.BlockRef) (*block.BlockStat, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, err
	}
	return remote.StatBlock(ctx, ref)
}

// Sync syncs the backend once it opens.
func (r *pendingRemote) Sync(ctx context.Context) (bool, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return false, err
	}
	return remote.Sync(ctx)
}

// GetRoot reads the root from the backend once it opens.
func (r *pendingRemote) GetRoot(ctx context.Context, name string) (*block.BlockRef, error) {
	remote, err := r.wait(ctx)
	if err != nil {
		return nil, err
	}
	return remote.GetRoot(ctx, name)
}

// ListRoots lists the backend's roots once it opens.
func (r *pendingRemote) ListRoots(ctx context.Context, prefix string, fn func(block.NamedRoot) error) error {
	remote, err := r.wait(ctx)
	if err != nil {
		return err
	}
	return remote.ListRoots(ctx, prefix, fn)
}

// SetRoots moves the roots on the backend once it opens.
func (r *pendingRemote) SetRoots(ctx context.Context, entries []*block.PutBatchEntry, roots []block.NamedRoot) error {
	remote, err := r.wait(ctx)
	if err != nil {
		return err
	}
	return remote.SetRoots(ctx, entries, roots)
}

// _ is a type assertion.
var (
	_ block.StoreOps           = (*pendingRemote)(nil)
	_ block_store.PauseWatcher = (*pendingRemote)(nil)
	_ block.StoredBlockBatcher = (*pendingRemote)(nil)
)
