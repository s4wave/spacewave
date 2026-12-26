package block

// handle contains working state for a block.
type handle struct {
	// parents are the traversed references targeting this position.
	parents []*refHandle
	// ref is the base block reference, or nil before assignment.
	ref *BlockRef
	// isSubBlock indicates if the handle contains a sub-block.
	isSubBlock bool
	// refHandles indexes traversed outgoing references by their field IDs.
	refHandles refHandleTable
	// dirty indicates the block has been changed.
	dirty bool
	// moved indicates only the parents changed. The block still matches ref,
	// so writes reuse ref instead of encoding the block again.
	moved bool

	// blk is the decoded block or sub-block pointer, when known.
	blk any
	// shared marks blk as a decoded-block cache instance that other
	// transactions may hold. Call ownBlock before changing blk in place.
	shared bool
	// blkPreWrite transforms the decoded block before writing.
	blkPreWrite func(b any) error
}

// Clone clones the handle object.
// The traversed references are cleared, and the decoded block is shared.
func (h *handle) Clone() *handle {
	return &handle{
		ref:         h.ref.Clone(),
		isSubBlock:  h.isSubBlock,
		dirty:       h.dirty,
		moved:       h.moved,
		blk:         h.blk,
		shared:      h.shared,
		blkPreWrite: h.blkPreWrite,
	}
}

// ownBlock replaces a shared decoded block with a private clone, so the
// position may change it in place.
func (h *handle) ownBlock() error {
	// A private block may already change in place.
	if !h.shared {
		return nil
	}

	// Replace the shared instance with its clone.
	blk, err := CloneBlock(h.blk)
	if err != nil {
		return err
	}
	h.blk, h.shared = blk, false
	return nil
}

// refHandle is a block ref handle.
type refHandle struct {
	// id is the reference field identifier assigned by the block type.
	id uint32
	// src is the referencing block handle.
	src *handle
	// target is the referenced block handle.
	target *handle
}

// addParent adds a parent removing any existing parents from the source.
// The edge must target h.
func (h *handle) addParent(rh *refHandle) {
	// Replace the existing relation from this source before attaching its edge.
	h.removeParent(rh.src)
	h.parents = append(h.parents, rh)
}

// removeParent removes parent references with oh as the source.
func (h *handle) removeParent(oh *handle) []*refHandle {
	// The source's outgoing references can disprove membership without scanning
	// a heavily shared target. Cursor mutations retain both ends until removal.
	if oh != nil && oh.refHandles.len() < len(h.parents) {
		found := false
		oh.refHandles.forEach(func(_ uint32, ref *refHandle) bool {
			if ref.target == h {
				found = true
				return false
			}
			return true
		})
		if !found {
			return nil
		}
	}

	// Remove matching incoming edges without retaining their backing pointers.
	var removed []*refHandle
	for i := 0; i < len(h.parents); i++ {
		parent := h.parents[i]
		if parent.src == oh {
			removed = append(removed, parent)
			h.parents[i] = h.parents[len(h.parents)-1]
			h.parents[len(h.parents)-1] = nil
			h.parents = h.parents[:len(h.parents)-1]
			i--
		}
	}
	return removed
}

// denseRefCap bounds field IDs kept in the dense slice of refHandleTable.
const denseRefCap = 1 << 16

// refHandleTable indexes traversed outgoing references by field ID. Small
// sequential IDs live in a dense slice so MoveRef shifts them with copy; larger
// IDs fall back to a sparse map.
type refHandleTable struct {
	dense  []*refHandle
	sparse map[uint32]*refHandle
	count  int
}

func (t *refHandleTable) len() int {
	return t.count
}

const denseMinCap = 32

// canGrowDense reports whether growing t.dense to hold id stays occupancy-aware
// (always allowing IDs within denseMinCap or existing capacity, and capping
// sparse jumps at twice the live count plus denseMinCap).
func (t *refHandleTable) canGrowDense(id uint32) bool {
	if id >= denseRefCap {
		return false
	}
	limit := max(cap(t.dense)-1, t.count*2+denseMinCap)
	return int(id) <= limit
}

