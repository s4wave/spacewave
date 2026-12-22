package kvtx_block_pagetree

import (
	"bytes"
	"context"
	"slices"
	"sync"

	"github.com/s4wave/spacewave/db/block/blob"
)

// pageRef names a written page by its first key and its encoded reference:
// the entry the page has in the level above.
type pageRef struct {
	// key is the page's first key.
	key []byte
	// ref is the page's encoded reference.
	ref []byte
}

// levelBuilder cuts the sorted entries of one level into pages and writes
// each page once. Every write path builds its pages here, so a run of entries
// gives the same pages however it reached the tree.
//
// The builder keeps the last page the chunker ended unwritten until the next
// page ends or the level does, because a short last page joins it.
type levelBuilder struct {
	// t stores the pages and the values they spill.
	t *Tx
	// chunk decides where the open page ends.
	chunk chunker
	// builderBuffers hold the open page and the page before it.
	*builderBuffers
	// pages is the number of pages written.
	pages int
	// emit receives each written page.
	emit func(ctx context.Context, page pageRef) error
}

// builderBuffers hold the entries of the pages a levelBuilder has not written.
// Builders take them in turn, since a small commit builds each level of each
// tree from a page or two. A written page copies what it keeps from them.
type builderBuffers struct {
	// entries are the open page's entries, and keys holds their key bytes.
	entries []entry
	keys    []byte
	// held are the entries of the last page the chunker ended, and heldKeys
	// holds their key bytes.
	held     []entry
	heldKeys []byte
}

// builderBufferPool holds the buffers of finished builders.
var builderBufferPool = sync.Pool{New: func() any { return &builderBuffers{} }}

// maxPooledKeys bounds the key bytes that pooled buffers keep, which one long
// key would otherwise hold for the life of the process.
const maxPooledKeys = 64 << 10

// newLevelBuilder returns a builder of the pages of a level, which passes
// each page it writes to emit. A caller that is done with it calls free.
func newLevelBuilder(t *Tx, level uint8, emit func(ctx context.Context, page pageRef) error) *levelBuilder {
	return &levelBuilder{
		t:              t,
		chunk:          newChunker(level, t.root.GetValueSize()),
		builderBuffers: builderBufferPool.Get().(*builderBuffers), //nolint:forcetypeassert // the pool holds only this type
		emit:           emit,
	}
}

// free returns the builder's buffers for another builder to use. The builder
// must not be used again.
func (b *levelBuilder) free() {
	// Leave buffers that grew past the bound to the collector.
	buf := b.builderBuffers
	b.builderBuffers = nil
	if cap(buf.keys) > maxPooledKeys || cap(buf.heldKeys) > maxPooledKeys {
		return
	}

	// Drop the payloads the entries refer to, and keep only the room.
	clear(buf.entries[:cap(buf.entries)])
	clear(buf.held[:cap(buf.held)])
	buf.entries, buf.held = buf.entries[:0], buf.held[:0]
	buf.keys, buf.heldKeys = buf.keys[:0], buf.heldKeys[:0]
	builderBufferPool.Put(buf)
}

// open reports whether the builder holds entries of a page the chunker has
// not ended.
func (b *levelBuilder) open() bool {
	return len(b.entries) != 0
}

// holding reports whether the builder holds an ended page it has not written.
func (b *levelBuilder) holding() bool {
	return len(b.held) != 0
}

// short reports whether the open page is below the least size of a page.
func (b *levelBuilder) short() bool {
	return b.open() && b.chunk.low() < PageMinSize
}

// add appends an entry, which must follow every entry added before, and ends
// the open page when the chunker says so. The builder copies key and keeps
// payload, which must not change until the page is written.
func (b *levelBuilder) add(ctx context.Context, key []byte, kind valueKind, payload []byte) error {
	// Ask the chunker whether the page ends after this key.
	var prev []byte
	if n := len(b.entries); n != 0 {
		prev = b.entries[n-1].key
	}
	ends := b.chunk.add(key, prev)

	// Hold the entry under its own copy of the key.
	start := len(b.keys)
	b.keys = append(b.keys, key...)
	b.entries = append(b.entries, entry{key: b.keys[start:len(b.keys):len(b.keys)], kind: kind, payload: payload})
	if !ends {
		return nil
	}

	// Write the page ended before this one and hold this one in its place.
	if err := b.release(ctx); err != nil {
		return err
	}
	b.held, b.entries = b.entries, b.held[:0]
	b.heldKeys, b.keys = b.keys, b.heldKeys[:0]
	b.chunk.reset()
	return nil
}

