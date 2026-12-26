package unixfs_git

import (
	"container/list"
	"slices"
	"sync"
	"sync/atomic"

	hydra_git "github.com/s4wave/spacewave/db/git"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// dotGitContentCacheLimit bounds the rendered file content one read-only
// projection retains. Loose objects are compressed as they are rendered, so a
// kernel reading a file in pages would otherwise compress it once per page.
const dotGitContentCacheLimit = 32 << 20

// dotGitProjection is the state every cursor of one .git tree shares.
type dotGitProjection struct {
	// writable accepts writes through the tree.
	writable bool
	// changeSource invalidates every cursor of the tree.
	changeSource DotGitFSCursorChangeSource
	// writeState holds staged files. Nil for a read-only tree.
	writeState *dotGitWriteState
	// worktree supplies the per-worktree files. Nil for a bare repository.
	worktree *DotGitWorktree

	// mtx guards the fields below. A Git store is not safe for concurrent
	// use, while a mounted tree serves concurrent requests.
	mtx sync.Mutex
	// tx reads and writes the repository.
	tx hydra_git.Tx
	// closed is set when the root cursor releases tx.
	closed atomic.Bool
	// cache retains rendered content. Nil for a writable tree.
	cache *dotGitContentCache
}

// withTx calls cb with exclusive use of the repository transaction. cb must
// not release a cursor of the tree.
func (p *dotGitProjection) withTx(cb func(tx hydra_git.Tx) error) error {
	// Wait for the active call.
	p.mtx.Lock()
	defer p.mtx.Unlock()

	// Refuse a transaction the root cursor already released.
	if p.closed.Load() {
		return unixfs_errors.ErrReleased
	}
	return cb(p.tx)
}

// render returns the file at path, which renderFn renders from the repository
// unless the content cache retains it.
func (p *dotGitProjection) render(path string, renderFn func(tx hydra_git.Tx) ([]byte, error)) ([]byte, error) {
	var content []byte
	err := p.withTx(func(tx hydra_git.Tx) error {
		// Reuse the retained content.
		cached, ok := p.cache.get(path)
		if ok {
			content = cached
			return nil
		}

		// Render and retain the content.
		var err error
		content, err = renderFn(tx)
		if err != nil {
			return err
		}
		p.cache.put(path, content)
		return nil
	})
	return content, err
}

// isClosed reports whether the root cursor has closed the shared projection.
func (p *dotGitProjection) isClosed() bool {
	return p.closed.Load()
}

// close waits for the active transaction call and rejects later calls.
func (p *dotGitProjection) close() {
	p.mtx.Lock()
	defer p.mtx.Unlock()
	p.closed.Store(true)
	p.cache = nil
}

// dotGitContentCache is an LRU cache of rendered file content by path.
type dotGitContentCache struct {
	// size is the total length of the retained content.
	size int
	// recent orders *dotGitContentEntry values from newest to oldest.
	recent *list.List
	// byPath locates the element of each retained path.
	byPath map[string]*list.Element
}

// dotGitContentEntry is one retained file.
type dotGitContentEntry struct {
	// path is the slash-separated path beneath .git.
	path string
	// content is the rendered file. Readers must not modify it.
	content []byte
}

// newDotGitContentCache builds an empty content cache.
func newDotGitContentCache() *dotGitContentCache {
	return &dotGitContentCache{recent: list.New(), byPath: make(map[string]*list.Element)}
}

// get returns the retained content of path. A nil cache retains nothing.
func (c *dotGitContentCache) get(path string) ([]byte, bool) {
	// Find the retained file.
	if c == nil {
		return nil, false
	}
	elem, ok := c.byPath[path]
	if !ok {
		return nil, false
	}

	// Mark it as the newest.
	c.recent.MoveToFront(elem)
	return elem.Value.(*dotGitContentEntry).content, true
}

// put retains content and evicts the oldest files past the size limit. The
// newest file stays even when it alone exceeds the limit, so reading a large
// object page by page renders it once.
func (c *dotGitContentCache) put(path string, content []byte) {
	// Skip a disabled cache and a path that is already retained.
	if c == nil || c.byPath[path] != nil {
		return
	}

	// Retain the content as the newest file.
	c.byPath[path] = c.recent.PushFront(&dotGitContentEntry{path: path, content: slices.Clip(content)})
	c.size += len(content)

	// Evict the oldest files until the rest fit.
	for c.size > dotGitContentCacheLimit && c.recent.Len() > 1 {
		old := c.recent.Remove(c.recent.Back()).(*dotGitContentEntry)
		delete(c.byPath, old.path)
		c.size -= len(old.content)
	}
}
