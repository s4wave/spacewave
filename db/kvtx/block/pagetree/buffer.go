package kvtx_block_pagetree

import (
	"bytes"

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
type writeBuffer struct {
	// writes are the buffered writes by key.
	writes *btree.BTreeG[*pending]
	// delta is the change to the tree's key count of the writes whose base
	// is known.
	delta int64
	// unresolved are the writes whose base is not known.
	unresolved []*pending
	// probe is the lookup key of get.
	probe pending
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

	// Search with the reusable probe, which borrows key for the lookup.
	b.probe.key = key
	p, _ := b.writes.Get(&b.probe)
	b.probe.key = nil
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
// buffer do not change, or nil for an empty buffer.
func (b *writeBuffer) snapshot() *btree.BTreeG[*pending] {
	if b.len() == 0 {
		return nil
	}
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
	*b = writeBuffer{}
}