// hold makes a stored page the held page, as if the builder had just ended
// it. A merge uses it to offer the page before a short last page for a join.
func (b *levelBuilder) hold(page *Page) {
	var key []byte
	for i := range page.index {
		key = page.nextKey(key, i)
		start := len(b.heldKeys)
		b.heldKeys = append(b.heldKeys, key...)
		b.held = append(b.held, entry{key: b.heldKeys[start:len(b.heldKeys):len(b.heldKeys)], kind: page.kind(i), payload: page.payload(i)})
	}
}

// release writes the held page, if any. A caller releases it once a page is
// known to follow it in the level.
func (b *levelBuilder) release(ctx context.Context) error {
	if len(b.held) == 0 {
		return nil
	}
	err := b.write(ctx, b.held)
	b.held, b.heldKeys = b.held[:0], b.heldKeys[:0]
	return err
}

// flush ends the level: it writes the held page and the open page. An open
// page below the least size joins the held page when the two fit in one
// page, so only a level's sole page, or a last page whose neighbour is full,
// is short.
func (b *levelBuilder) flush(ctx context.Context) error {
	// Join a short last page to the page before it.
	if b.holding() && b.short() {
		joined := append(b.held[:len(b.held):len(b.held)], b.entries...)
		if c := b.chunk.measure(joined); c.nominal() <= PageMaxSize {
			b.held, b.entries = joined, b.entries[:0]
		}
	}

	// Write the held page and then the open one.
	if err := b.release(ctx); err != nil {
		return err
	}
	var err error
	if b.open() {
		err = b.write(ctx, b.entries)
	}
	b.entries, b.keys = b.entries[:0], b.keys[:0]
	b.chunk.reset()
	return err
}

// write encodes and stores one page of entries and passes it to emit.
func (b *levelBuilder) write(ctx context.Context, entries []entry) error {
	// Fit a leaf into the page bound by spilling its longest values.
	level := b.chunk.level
	size := pageFixedSize + b.chunk.measure(entries).keySize
	if level == 0 {
		if err := b.settleSpills(ctx, entries, size); err != nil {
			return err
		}
	}
	for i := range entries {
		size += entries[i].valueSize()
	}

	// Encode and store the page.
	w := newPageWriter(level, size, len(entries))
	for i := range entries {
		e := &entries[i]
		w.add(e.key, e.kind, e.payload)
	}
	ref, err := b.t.writeBlock(ctx, w.finish())
	if err != nil {
		return err
	}

	// Hand the page to the level above.
	b.pages++
	return b.emit(ctx, pageRef{key: bytes.Clone(entries[0].key), ref: appendRef(nil, ref)})
}

// settleSpills makes a leaf's inline and spilled values the ones its entries
// determine, where keySize is the page's size without its values. A
// page that fits with every value inline spills none. Any other page spills
// values longer than spillFloor, longest first and lowest key first among
// equals, until it fits. A value already spilled keeps its block, and one
// that must return inline is read back.
func (b *levelBuilder) settleSpills(ctx context.Context, entries []entry, keySize int) error {
	// Size the page with every byte value inline, and list the values that
	// may spill.
	size := keySize
	var spillable []int
	for i := range entries {
		e := &entries[i]
		n, isBytes := e.inlineLen()
		if !isBytes {
			size += e.valueSize()
			continue
		}
		size += valueSize(n)
		if n > spillFloor {
			spillable = append(spillable, i)
		}
	}

	// Order the candidates longest first. The sort is stable, so equal
	// lengths stay in key order.
	if size > PageMaxSize {
		slices.SortStableFunc(spillable, func(x, y int) int {
			nx, _ := entries[x].inlineLen()
			ny, _ := entries[y].inlineLen()
			return ny - nx
		})
	}

	// Spill candidates until the page fits, and return the rest inline.
	for _, i := range spillable {
		e := &entries[i]
		n, _ := e.inlineLen()
		if size <= PageMaxSize {
			if err := b.unspill(ctx, e); err != nil {
				return err
			}
			continue
		}
		if err := b.spill(ctx, e); err != nil {
			return err
		}
		size -= valueSize(n) - e.valueSize()
	}
	return nil
}

