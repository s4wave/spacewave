package forge_lib_git_lazyrepo

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// Allocator materializes a writable cursor tree for a repo root on first write.
type Allocator interface {
	// AllocateWritableRepoTree materializes the repository tree for a mutation.
	AllocateWritableRepoTree(ctx context.Context, req AllocationRequest) (*AllocationResult, error)
}

type allocatedRoot struct {
	resolved ResolvedPath
	result   *AllocationResult
}

// allocationSlot is one repo's allocation, which several writers may await.
type allocationSlot struct {
	// ready closes once the fields below are set.
	ready chan struct{}
	// alloc is the writable tree, nil after an error.
	alloc *allocatedRoot
	// err is why the allocation failed.
	err error
	// canceled reports that the allocating writer's own context ended.
	canceled bool
}

type lazyTree struct {
	mtx         sync.Mutex
	resolver    *MountedRepoResolver
	allocator   Allocator
	allocations map[string]*allocationSlot
}

// FSCursor is a lazy writable Repo tree cursor.
type FSCursor struct {
	released atomic.Bool
	tree     *lazyTree
	base     unixfs.FSCursor
	parent   *FSCursor
	name     string
	path     []string

	mtx      sync.Mutex
	cbs      unixfs.FSCursorChangeCbSlice
	children map[*FSCursor]struct{}
}

// NewFSCursor wraps a canonical read-mode cursor with lazy repo allocation.
func NewFSCursor(base unixfs.FSCursor, resolver *MountedRepoResolver, allocator Allocator) (*FSCursor, error) {
	if base == nil {
		return nil, errors.New("base cursor cannot be nil")
	}
	if resolver == nil {
		return nil, errors.New("resolver cannot be nil")
	}
	if allocator == nil {
		return nil, errors.New("allocator cannot be nil")
	}
	return &FSCursor{
		tree: &lazyTree{
			resolver:    resolver,
			allocator:   allocator,
			allocations: make(map[string]*allocationSlot),
		},
		base: base,
	}, nil
}

// CheckReleased checks if the cursor was released.
func (c *FSCursor) CheckReleased() bool {
	return c == nil || c.released.Load() || c.base.CheckReleased()
}

// GetProxyCursor returns a writable cursor when this path has an allocation.
func (c *FSCursor) GetProxyCursor(ctx context.Context) (unixfs.FSCursor, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	alloc := c.lookupAllocation()
	if alloc == nil {
		return nil, nil
	}
	return c.openWritableCursor(ctx, alloc)
}

// AddChangeCb registers a cursor change callback.
func (c *FSCursor) AddChangeCb(cb unixfs.FSCursorChangeCb) {
	// Ignore absent callbacks on the lazy cursor.
	if cb == nil {
		return
	}

	// Register callbacks while the lazy cursor remains live.
	c.mtx.Lock()
	if !c.CheckReleased() {
		c.cbs = append(c.cbs, cb)
		c.mtx.Unlock()
		return
	}
	c.mtx.Unlock()

	// Notify the callback that the lazy cursor was released.
	_ = cb(&unixfs.FSCursorChange{Cursor: c, Released: true})
}

// GetCursorOps returns lazy repo cursor operations.
func (c *FSCursor) GetCursorOps(ctx context.Context) (unixfs.FSCursorOps, error) {
	if c.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	ops, err := resolveCursorOps(ctx, c.base)
	if err != nil {
		return nil, err
	}
	return &FSCursorOps{cursor: c, base: ops}, nil
}

// Release releases this cursor and its read-mode children.
func (c *FSCursor) Release() {
	// Claim the lazy cursor release once.
	if c == nil || c.released.Swap(true) {
		return
	}

	// Release the read cursor and its descendants, and let the parent forget it.
	c.releaseChildren()
	c.base.Release()
	if c.parent != nil {
		c.parent.mtx.Lock()
		delete(c.parent.children, c)
		c.parent.mtx.Unlock()
	}

	// Detach the lazy cursor callbacks under the cursor lock.
	c.mtx.Lock()
	cbs := c.cbs
	c.cbs = nil
	c.mtx.Unlock()

	// Notify the detached callbacks of cursor release.
	_ = cbs.CallCbs(&unixfs.FSCursorChange{Cursor: c, Released: true})
}

