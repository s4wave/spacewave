package unixfs

import (
	"strings"
	"sync"
	"sync/atomic"
)

// pathChangeLimit bounds the path changes a PathChanges remembers. A reader
// older than the window treats its path as changed and resolves it again.
const pathChangeLimit = 64

// PathChanges records the paths in a cursor tree whose entries were removed,
// renamed, replaced or moved to another layer, so operations resolved before
// the change can tell they describe an entry that may be gone or different.
//
// Changes to unrelated paths leave operations live, so a caller can keep
// operations on one entry while it changes another. Each change advances a
// generation. Operations record the generation they were resolved at with a
// PathChangeMark and compare it on each liveness check: one atomic load when
// nothing changed, and a scan of at most pathChangeLimit recent changes under
// a leaf mutex otherwise.
type PathChanges struct {
	// gen is the generation of the latest change, stored after the change is
	// in ring.
	gen atomic.Uint64
	// mtx guards ring. It is a leaf lock.
	mtx sync.Mutex
	// ring holds the latest changes, the change of generation g at index g %
	// pathChangeLimit.
	ring [pathChangeLimit]pathChange
}

// pathChange is one recorded change.
type pathChange struct {
	// gen is the generation the change produced.
	gen uint64
	// path is the changed path.
	path string
	// entry limits the change to the entry at path; otherwise entries beneath
	// it are stale too.
	entry bool
}

// Gen returns the generation of the latest change.
func (p *PathChanges) Gen() uint64 {
	return p.gen.Load()
}

// Record records a change to the entry at each of paths and everything
// beneath it, as a removal or rename makes. Paths are slash separated and
// clean, with "" or "/" for the root.
// caller must serialize recording with other recording and with the reads of
// state that a resolved generation stands for.
func (p *PathChanges) Record(paths ...string) {
	for _, fpath := range paths {
		p.record(pathChange{path: fpath})
	}
}

// RecordEntry records a change to the entry at fpath alone, as one that moves
// it to a different backing leaves the entries beneath it as they were.
// caller must serialize recording as for Record.
func (p *PathChanges) RecordEntry(fpath string) uint64 {
	return p.record(pathChange{path: fpath, entry: true})
}

// record stores ch before publishing its generation, which it returns.
func (p *PathChanges) record(ch pathChange) uint64 {
	// Fill the ring slot, then advance the generation readers compare.
	ch.gen = p.gen.Load() + 1
	p.mtx.Lock()
	p.ring[ch.gen%pathChangeLimit] = ch
	p.mtx.Unlock()
	p.gen.Store(ch.gen)
	return ch.gen
}

// changedSince reports if a change after generation since touched fpath or an
// ancestor of it, and the generation it checked through. A window that has
// dropped a change after since reports true.
func (p *PathChanges) changedSince(since uint64, fpath string) (bool, uint64) {
	// Scan the remembered changes newer than since.
	now := p.gen.Load()
	if now-since > pathChangeLimit {
		return true, now
	}
	p.mtx.Lock()
	defer p.mtx.Unlock()
	for gen := since + 1; gen <= now; gen++ {
		ch := p.ring[gen%pathChangeLimit]
		if ch.gen != gen || ch.touches(fpath) {
			return true, now
		}
	}
	return false, now
}

// touches reports if the change makes the entry at fpath stale.
func (ch *pathChange) touches(fpath string) bool {
	if ch.entry {
		return strings.Trim(fpath, "/") == strings.Trim(ch.path, "/")
	}
	return pathWithin(fpath, ch.path)
}

// pathWithin reports if fpath is dir or lies beneath it.
func pathWithin(fpath, dir string) bool {
	// The root contains every path.
	dir = strings.TrimSuffix(dir, "/")
	if dir == "" || dir == "." {
		return true
	}
	fpath = strings.TrimPrefix(fpath, "/")
	dir = strings.TrimPrefix(dir, "/")
	return fpath == dir || strings.HasPrefix(fpath, dir+"/")
}
