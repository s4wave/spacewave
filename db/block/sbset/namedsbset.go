package sbset

import (
	"sort"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// NamedSubBlock is a named sub-block.
type NamedSubBlock = block.NamedSubBlock

// NamedSubBlockSet contains a set of named sub-blocks.
//
// The list is sorted / keyed by name, unique.
type NamedSubBlockSet struct {
	SubBlockSet
	// named returns the element at i as a named sub-block.
	named func(i int) NamedSubBlock
}

// NewNamedSubBlockSet constructs a set over the field v, or returns nil when v
// is nil. bcs is located at the set's sub-block, or nil when the set is only
// read.
func NewNamedSubBlockSet[T NamedSubBlock](v *[]T, bcs *block.Cursor) *NamedSubBlockSet {
	if v == nil {
		return nil
	}
	return &NamedSubBlockSet{
		SubBlockSet: SubBlockSet{sl: slice[T]{v: v}, bcs: bcs},
		named:       func(i int) NamedSubBlock { return (*v)[i] },
	}
}

// IsNil returns if the object is nil.
func (r *NamedSubBlockSet) IsNil() bool {
	return r == nil
}

// ValidateUnique checks if all entries in the set are unique.
func (r *NamedSubBlockSet) ValidateUnique(nonEmpty bool) error {
	// Check named sub-block entries for duplicate or forbidden empty names.
	rl := r.Len()
	seen := make(map[string]struct{}, rl)
	for i := range rl {
		v := r.named(i)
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

// less reports whether the element at i sorts before the one at j, with nil
// elements last.
func (r *NamedSubBlockSet) less(i, j int) bool {
	iv, jv := r.named(i), r.named(j)
	if iv == nil || jv == nil {
		return iv != nil
	}
	return iv.GetName() < jv.GetName()
}

// LookupIndexByName looks up a named sub-block's index by name.
//
// Returns either -1 or len(sl) if not found or nil.
func (r *NamedSubBlockSet) LookupIndexByName(name string) (idx int, sv NamedSubBlock, found bool) {
	// Find the first entry whose name is not below name.
	if r == nil {
		return -1, nil, false
	}
	ls := r.Len()
	idx = sort.Search(ls, func(i int) bool {
		iv := r.named(i)
		return iv == nil || iv.GetName() >= name
	})
	if idx >= ls {
		return -1, nil, false
	}

	// Return the entry when its name matches.
	if sv = r.named(idx); sv == nil || sv.GetName() != name {
		return idx, nil, false
	}
	return idx, sv, true
}

// LookupIndexByNameCaseInsensitive finds the lowest index that matches the name.
//
// Returns either -1 or len(sl) if not found or nil.
func (r *NamedSubBlockSet) LookupIndexByNameCaseInsensitive(name string) (idx int, sv NamedSubBlock, found bool) {
	if r == nil {
		return -1, nil, false
	}
	for i := range r.Len() {
		v := r.named(i)
		if v != nil && strings.EqualFold(name, v.GetName()) {
			return i, v, true
		}
	}
	return
}

// SortNamedRefs sorts by name, with any nil entries at the end. Each entry out
// of order moves once, so an entry appended to a sorted set costs one move.
func (r *NamedSubBlockSet) SortNamedRefs() {
	for i := 1; i < r.Len(); i++ {
		if r.less(i, i-1) {
			r.Move(i, sort.Search(i, func(j int) bool { return r.less(i, j) }))
		}
	}
}

// LookupByName looks up a named sub-block by name.
//
// Returns bcs located at named sub-block.
// Returns nil, false if not found.
// Returns nil block cursor if bcs is not set.
func (r *NamedSubBlockSet) LookupByName(name string) (NamedSubBlock, *block.Cursor, bool) {
	idx, v, ok := r.LookupIndexByName(name)
	if !ok {
		return nil, nil, false
	}
	return v, r.follow(idx), true
}

// LookupByNameCaseInsensitive finds the lowest index that matches name.
//
// Returns bcs located at named sub-block.
// Returns nil, false if not found.
// Returns nil block cursor if bcs is not set.
func (r *NamedSubBlockSet) LookupByNameCaseInsensitive(name string) (NamedSubBlock, *block.Cursor, bool) {
	idx, v, ok := r.LookupIndexByNameCaseInsensitive(name)
	if !ok {
		return nil, nil, false
	}
	return v, r.follow(idx), true
}

// RemoveByName removes a named entry and detaches its cursor. The set stays
// sorted: lookups search it by name, and a write cannot sort entries that have
// cursors. It reports whether the entry existed.
func (r *NamedSubBlockSet) RemoveByName(name string) bool {
	idx, _, ok := r.LookupIndexByName(name)
	if ok {
		r.Remove(idx)
	}
	return ok
}

// BlockPreWriteHook sorts the set before its block is written.
//
// The write holds the transaction's lock and has already placed the entries by
// index, so it cannot move entries with cursors. A caller that adds entries
// through a cursor sorts them itself, and an unsorted set fails the write.
func (r *NamedSubBlockSet) BlockPreWriteHook() error {
	// Find the first entry out of order.
	if r == nil {
		return nil
	}
	i := 1
	for i < r.Len() && !r.less(i, i-1) {
		i++
	}
	if i >= r.Len() {
		return nil
	}

	// Sort a set without cursors in place.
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
)