// growDense extends t.dense to at least need slots and migrates any sparse
// entries that now fall inside the dense range.
func (t *refHandleTable) growDense(need int) {
	oldLen := len(t.dense)
	if need <= cap(t.dense) {
		t.dense = t.dense[:need]
	} else {
		newCap := max(need, len(t.dense)*2, 4)
		newCap = min(newCap, denseRefCap)
		next := make([]*refHandle, need, newCap)
		copy(next, t.dense)
		t.dense = next
	}
	// Migrate only the newly covered [oldLen, len(t.dense)) IDs in O(newLen-oldLen).
	if len(t.sparse) > 0 {
		for i := oldLen; i < len(t.dense); i++ {
			sid := uint32(i) //nolint:gosec
			if srh, ok := t.sparse[sid]; ok {
				t.dense[i] = srh
				delete(t.sparse, sid)
			}
		}
	}
}

func (t *refHandleTable) get(id uint32) *refHandle {
	if uint64(id) < uint64(len(t.dense)) {
		return t.dense[id]
	}
	if t.sparse != nil {
		return t.sparse[id]
	}
	return nil
}

func (t *refHandleTable) set(id uint32, rh *refHandle) {
	// Clear the entry when rh is nil.
	if rh == nil {
		t.delete(id)
		return
	}

	// Store dense or occupancy-qualified IDs in the dense slice, comparing as
	// unsigned before converting to int so high uint32 IDs stay safe on 32-bit.
	if uint64(id) < uint64(len(t.dense)) {
		if t.dense[id] == nil {
			t.count++
		}
		t.dense[id] = rh
		return
	}
	if t.canGrowDense(id) {
		i := int(id)
		t.growDense(i + 1)
		if t.dense[i] == nil {
			t.count++
		}
		t.dense[i] = rh
		return
	}

	// Store sparse high IDs in the overflow map without inflating t.dense.
	if t.sparse == nil {
		t.sparse = make(map[uint32]*refHandle)
	}
	if _, ok := t.sparse[id]; !ok {
		t.count++
	}
	t.sparse[id] = rh
}

func (t *refHandleTable) delete(id uint32) {
	if uint64(id) < uint64(len(t.dense)) {
		if t.dense[id] != nil {
			t.dense[id] = nil
			t.count--
		}
		return
	}
	if t.sparse != nil {
		if _, ok := t.sparse[id]; ok {
			delete(t.sparse, id)
			t.count--
		}
	}
}

func (t *refHandleTable) clear() {
	t.dense = nil
	t.sparse = nil
	t.count = 0
}

func (t *refHandleTable) forEach(fn func(id uint32, rh *refHandle) bool) {
	for i, rh := range t.dense {
		if rh != nil && !fn(uint32(i), rh) { //nolint:gosec
			return
		}
	}
	for id, rh := range t.sparse {
		if !fn(id, rh) {
			return
		}
	}
}

func (t *refHandleTable) move(from, to uint32) {
	// Skip empty tables and no-op moves.
	if t.count == 0 || from == to {
		return
	}

	// Shift dense ranges in place with a single slice copy when both endpoints
	// stay within the dense occupancy bound.
	lo, hi := min(from, to), max(from, to)
	if uint64(lo) < uint64(len(t.dense)) && (uint64(hi) < uint64(len(t.dense)) || t.canGrowDense(hi)) {
		if int(hi) >= len(t.dense) {
			t.growDense(int(hi) + 1)
		}
		moved := t.dense[from]
		if to < from {
			copy(t.dense[to+1:from+1], t.dense[to:from])
		} else {
			copy(t.dense[from:to], t.dense[from+1:to+1])
		}
		t.dense[to] = moved
		for i := int(lo); i <= int(hi); i++ {
			if rh := t.dense[i]; rh != nil {
				rh.id = uint32(i) //nolint:gosec
			}
		}
		return
	}

	// Fall back to element-wise shifting when either endpoint is sparse.
	moved := t.get(from)
	for id := from; id != to; {
		next := id + 1
		if to < from {
			next = id - 1
		}
		rh := t.get(next)
		if rh != nil {
			rh.id = id
		}
		t.set(id, rh)
		id = next
	}
	if moved != nil {
		moved.id = to
	}
	t.set(to, moved)
}