// spill moves an inline value to a raw Blob block. A spilled entry stays.
func (b *levelBuilder) spill(ctx context.Context, e *entry) error {
	// A value already outside the page keeps its block.
	if e.kind != kindInline {
		return nil
	}

	// Store the bytes as a raw Blob and keep its length and reference.
	ref, err := b.t.writeBlock(ctx, blob.NewRawBlob(e.payload))
	if err != nil {
		return err
	}
	e.kind, e.payload = kindSpilled, appendSpilled(nil, len(e.payload), ref)
	return nil
}

// unspill reads a spilled value back inline. An inline entry stays.
func (b *levelBuilder) unspill(ctx context.Context, e *entry) error {
	// Only a spilled value returns inline.
	if e.kind != kindSpilled {
		return nil
	}

	// Read the bytes back from the value's Blob.
	value, err := b.t.readValue(ctx, valueAt{kind: e.kind, payload: e.payload})
	if err != nil {
		return err
	}
	e.kind, e.payload = kindInline, value
	return nil
}

// treeBuilder builds a tree from the sorted entries of one level. Each level
// feeds the pages it writes to the level above as that level's entries, so
// the builder holds one open page per level.
type treeBuilder struct {
	// t stores the pages.
	t *Tx
	// base is the level of the entries added to the builder.
	base uint8
	// levels are the builders of base and each level above it that has
	// received an entry.
	levels []*levelBuilder
	// last is the last page each level wrote.
	last []pageRef
}

// newTreeBuilder returns a builder of the levels from base up.
func newTreeBuilder(t *Tx, base uint8) *treeBuilder {
	return &treeBuilder{t: t, base: base}
}

// add appends an entry of the base level, which must follow every entry
// added before.
func (tb *treeBuilder) add(ctx context.Context, key []byte, kind valueKind, payload []byte) error {
	return tb.level(0).add(ctx, key, kind, payload)
}

// level returns the builder of level base+i, creating it on first use.
func (tb *treeBuilder) level(i int) *levelBuilder {
	// A level that already has a builder keeps it.
	if i < len(tb.levels) {
		return tb.levels[i]
	}

	// A new level hands each page it closes to the level above as a child
	// entry, and records it as the level's last page.
	tb.last = append(tb.last, pageRef{})
	level := tb.base + uint8(i) //nolint:gosec // a level halves the page count below it
	tb.levels = append(tb.levels, newLevelBuilder(tb.t, level, func(ctx context.Context, page pageRef) error {
		tb.last[i] = page
		return tb.level(i+1).add(ctx, page.key, kindChild, page.ref)
	}))
	return tb.levels[i]
}

// finish ends every level and returns the top page with the tree's height:
// the page of the first level that fits in one page. It returns a height of
// zero when no entry was added. The builder must not be used again.
func (tb *treeBuilder) finish(ctx context.Context) (pageRef, uint32, error) {
	// Return every level's buffers once the levels end.
	defer func() {
		for _, lb := range tb.levels {
			lb.free()
		}
		tb.levels = nil
	}()

	// End the levels from the base up.
	for i := 0; i < len(tb.levels); i++ {
		// End the level, which hands its last page to the level above.
		lb := tb.levels[i]
		if err := lb.flush(ctx); err != nil {
			return pageRef{}, 0, err
		}

		// A level of one page is the top. The entry it left in the level
		// above is dropped with that level's builder.
		if lb.pages == 1 {
			return tb.last[i], uint32(tb.base) + uint32(i) + 1, nil
		}
	}
	return pageRef{}, 0, nil
}
