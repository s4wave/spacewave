package unixfs

import (
	"container/list"
	"context"
	"sync"
	"sync/atomic"
)

// fsTreePinLimit bounds the inodes a tree keeps pinned. Each pinned inode
// holds its resolved cursors and decoded node; a directory's node carries its
// entry list, so the bound caps that memory at a few hundred directories'
// worth.
const fsTreePinLimit = 128

// fsTreePins keeps the inodes that path lookups traverse resolved after the
// caller's handles to them are released, so the next lookup through them
// reuses their cursors and decoded nodes instead of fetching and decoding
// each node again.
//
// A pin is an ordinary reference to the inode, so a pinned inode follows the
// same rename, removal and change rules as one a caller holds open. The pins
// live on the root inode. They are released, least recently used first, past
// fsTreePinLimit, and all at once when the last caller handle in the tree is
// released, so releasing every caller handle still releases the tree.
type fsTreePins struct {
	// handles counts the caller handles in the tree that are not released.
	// Pin handles are not counted.
	handles atomic.Int64

	// mtx guards the fields below. Never take an inode's rmtx while holding
	// it, and never release a pin handle while holding it.
	mtx sync.Mutex
	// closed is set once handles reaches zero; a closed set pins nothing.
	closed bool
	// lru holds the pins, most recently used first.
	lru list.List
	// byInode maps an inode to its element in lru.
	byInode map[*fsInode]*list.Element
}

// fsTreePin is one pinned inode.
type fsTreePin struct {
	// inode is the inode when it was pinned.
	inode *fsInode
	// handle is the pin reference; it follows the inode across renames.
	handle *FSHandle
}

// root returns the root inode of the tree holding i.
func (i *fsInode) root() *fsInode {
	root := i
	for root.parent != nil {
		root = root.parent
	}
	return root
}

// pin keeps the inode at h resolved, or marks it most recently used when it is
// already pinned. The root inode is never pinned: its owner holds it.
// caller must NOT hold rmtx on any inode.
func (h *FSHandle) pin(ctx context.Context) {
	// Skip the root and touch an existing pin.
	inode := h.i()
	if inode.parent == nil {
		return
	}
	pins := &inode.root().pins
	if pins.touch(inode) {
		return
	}

	// Add a pin reference to the live inode.
	rel, err := inode.rmtx.Lock(ctx, true)
	if err != nil {
		return
	}
	ph, err := inode.addPinLocked()
	rel()
	if err != nil {
		return
	}

	// Record the pin and release the ones past the limit.
	for _, evicted := range pins.add(inode, ph) {
		evicted.Release()
	}
}

// touch marks the pin of inode most recently used and reports if it exists.
// A closed set reports true, so the caller adds nothing.
func (t *fsTreePins) touch(inode *fsInode) bool {
	// Move an existing pin to the front.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	if t.closed {
		return true
	}
	el, ok := t.byInode[inode]
	if ok {
		t.lru.MoveToFront(el)
	}
	return ok
}

// add records ph as the pin of inode and returns the pin handles the caller
// must release: ph itself when the set closed or a concurrent lookup pinned
// inode first, and otherwise those evicted past fsTreePinLimit.
func (t *fsTreePins) add(inode *fsInode, ph *FSHandle) []*FSHandle {
	// Hold the set for the whole update.
	t.mtx.Lock()
	defer t.mtx.Unlock()

	// Drop a pin that raced with closing or with another pin of inode.
	if t.closed {
		return []*FSHandle{ph}
	}
	if _, ok := t.byInode[inode]; ok {
		return []*FSHandle{ph}
	}

	// Insert as most recently used.
	if t.byInode == nil {
		t.byInode = make(map[*fsInode]*list.Element)
	}
	t.byInode[inode] = t.lru.PushFront(&fsTreePin{inode: inode, handle: ph})

	// Evict the least recently used pins past the limit.
	var evicted []*FSHandle
	for t.lru.Len() > fsTreePinLimit {
		p := t.lru.Remove(t.lru.Back()).(*fsTreePin)
		delete(t.byInode, p.inode)
		evicted = append(evicted, p.handle)
	}
	return evicted
}

// dropHandle uncounts a released caller handle. It returns every pin handle
// for the caller to release when that was the tree's last caller handle.
func (t *fsTreePins) dropHandle() []*FSHandle {
	// Close the set with the last caller handle.
	if t.handles.Add(-1) != 0 {
		return nil
	}
	return t.close()
}

// close stops pinning and returns every pin handle for the caller to release.
func (t *fsTreePins) close() []*FSHandle {
	// Mark the set closed and empty it.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	t.closed = true
	handles := make([]*FSHandle, 0, t.lru.Len())
	for el := t.lru.Front(); el != nil; el = el.Next() {
		handles = append(handles, el.Value.(*fsTreePin).handle)
	}
	t.lru.Init()
	t.byInode = nil
	return handles
}