func (c *FSCursor) child(name string, base unixfs.FSCursor) *FSCursor {
	// Construct a child cursor with the extended repository path.
	pathParts := make([]string, len(c.path), len(c.path)+1)
	copy(pathParts, c.path)
	pathParts = append(pathParts, name)
	child := &FSCursor{
		tree:   c.tree,
		base:   base,
		parent: c,
		name:   name,
		path:   pathParts,
	}

	// Attach the child only while the parent cursor remains live.
	c.mtx.Lock()
	if c.CheckReleased() {
		c.mtx.Unlock()
		child.Release()
		return child
	}
	if c.children == nil {
		c.children = make(map[*FSCursor]struct{})
	}
	c.children[child] = struct{}{}
	c.mtx.Unlock()

	return child
}

// ensureWritable allocates the repo that contains the cursor's own content.
func (c *FSCursor) ensureWritable(ctx context.Context, operation string) (*allocatedRoot, error) {
	resolved, err := c.tree.resolver.ResolveCursorPath(c.path, operation)
	if err != nil {
		return nil, err
	}
	return c.allocate(ctx, operation, resolved)
}

// ensureChildWritable allocates the repo that holds the dirent called name in the
// cursor's directory. The dirent of a nested repo's root belongs to the repo
// around it.
func (c *FSCursor) ensureChildWritable(ctx context.Context, operation, name string) (*allocatedRoot, error) {
	// Find the repo that holds the child's path.
	childPath := append(slices.Clone(c.path), name)
	resolved, err := c.tree.resolver.ResolveCursorPath(childPath, operation)
	if err != nil {
		return nil, err
	}

	// Allocate it, or the cursor's own repo for the root of a nested one.
	if len(resolved.RepoRelativePath) == 0 {
		return c.ensureWritable(ctx, operation)
	}
	return c.allocate(ctx, operation, resolved)
}

// allocate returns the writable tree of the resolved repo. Concurrent callers
// share one allocation.
func (c *FSCursor) allocate(ctx context.Context, operation string, resolved ResolvedPath) (*allocatedRoot, error) {
	// Reuse an existing allocation or reserve its completion slot. A writer that
	// was cancelled while it allocated leaves the work to the next one.
	key := allocationKey(resolved)
	c.tree.mtx.Lock()
	for c.tree.allocations[key] != nil {
		slot := c.tree.allocations[key]
		c.tree.mtx.Unlock()
		select {
		case <-ctx.Done():
			return nil, context.Canceled
		case <-slot.ready:
		}
		if !slot.canceled || ctx.Err() != nil {
			return slot.alloc, slot.err
		}
		c.tree.mtx.Lock()
	}
	slot := &allocationSlot{ready: make(chan struct{})}
	c.tree.allocations[key] = slot
	c.tree.mtx.Unlock()

	// Allocate the writable repository tree and require its cursor opener.
	result, err := c.tree.allocator.AllocateWritableRepoTree(ctx, AllocationRequest{
		ResolvedPath: resolved,
		Operation:    operation,
	})
	if err == nil && (result == nil || result.OpenCursor == nil) {
		err = errors.New("allocator returned no writable cursor opener")
	}

	// Publish the allocation result and wake the waiting cursors.
	c.tree.mtx.Lock()
	if err != nil {
		delete(c.tree.allocations, key)
		slot.err, slot.canceled = err, ctx.Err() != nil
	} else {
		slot.alloc = &allocatedRoot{
			resolved: resolved,
			result:   result,
		}
	}
	c.tree.mtx.Unlock()
	close(slot.ready)
	if err != nil {
		return nil, err
	}

	// Release stale read children beneath the allocated repository root.
	rootCursor := c.findRepoRootCursor(resolved.RepoRootPath)
	if rootCursor != nil {
		rootCursor.releaseChildren()
	}

	return slot.alloc, nil
}

