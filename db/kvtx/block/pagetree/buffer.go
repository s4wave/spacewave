package kvtx_block_pagetree

import (
	"bytes"
	"sync"

	"github.com/tidwall/btree"
)

// baseState is what a write buffer knows of a key's presence in the stored
// tree its writes will be applied to.
type baseState uint8

const (
	// baseUnknown is a key the buffer has not looked up.
	baseUnknown baseState = iota
	// basePresent is a key the stored tree holds.
	basePresent
	// baseAbsent is a key the stored tree lacks.
	baseAbsent
)

// pending is a buffered write to one key. It is not changed once buffered,
// apart from base and stale, so iterators share it with the buffer.
type pending struct {
	edit
	// base is whether the stored tree holds the key.
	base baseState
	// stale marks a write a later one replaced before its base was known.
	stale bool
}

// sizeDelta returns the change the write makes to the tree's key count.
func (p *pending) sizeDelta() int64 {
	switch {
	case p.base == baseAbsent && !p.del:
		return 1
	case p.base == basePresent && p.del:
		return -1
	default:
		return 0
	}
}

// writeBuffer holds a transaction's writes sorted by key until the
// transaction applies them to the tree in one pass. It keeps the last write
// to each key.
//
// One goroutine writes at a time, with no reader beside it. Any number of
// goroutines may read between writes, as the readers of a World that share
// its lock do, so a read changes nothing without mtx.
type writeBuffer struct {
	// mtx guards what a read changes: the tree's copy marker, which
	// snapshot moves, and delta, unresolved and the base of each write,
	// which a count of the keys resolves.
	mtx sync.Mutex
	// writes are the buffered writes by key.
	writes *btree.BTreeG[*pending]
	// delta is the change to the tree's key count of the writes whose base
	// is known.
	delta int64
	// unresolved are the writes whose base is not known.
	unresolved []*pending
}

// pendingLess orders buffered writes by key.
func pendingLess(a, b *pending) bool {
	return bytes.Compare(a.key, b.key) < 0
}

// len returns the number of keys with a buffered write.
func (b *writeBuffer) len() int {
	if b.writes == nil {
		return 0
	}
	return b.writes.Len()
}

// get returns the buffered write to key, or nil.
func (b *writeBuffer) get(key []byte) *pending {
	// An empty buffer holds no write.
	if b.len() == 0 {
		return nil
	}

	// Search with a probe of the call's own, which borrows key for the
	// lookup, so readers that share the buffer share no scratch state.
	probe := pending{edit: edit{entry: entry{key: key}}}
	p, _ := b.writes.Get(&probe)
	return p
}

// set buffers a write, in place of any earlier write to its key.
func (b *writeBuffer) set(p *pending) {
	// Create the tree on the first write. One transaction uses it at a time.
	if b.writes == nil {
		b.writes = btree.NewBTreeGOptions(pendingLess, btree.Options{NoLocks: true})
	}

	// A replaced write hands on what it knew of the stored tree.
	old, replaced := b.writes.Set(p)
	if replaced && old.base != baseUnknown {
		p.base = old.base
		b.delta += p.sizeDelta() - old.sizeDelta()
		return
	}
	if replaced {
		old.stale = true
	}
	b.unresolved = append(b.unresolved, p)
}

// snapshot returns a copy of the buffered writes that later writes to the
// buffer do not change, or nil for an empty buffer. The copy marks the tree
// it was taken from, so readers take theirs one at a time.
func (b *writeBuffer) snapshot() *btree.BTreeG[*pending] {
	if b.len() == 0 {
		return nil
	}
	b.mtx.Lock()
	defer b.mtx.Unlock()
	return b.writes.Copy()
}

// edits returns the buffered writes in key order.
func (b *writeBuffer) edits() []edit {
	out := make([]edit, 0, b.len())
	b.writes.Scan(func(p *pending) bool {
		out = append(out, p.edit)
		return true
	})
	return out
}

// reset drops every buffered write.
func (b *writeBuffer) reset() {
	b.writes, b.delta, b.unresolved = nil, 0, nil
}
