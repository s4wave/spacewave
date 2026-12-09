package forge_sandbox_checkpoint

import (
	"context"
	"sync"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_overlay "github.com/s4wave/spacewave/db/unixfs/overlay"
)

// OverlayCheckpoint manages a Hydra-backed copy-on-write UnixFS overlay whose
// writable upper layer can be frozen in O(1) without walking the base tree.
//
// Calling FreezeUpperOverlay snapshots the current upper root BlockRef, turns
// that frozen layer into a read-only lower layer, and mounts a fresh empty
// writable upper layer above it so continuing writes never mutate the frozen
// checkpoint.
type OverlayCheckpoint struct {
	mtx            sync.Mutex
	ctx            context.Context
	bucketTemplate *bucket_lookup.Cursor
	lower          unixfs.FSCursor
	upper          *unixfs_block_fs.FS
	upperCursor    *bucket_lookup.Cursor
	overlay        *unixfs_overlay.OverlayFSCursor
	released       bool
}

// NewOverlayCheckpoint constructs a new CoW overlay over an optional read-only
// baseLower cursor using bucketTemplate to allocate its Hydra-backed writable
// upper layer.
//
// The caller retains ownership of baseLower and bucketTemplate; releasing the
// returned OverlayCheckpoint will not release either input cursor.
func NewOverlayCheckpoint(
	ctx context.Context,
	baseLower unixfs.FSCursor,
	bucketTemplate *bucket_lookup.Cursor,
) (*OverlayCheckpoint, error) {
	// Require a bucket cursor template for Hydra-backed upper writes.
	if bucketTemplate == nil {
		return nil, errors.New("sandbox checkpoint: bucket cursor template is required")
	}

	// Allocate a fresh empty writable upper UnixFS tree in Hydra.
	upperFS, upperCursor, err := newEmptyWritableFS(ctx, bucketTemplate)
	if err != nil {
		return nil, err
	}

	// Wrap any caller-owned base lower cursor so releasing this overlay does
	// not release a shared base cursor used by sibling branches.
	var lower unixfs.FSCursor
	if baseLower != nil {
		lower = &nonOwningFSCursor{inner: baseLower}
	}
	overlay := unixfs_overlay.NewOverlayFSCursor(lower, upperFS)
	return &OverlayCheckpoint{
		ctx:            ctx,
		bucketTemplate: bucketTemplate,
		lower:          lower,
		upper:          upperFS,
		upperCursor:    upperCursor,
		overlay:        overlay,
	}, nil
}

// RestoreOverlay mounts an immutable frozen overlayRootRef as a read-only
// layer over baseLower and attaches a fresh empty writable upper layer for
// isolated mutations in a new branch.
//
// Multiple concurrent branches restored from the same overlayRootRef share the
// immutable blocks read-only and never mutate overlayRootRef or each other.
func RestoreOverlay(
	ctx context.Context,
	baseLower unixfs.FSCursor,
	bucketTemplate *bucket_lookup.Cursor,
	overlayRootRef *block.BlockRef,
) (*OverlayCheckpoint, error) {
	// Validate the bucket template and frozen overlay root reference.
	if bucketTemplate == nil {
		return nil, errors.New("sandbox checkpoint: bucket cursor template is required")
	}
	if overlayRootRef == nil || overlayRootRef.GetEmpty() {
		return nil, errors.Wrap(ErrCheckpointInvalid, "overlay_root_ref is required")
	}

	// Open the frozen overlay root as a read-only Hydra UnixFS layer.
	frozenFS := newReadOnlyFSAtRef(ctx, bucketTemplate, overlayRootRef)

	// Layer the frozen snapshot over the borrowed base lower cursor when set.
	var combinedLower unixfs.FSCursor
	if baseLower != nil {
		combinedLower = unixfs_overlay.NewOverlayFSCursor(&nonOwningFSCursor{inner: baseLower}, frozenFS)
	} else {
		combinedLower = frozenFS
	}

	// Allocate a fresh empty writable upper layer for this restored branch.
	upperFS, upperCursor, err := newEmptyWritableFS(ctx, bucketTemplate)
	if err != nil {
		combinedLower.Release()
		return nil, err
	}

	// Compose the active writable overlay for the restored branch.
	overlay := unixfs_overlay.NewOverlayFSCursor(combinedLower, upperFS)
	return &OverlayCheckpoint{
		ctx:            ctx,
		bucketTemplate: bucketTemplate,
		lower:          combinedLower,
		upper:          upperFS,
		upperCursor:    upperCursor,
		overlay:        overlay,
	}, nil
}

// Cursor returns the active OverlayFSCursor for reading and writing files.
func (o *OverlayCheckpoint) Cursor() *unixfs_overlay.OverlayFSCursor {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	if o.released {
		return nil
	}
	return o.overlay
}

// UpperRootRef returns the current Hydra root BlockRef of the writable upper
// layer in O(1) without freezing or walking the tree.
func (o *OverlayCheckpoint) UpperRootRef() (*block.BlockRef, error) {
	o.mtx.Lock()
	defer o.mtx.Unlock()
	if o.released || o.upperCursor == nil {
		return nil, ErrOverlayReleased
	}
	return o.upperCursor.GetRef().GetRootRef().Clone(), nil
}

