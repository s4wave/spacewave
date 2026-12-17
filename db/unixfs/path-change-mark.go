package unixfs

import "sync/atomic"

// PathChangeMark is the generation an operation resolved its path at.
type PathChangeMark struct {
	// since advances past changes to unrelated paths as checks find them.
	since atomic.Uint64
}

// Set records gen, read from changes while the resolved state was current.
func (m *PathChangeMark) Set(gen uint64) {
	m.since.Store(gen)
}

// Changed reports if changes holds a change that makes the entry at fpath
// stale after the marked generation. Once it reports true it keeps reporting
// true.
func (m *PathChangeMark) Changed(changes *PathChanges, fpath string) bool {
	// Compare generations, then scan the changes since the mark.
	since := m.since.Load()
	if since == changes.Gen() {
		return false
	}
	changed, now := changes.changedSince(since, fpath)
	if changed {
		return true
	}
	m.since.CompareAndSwap(since, now)
	return false
}
