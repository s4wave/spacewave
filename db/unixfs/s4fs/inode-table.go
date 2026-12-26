package unixfs_s4fs

import (
	"container/list"
	"context"
	"io/fs"
	"sync"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// maxOpenHandles bounds the FSHandles a server keeps open for inodes no request
// is using. A handle holds its node's decoded tree, so a mount that once walked
// a large tree would otherwise keep all of it in memory.
const maxOpenHandles = 2048

// childKey identifies a child entry by parent inode and basename.
type childKey struct {
	parent uint64
	name   string
}

// inode is one path the kernel knows by ID.
type inode struct {
	// id is the inode number, constant while the entry keeps its type.
	id uint64
	// key is the entry's current location.
	key childKey
	// kind holds the file type bits of the entry.
	kind fs.FileMode
	// handle is the entry's open handle, or nil until a request needs it.
	handle *unixfs.FSHandle
	// lost counts the writes the server accepted and could not store. The kernel
	// tells every open file when it changes.
	lost uint64
	// users counts the requests using handle.
	users int
	// idle is the inode's position in inodeTable.idle while handle is open and
	// unused, or nil.
	idle *list.Element
}

// inodeTable maps the inode numbers a mount gave the kernel to paths, and keeps
// a bounded number of handles open for them. An entry looked up again keeps its
// number, so the kernel finds the pages it cached.
type inodeTable struct {
	// root is the mounted root handle, inode RootInode. The table borrows it.
	root *unixfs.FSHandle
	// limit bounds idle.
	limit int
	// mtx guards the fields below. It is never held while a handle is opened or
	// released.
	mtx sync.Mutex
	// inodes maps each number except RootInode to its inode.
	inodes map[uint64]*inode
	// children maps each location to its inode.
	children map[childKey]*inode
	// idle lists the inodes with open unused handles, most recently used first.
	idle list.List
	// next is the next inode number.
	next uint64
	// lost is the first error of a lost write since the last sync of the tree.
	lost error
}

// newInodeTable returns a table for the tree at root.
func newInodeTable(root *unixfs.FSHandle, limit int) *inodeTable {
	return &inodeTable{
		root:     root,
		limit:    limit,
		inodes:   map[uint64]*inode{},
		children: map[childKey]*inode{},
		next:     RootInode + 1,
	}
}

// open returns the handle of inode id and a function that ends its use. It
// opens the path again when the handle was closed. An unknown number returns
// ErrNotExist.
func (t *inodeTable) open(ctx context.Context, id uint64) (*unixfs.FSHandle, func(), error) {
	// Serve the root and open handles directly.
	if id == RootInode {
		return t.root, func() {}, nil
	}
	t.mtx.Lock()
	ino := t.inodes[id]
	if ino == nil {
		t.mtx.Unlock()
		return nil, nil, unixfs_errors.ErrNotExist
	}
	if h := ino.handle; h != nil && !h.CheckReleased() {
		t.useLocked(ino)
		t.mtx.Unlock()
		return h, func() { t.done(ino, h) }, nil
	}
	key := ino.key
	t.mtx.Unlock()

	// Open the entry through its parent.
	parent, done, err := t.open(ctx, key.parent)
	if err != nil {
		return nil, nil, err
	}
	h, err := parent.Lookup(ctx, key.name)
	done()
	if err != nil {
		return nil, nil, err
	}
	h = t.keep(ino, h)
	return h, func() { t.done(ino, h) }, nil
}

// register returns the inode number for the entry at key, whose handle is h.
// The table takes ownership of h and starts a use of the entry's handle, which
// the returned function ends. An entry of another file type than the one the
// number stood for gets a new number.
func (t *inodeTable) register(key childKey, kind fs.FileMode, h *unixfs.FSHandle) (uint64, func()) {
	// Find the entry's inode or give it a number, forgetting the replaced entry.
	t.mtx.Lock()
	var replaced *unixfs.FSHandle
	ino := t.children[key]
	if ino != nil && ino.kind != kind {
		replaced, ino = t.removeLocked(key), nil
	}
	if ino == nil {
		ino = &inode{id: t.next, key: key, kind: kind}
		t.next++
		t.inodes[ino.id] = ino
		t.children[key] = ino
	}
	t.mtx.Unlock()
	if replaced != nil {
		replaced.Release()
	}

	// Give it the handle.
	h = t.keep(ino, h)
	return ino.id, func() { t.done(ino, h) }
}

// keep starts a use of ino's open handle, making h that handle when it has
// none. It returns the handle in use and releases the other.
func (t *inodeTable) keep(ino *inode, h *unixfs.FSHandle) *unixfs.FSHandle {
	// Prefer a live handle another request opened first.
	t.mtx.Lock()
	drop := h
	if ino.handle == nil || ino.handle.CheckReleased() {
		drop, ino.handle = ino.handle, h
	}
	h = ino.handle
	t.useLocked(ino)
	t.mtx.Unlock()

	// Release the handle not kept.
	if drop != nil {
		drop.Release()
	}
	return h
}

// useLocked starts a use of ino's handle. The caller holds mtx.
func (t *inodeTable) useLocked(ino *inode) {
	ino.users++
	if ino.idle != nil {
		t.idle.Remove(ino.idle)
		ino.idle = nil
	}
}

// done ends a use of ino's handle h and closes the handles idle longest when
// more than limit are open. Closing a handle commits its buffered writes, and
// writeLost counts a failure.
func (t *inodeTable) done(ino *inode, h *unixfs.FSHandle) {
	// Queue the handle once no request uses it.
	t.mtx.Lock()
	ino.users--
	var drop []*unixfs.FSHandle
	if ino.users == 0 && ino.handle != nil {
		if t.inodes[ino.id] != ino {
			// The entry was removed while in use.
			drop, ino.handle = append(drop, ino.handle), nil
		} else {
			ino.idle = t.idle.PushFront(ino)
		}
	}

	// Take the handles over the limit.
	for t.idle.Len() > t.limit {
		old := t.idle.Remove(t.idle.Back()).(*inode)
		drop = append(drop, old.handle)
		old.handle, old.idle = nil, nil
	}
	t.mtx.Unlock()
	for _, h := range drop {
		h.Release()
	}
}

// writeLost counts a write the server accepted for inode id and could not store,
// also when its path is gone: a file moved outside the mount still exists without
// the write. A file the mount removed has no write to lose.
func (t *inodeTable) writeLost(id uint64, err error) {
	// Count it for the file, and keep the first error for a sync of the tree.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	ino := t.inodes[id]
	if ino == nil {
		return
	}
	ino.lost++
	if t.lost == nil {
		t.lost = err
	}
}

// lostWrites returns how many accepted writes of inode id were lost.
func (t *inodeTable) lostWrites(id uint64) uint64 {
	// A removed file has lost nothing.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	if ino := t.inodes[id]; ino != nil {
		return ino.lost
	}
	return 0
}