// FreezeUpperOverlay captures the writable upper layer's root BlockRef in O(1)
// with zero base-tree walk, converts that frozen layer into a read-only lower
// layer, and mounts a fresh empty writable upper layer above it so subsequent
// writes never mutate the returned checkpoint root.
func (o *OverlayCheckpoint) FreezeUpperOverlay(ctx context.Context) (*block.BlockRef, error) {
	// Lock the overlay while capturing the current upper root reference.
	o.mtx.Lock()
	defer o.mtx.Unlock()
	if o.released || o.upper == nil || o.upperCursor == nil {
		return nil, ErrOverlayReleased
	}

	// Capture the current Hydra root BlockRef in O(1) and sync its block store.
	frozenRef := o.upperCursor.GetRef().GetRootRef().Clone()
	if frozenRef == nil || frozenRef.GetEmpty() {
		return nil, errors.Wrap(ErrCheckpointInvalid, "upper overlay root ref is empty")
	}
	if store := o.upperCursor.GetBlockStore(); store != nil {
		if _, err := store.Sync(ctx); err != nil {
			return nil, errors.Wrap(err, "sync upper overlay block store")
		}
	}

	// Allocate the fresh empty writable upper layer before mutating live state.
	newUpper, newUpperCursor, err := newEmptyWritableFS(o.ctx, o.bucketTemplate)
	if err != nil {
		return nil, err
	}

	// Mount the frozen root read-only over the existing lower stack.
	frozenRO := newReadOnlyFSAtRef(o.ctx, o.bucketTemplate, frozenRef)
	var newLower unixfs.FSCursor
	if o.lower != nil {
		newLower = unixfs_overlay.NewOverlayFSCursor(o.lower, frozenRO)
	} else {
		newLower = frozenRO
	}

	// Swap in the new overlay stack and release the previous writable upper handle.
	oldUpper := o.upper
	o.lower = newLower
	o.upper = newUpper
	o.upperCursor = newUpperCursor
	o.overlay = unixfs_overlay.NewOverlayFSCursor(newLower, newUpper)
	oldUpper.Release()
	return frozenRef, nil
}

// Release releases the active overlay and its owned Hydra filesystem cursors.
func (o *OverlayCheckpoint) Release() {
	// Guard against duplicate release under the overlay mutex.
	o.mtx.Lock()
	if o.released {
		o.mtx.Unlock()
		return
	}
	o.released = true

	// Detach live cursor references before dropping the mutex.
	overlay := o.overlay
	o.overlay = nil
	o.lower = nil
	o.upper = nil
	o.upperCursor = nil
	o.mtx.Unlock()

	// Release the detached overlay outside the mutex.
	if overlay != nil {
		overlay.Release()
	}
}

// newEmptyWritableFS creates an empty Hydra-backed directory tree and wraps it
// in a writable unixfs_block_fs.FS, returning both the FS and its bucket cursor.
func newEmptyWritableFS(ctx context.Context, template *bucket_lookup.Cursor) (*unixfs_block_fs.FS, *bucket_lookup.Cursor, error) {
	// Clone the bucket cursor so this writable layer has an independent root ref.
	oc := template.Clone()
	oc.SetRootRef(nil)

	// Initialize an empty UnixFS directory root block in Hydra.
	btx, bcs := oc.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	if _, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY); err != nil {
		oc.Release()
		return nil, nil, errors.Wrap(err, "initialize empty upper directory tree")
	}

	// Flush the empty root directory block and bind the writable FS to it.
	rootRef, _, err := btx.Write(ctx, true)
	if err != nil {
		oc.Release()
		return nil, nil, errors.Wrap(err, "write empty upper directory root")
	}
	oc.SetRootRef(rootRef)
	return unixfs_block_fs.NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc), oc, nil
}

// newReadOnlyFSAtRef opens an immutable Hydra-backed UnixFS directory tree at
// rootRef with a nil writer so writes are rejected.
func newReadOnlyFSAtRef(
	ctx context.Context,
	template *bucket_lookup.Cursor,
	rootRef *block.BlockRef,
) *unixfs_block_fs.FS {
	oc := template.Clone()
	oc.SetRootRef(rootRef.Clone())
	return unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, oc, nil)
}

// nonOwningFSCursor borrows an immutable lower unixfs.FSCursor without
// forwarding Release to it, allowing concurrent restored branches to share one
// read-only base cursor safely.
type nonOwningFSCursor struct {
	inner unixfs.FSCursor
}

// CheckReleased delegates release status to the borrowed cursor.
func (c *nonOwningFSCursor) CheckReleased() bool {
	return c.inner == nil || c.inner.CheckReleased()
}

// GetProxyCursor delegates proxy resolution to the borrowed cursor.
func (c *nonOwningFSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	return c.inner.GetProxyCursor(ctx)
}

// AddChangeCb delegates change subscriptions to the borrowed cursor.
func (c *nonOwningFSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {
	c.inner.AddChangeCb(cb)
}

// GetCursorOps delegates cursor operations to the borrowed cursor.
func (c *nonOwningFSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	return c.inner.GetCursorOps(ctx)
}

// Release is a no-op because the caller owns the underlying cursor.
func (c *nonOwningFSCursor) Release() {}

var _ unixfs.FSCursor = (*nonOwningFSCursor)(nil)
