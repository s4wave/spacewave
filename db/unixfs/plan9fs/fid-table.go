package plan9fs

import (
	"sync"
	"sync/atomic"
)

// FidTable is a thread-safe table of active fids.
type FidTable struct {
	// mu guards fids.
	mu sync.Mutex
	// fids holds the active fids by identifier.
	fids map[uint32]*Fid
	// qidPath is the last allocated QID path. Each fid keeps its own path, so
	// a path's cost ends with the fid that holds it.
	qidPath atomic.Uint64
}

// NewFidTable creates a new FidTable.
func NewFidTable() *FidTable {
	return &FidTable{fids: make(map[uint32]*Fid)}
}

// Get returns the fid with the given id.
func (t *FidTable) Get(id uint32) (*Fid, error) {
	// Look up the fid under the table lock.
	t.mu.Lock()
	f, ok := t.fids[id]
	t.mu.Unlock()
	if !ok {
		return nil, errBadFid
	}
	return f, nil
}

// Add adds a new fid to the table.
func (t *FidTable) Add(id uint32, f *Fid) error {
	// Register the fid unless its identifier is already in use.
	t.mu.Lock()
	defer t.mu.Unlock()
	if _, ok := t.fids[id]; ok {
		return errFidInUse
	}
	t.fids[id] = f
	return nil
}

// Remove removes and returns the fid with the given id.
func (t *FidTable) Remove(id uint32) (*Fid, error) {
	// Detach the fid under the table lock.
	t.mu.Lock()
	f, ok := t.fids[id]
	if ok {
		delete(t.fids, id)
	}
	t.mu.Unlock()
	if !ok {
		return nil, errBadFid
	}
	return f, nil
}

// ReleaseAll releases all fids and their FSHandles.
func (t *FidTable) ReleaseAll() {
	// Detach the session fids and release their filesystem handles.
	t.mu.Lock()
	fids := t.fids
	t.fids = make(map[uint32]*Fid)
	t.mu.Unlock()
	for _, f := range fids {
		f.handle.Release()
	}
}

// NewQID allocates a QID of the given kind with a path no other QID has.
func (t *FidTable) NewQID(kind uint8) QID {
	return QID{Type: kind, Version: 0, Path: t.qidPath.Add(1)}
}