// takeLost returns the first error of a lost write since the last call.
func (t *inodeTable) takeLost() error {
	// Start over with the next loss.
	t.mtx.Lock()
	defer t.mtx.Unlock()
	err := t.lost
	t.lost = nil
	return err
}

// remove forgets the entry at key.
func (t *inodeTable) remove(key childKey) {
	t.mtx.Lock()
	h := t.removeLocked(key)
	t.mtx.Unlock()
	if h != nil {
		h.Release()
	}
}

// removeLocked forgets the entry at key and returns its handle for the caller to
// release, or nil when a request still uses it. The caller holds mtx.
func (t *inodeTable) removeLocked(key childKey) *unixfs.FSHandle {
	// Drop the entry's numbers.
	ino := t.children[key]
	if ino == nil {
		return nil
	}
	delete(t.children, key)
	delete(t.inodes, ino.id)
	if ino.idle == nil {
		return nil
	}

	// Take its unused handle.
	t.idle.Remove(ino.idle)
	h := ino.handle
	ino.handle, ino.idle = nil, nil
	return h
}

// rename moves the entry at from to to, replacing any entry there. The entry
// and everything below it keep their numbers.
func (t *inodeTable) rename(from, to childKey) {
	// Renaming an entry to itself keeps its inode and handle intact.
	if from == to {
		return
	}

	// Forget the replaced entry and move the renamed one.
	t.mtx.Lock()
	replaced := t.removeLocked(to)
	if ino := t.children[from]; ino != nil {
		delete(t.children, from)
		ino.key = to
		t.children[to] = ino
	}
	t.mtx.Unlock()
	if replaced != nil {
		replaced.Release()
	}
}

// close releases the open handles with release and forgets every inode. No
// request may be running.
func (t *inodeTable) close(release func(*unixfs.FSHandle)) {
	// Take every open handle.
	t.mtx.Lock()
	var drop []*unixfs.FSHandle
	for _, ino := range t.inodes {
		if ino.handle != nil {
			drop = append(drop, ino.handle)
		}
	}
	t.mtx.Unlock()

	// Release them, which commits their writes. writeLost still finds the inodes.
	for _, h := range drop {
		release(h)
	}
	t.mtx.Lock()
	defer t.mtx.Unlock()
	clear(t.inodes)
	clear(t.children)
	t.idle.Init()
}
