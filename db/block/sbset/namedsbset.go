package sbset

import (
	"sort"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// NamedSubBlock is a named sub-block.
type NamedSubBlock = block.NamedSubBlock

// NamedSubBlockContainer is a named sub-block container.
type NamedSubBlockContainer interface {
	// Get returns the value at the index.
	//
	// Return nil if out of bounds, etc.
	Get(i int) NamedSubBlock
	// Len returns the number of elements.
	Len() int
	// Set sets the value at the index.
	Set(i int, r NamedSubBlock)
	// Truncate reduces the length to the given len.
	//
	// If nlen >= len, does nothing.
	Truncate(nlen int)
}

// NamedSubBlockSet contains a set of named sub-blocks.
//
// The list is sorted / keyed by name, unique.
type NamedSubBlockSet struct {
	alias block.AliasIdentityToken
	sl    NamedSubBlockContainer
	bcs   *block.Cursor
}

// NewNamedSubBlockSet constructs a new NamedSubBlockSet from a slice pointer.
//
// also contains an optional block cursor.
func NewNamedSubBlockSet(sl NamedSubBlockContainer, bcs *block.Cursor) *NamedSubBlockSet {
	return &NamedSubBlockSet{sl: sl, bcs: bcs}
}

// IsNil returns if the object is nil.
func (r *NamedSubBlockSet) IsNil() bool {
	return r == nil
}

// BlockAliasIdentity returns the in-memory alias token for NamedSubBlockSet.
func (r *NamedSubBlockSet) BlockAliasIdentity() *block.AliasIdentityToken {
	return &r.alias
}

// GetContainer returns the sub-block container.
func (r *NamedSubBlockSet) GetContainer() NamedSubBlockContainer {
	return r.sl
}

// GetCursor returns the sub-block cursor located at r, if set.
func (r *NamedSubBlockSet) GetCursor() *block.Cursor {
	return r.bcs
}

// Len is the number of elements in the collection.
func (r *NamedSubBlockSet) Len() int {
	if r.sl == nil {
		return 0
	}
	return r.sl.Len()
}

// ValidateUnique checks if all entries in the set are unique.
func (r *NamedSubBlockSet) ValidateUnique(nonEmpty bool) error {
	// Check named sub-block entries for duplicate or forbidden empty names.
	if r.sl == nil {
		return nil
	}
	rl := r.Len()
	seen := make(map[string]struct{}, rl)
	for i := range rl {
		v := r.sl.Get(i)
		if v == nil {
			continue
		}
		id := v.GetName()
		if _, ok := seen[id]; ok {
			return errors.Wrapf(ErrNonUniqueName, "[%d]: %s", i, id)
		}
		seen[id] = struct{}{}
		if id == "" && nonEmpty {
			return errors.Wrapf(ErrEmptyName, "[%d]", i)
		}
	}
	return nil
}

// Less reports whether the element with
// index i should sort before the element with index j.
func (r *NamedSubBlockSet) Less(i, j int) bool {
	// Check whether the named sub-block indexes can be compared.
	if r.sl == nil {
		return false
	}
	ls := r.sl.Len()
	if j >= ls {
		return true
	}
	if i >= ls {
		return false
	}

	// Compare the named entries with nil values ordered last.
	iv := r.sl.Get(i)
	jv := r.sl.Get(j)
	if iv == nil && jv != nil {
		return false
	}
	if jv == nil && iv != nil {
		return true
	}
	return iv.GetName() < jv.GetName()
}

// Swap swaps the elements with indexes i and j.
func (r *NamedSubBlockSet) Swap(i, j int) {
	// Resolve the named sub-block entries before swapping their positions.
	if r.sl == nil {
		return
	}
	ls := r.sl.Len()
	if i >= ls || j >= ls {
		return
	}
	iv := r.sl.Get(i)
	if iv == nil {
		return
	}
	jv := r.sl.Get(j)
	if jv == nil {
		return
	}

	// swap block cursor graph references
	if bcs := r.bcs; bcs != nil {
		ii := uint32(i) //nolint:gosec
		ir := bcs.FollowSubBlock(ii)
		jj := uint32(j) //nolint:gosec
		jr := bcs.FollowSubBlock(jj)
		_ = ir.SetAsSubBlock(jj, bcs)
		_ = jr.SetAsSubBlock(ii, bcs)
	}

	// swap positions in the slice
	r.sl.Set(i, jv)
	r.sl.Set(j, iv)
}

// LookupIndexByName looks up a named sub-block's index by name.
//
// Returns either -1 or len(sl) if not found or nil.
func (r *NamedSubBlockSet) LookupIndexByName(name string) (idx int, sv NamedSubBlock, found bool) {
	// Find the named sub-block in the name-sorted container.
	if r == nil || r.sl == nil {
		return -1, nil, false
	}
	ls := r.sl.Len()
	idx = sort.Search(ls, func(i int) bool {
		iv := r.sl.Get(i)
		if iv == nil {
			return true
		}
		return strings.Compare(iv.GetName(), name) >= 0
	})
	if idx < 0 || idx >= ls {
		found = false
		idx = -1
	} else {
		sv = r.sl.Get(idx)
		found = sv != nil && sv.GetName() == name
		if !found {
			sv = nil
		}
	}
	return
}

// LookupIndexByNameCaseInsensitive finds the lowest index that matches the name.
//
// Returns either -1 or len(sl) if not found or nil.
func (r *NamedSubBlockSet) LookupIndexByNameCaseInsensitive(name string) (idx int, sv NamedSubBlock, found bool) {
	if r == nil || r.sl == nil {
		return -1, nil, false
	}
	for i := 0; i < r.sl.Len(); i++ {
		v := r.sl.Get(i)
		if v != nil && strings.EqualFold(name, v.GetName()) {
			return i, v, true
		}
	}
	return
}

// SortNamedRefs sorts by name, with any nil entries at the end.
func (r *NamedSubBlockSet) SortNamedRefs() {
	sort.Sort(r)
}

// LookupByName looks up a named sub-block by name.
//
// Returns bcs located at named sub-block.
// Returns nil, false if not found.
// Returns nil block cursor if bcs is not set.
func (r *NamedSubBlockSet) LookupByName(name string) (NamedSubBlock, *block.Cursor, bool) {
	// Resolve the named sub-block and its optional graph cursor.
	idx, v, ok := r.LookupIndexByName(name)
	if !ok {
		return nil, nil, false
	}
	var nbcs *block.Cursor
	if r.bcs != nil {
		nbcs = r.bcs.FollowSubBlock(uint32(idx)) //nolint:gosec
	}
	return v, nbcs, true
}

// LookupByNameCaseInsensitive finds the lowest index that matches name.
//
// Returns bcs located at named sub-block.
// Returns nil, false if not found.
// Returns nil block cursor if bcs is not set.
func (r *NamedSubBlockSet) LookupByNameCaseInsensitive(name string) (NamedSubBlock, *block.Cursor, bool) {
	// Resolve the case-insensitive named sub-block and its optional graph cursor.
	idx, v, ok := r.LookupIndexByNameCaseInsensitive(name)
	if !ok {
		return nil, nil, false
	}
	var nbcs *block.Cursor
	if r.bcs != nil {
		nbcs = r.bcs.FollowSubBlock(uint32(idx)) //nolint:gosec
	}
	return v, nbcs, true
}

// DeleteByName deletes a named sub-block by name.
//
// Returns bcs located at old named sub-block.
// Returns nil, nil, false if not found.
// Returns old table header, cursor, true if found.
func (r *NamedSubBlockSet) DeleteByName(name string) (NamedSubBlock, *block.Cursor, bool) {
	// Locate the named sub-block to remove and preserve its cursor.
	idx, oldv, ok := r.LookupIndexByName(name)
	if !ok {
		return nil, nil, false
	}
	var ncs *block.Cursor
	if r.bcs != nil {
		ncs = r.bcs.FollowSubBlock(uint32(idx)) //nolint:gosec
	}

	// Move each later entry down one index, so the set stays sorted: lookups
	// search it by name, and a write cannot sort entries that have cursors.
	last := r.sl.Len() - 1
	for i := idx; i < last; i++ {
		if r.bcs != nil {
			next := r.bcs.FollowSubBlock(uint32(i + 1)) //nolint:gosec // an index into a list in memory
			r.bcs.ClearRef(uint32(i + 1))               //nolint:gosec // an index into a list in memory
			_ = next.SetAsSubBlock(uint32(i), r.bcs)    //nolint:gosec // an index into a list in memory
		}
		r.sl.Set(i, r.sl.Get(i+1))
	}

	// Drop the vacated last index.
	r.sl.Set(last, nil)
	r.sl.Truncate(last)
	return oldv, ncs, true
}

// RemoveByName removes a named entry and clears its vacated graph reference.
// It reports whether the entry existed.
func (r *NamedSubBlockSet) RemoveByName(name string) bool {
	// Remove the entry using the set's positional cursor bookkeeping.
	oldLen := r.Len()
	_, _, ok := r.DeleteByName(name)
	if !ok {
		return false
	}

	// Clear the final slot after the remaining entries have moved into place.
	if r.bcs != nil && oldLen > r.Len() {
		r.bcs.ClearRef(uint32(oldLen - 1)) //nolint:gosec
	}
	return true
}

// ApplySubBlock applies a sub-block change with a field id.
func (r *NamedSubBlockSet) ApplySubBlock(id uint32, next block.SubBlock) error {
	// Validate the named sub-block replacement and update its container entry.
	if r.sl == nil {
		return errors.New("sub-block container is nil")
	}
	l := r.sl.Len()
	if int(id) >= l {
		return errors.New("sub-block reference out of range")
	}
	nsb, nsbOk := next.(NamedSubBlock)
	if !nsbOk {
		return errors.New("sub-block was not a namedsubblock")
	}
	r.sl.Set(int(id), nsb)
	return nil
}

// GetSubBlocks returns all constructed sub-blocks by ID.
// May return nil, and values may also be nil.
func (r *NamedSubBlockSet) GetSubBlocks() map[uint32]block.SubBlock {
	// Collect the named sub-block entries by their graph reference IDs.
	if r.sl == nil {
		return nil
	}
	ln := r.sl.Len()
	m := make(map[uint32]block.SubBlock, ln)
	for i := range ln {
		m[uint32(i)] = r.sl.Get(i) //nolint:gosec
	}
	return m
}

// GetSubBlockCtor returns a function which creates or returns the existing
// sub-block at reference id. Can return nil to indicate invalid reference id.
func (r *NamedSubBlockSet) GetSubBlockCtor(id uint32) block.SubBlockCtor {
	if r.sl == nil {
		return nil
	}
	idx := int(id)
	return func(create bool) block.SubBlock {
		ln := r.sl.Len()
		if idx >= ln {
			// oob, even if create is set, in this case.
			return nil
		}
		return r.sl.Get(idx)
	}
}

// BlockPreWriteHook sorts the set before its block is written.
//
// The write holds the transaction's lock and has already placed the entries by
// index, so it cannot move entries with cursors. A caller that adds entries
// through a cursor sorts them itself, and an unsorted set fails the write.
func (r *NamedSubBlockSet) BlockPreWriteHook() error {
	if r == nil || sort.IsSorted(r) {
		return nil
	}
	if r.bcs.GetTransaction() != nil {
		return ErrUnsorted
	}
	r.SortNamedRefs()
	return nil
}

// _ is a type assertion
var (
	_ block.SubBlock              = (*NamedSubBlockSet)(nil)
	_ block.BlockWithSubBlocks    = (*NamedSubBlockSet)(nil)
	_ block.BlockWithPreWriteHook = (*NamedSubBlockSet)(nil)
	_ sort.Interface              = (*NamedSubBlockSet)(nil)
)