func (c *FSCursor) lookupAllocation() *allocatedRoot {
	// Lock the repository allocations for a consistent path lookup.
	c.tree.mtx.Lock()
	defer c.tree.mtx.Unlock()

	// Select the nearest completed allocation containing this cursor path.
	var best *allocatedRoot
	bestLen := -1
	for _, slot := range c.tree.allocations {
		// Skip allocations that have not completed successfully.
		select {
		case <-slot.ready:
		default:
			continue
		}
		alloc := slot.alloc
		if alloc == nil || slot.err != nil {
			continue
		}

		// Keep the most specific repository root containing the cursor.
		rootParts, _ := unixfs.CleanSplitValidateRelativePath(alloc.resolved.RepoRootPath)
		if !hasPathPrefix(c.path, rootParts) || len(rootParts) <= bestLen {
			continue
		}
		best = alloc
		bestLen = len(rootParts)
	}

	return best
}

func (c *FSCursor) openWritableCursor(ctx context.Context, alloc *allocatedRoot) (unixfs.FSCursor, error) {
	handle, err := c.openWritableHandle(ctx, alloc)
	if err != nil {
		return nil, err
	}
	return unixfs.NewFSHandleCursor(handle, true, nil), nil
}

func (c *FSCursor) openWritableHandle(ctx context.Context, alloc *allocatedRoot) (*unixfs.FSHandle, error) {
	// Open the allocated repository root as a writable handle.
	rootCursor, err := alloc.result.OpenCursor(ctx)
	if err != nil {
		return nil, err
	}
	rootHandle, err := unixfs.NewFSHandle(rootCursor)
	if err != nil {
		rootCursor.Release()
		return nil, err
	}

	// Resolve the cursor path relative to the allocated repository root.
	rootParts, err := unixfs.CleanSplitValidateRelativePath(alloc.resolved.RepoRootPath)
	if err != nil {
		rootHandle.Release()
		return nil, err
	}
	relPath := c.path[len(rootParts):]
	if len(relPath) == 0 {
		return rootHandle, nil
	}

	// Open the writable descendant and release the temporary root handle.
	writableHandle, _, err := rootHandle.LookupPathPts(ctx, relPath)
	rootHandle.Release()
	if err != nil {
		return nil, err
	}

	return writableHandle, nil
}

func (c *FSCursor) findRepoRootCursor(repoRootPath string) *FSCursor {
	rootParts, err := unixfs.CleanSplitValidateRelativePath(repoRootPath)
	if err != nil {
		return nil
	}
	for cur := c; cur != nil; cur = cur.parent {
		if slices.Equal(cur.path, rootParts) {
			return cur
		}
	}
	return nil
}

func (c *FSCursor) releaseChildren() {
	// Detach the read children under the cursor lock.
	c.mtx.Lock()
	children := c.children
	c.children = nil
	c.mtx.Unlock()

	// Release each detached read child.
	for child := range children {
		child.Release()
	}
}

func resolveCursorOps(ctx context.Context, cursor unixfs.FSCursor) (unixfs.FSCursorOps, error) {
	for range 100 {
		if cursor.CheckReleased() {
			return nil, unixfs_errors.ErrReleased
		}
		proxy, err := cursor.GetProxyCursor(ctx)
		if err != nil {
			return nil, err
		}
		if proxy != nil {
			cursor = proxy
			continue
		}
		ops, err := cursor.GetCursorOps(ctx)
		if err != nil {
			return nil, err
		}
		if ops == nil {
			return nil, unixfs_errors.ErrNotExist
		}
		return ops, nil
	}
	return nil, unixfs_errors.ErrInodeUnresolvable
}

var _ unixfs.FSCursor = (*FSCursor)(nil)
