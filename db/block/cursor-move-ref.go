package block

// MoveRef moves the traversed reference at from to the ID to, shifting each
// reference between them one ID toward from, as moving an element of a list
// shifts the elements between. A container that keeps its elements in a list
// calls MoveRef when it moves one, so every cursor it handed out keeps
// following its own element. IDs never traversed stay so.
//
// MoveRef marks c dirty. The block at c is unchanged: the caller moves the
// element in the container's own list.
func (c *Cursor) MoveRef(from, to uint32) {
	// Ignore a missing cursor and a move to the same ID.
	if c == nil || from == to {
		return
	}

	// Protect the cursor graph while renumbering its references.
	if c.t != nil {
		c.t.mtx.Lock()
		defer c.t.mtx.Unlock()
	}

	// Shift the references between the two IDs over the one taken out.
	refs := c.pos.refHandles
	moved := refs[from]
	for id := from; id != to; {
		next := id + 1
		if to < from {
			next = id - 1
		}
		placeRef(refs, id, refs[next])
		id = next
	}

	// Put the moved reference at its new ID.
	placeRef(refs, to, moved)
	c.markDirty()
}

// placeRef puts ref at id in refs, or clears id when ref is nil.
func placeRef(refs map[uint32]*refHandle, id uint32, ref *refHandle) {
	if ref == nil {
		delete(refs, id)
		return
	}
	ref.id = id
	refs[id] = ref
}
