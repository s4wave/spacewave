package common

import (
	"bytes"
	"sync/atomic"
)

// Flow is the length of the values one key family's committed write
// transactions stored and the length of the stored values they replaced or
// deleted.
type Flow struct {
	// Written is the length of the values stored.
	Written int64
	// Freed is the length of the stored values replaced or deleted.
	Freed int64
}

// familyFlows counts the committed Flow of each key family of a store opened
// with Pragmas.Families. Write transactions add to it as they commit, so its
// counts never include a discarded write.
type familyFlows struct {
	// families are the key prefixes, as Pragmas.Families lists them.
	families [][]byte
	// written and freed count each family's Flow, and at index
	// len(families) the keys under none of them.
	written, freed []atomic.Int64
}

// newFamilyFlows returns the counts of families, or nil for none.
func newFamilyFlows(families [][]byte) *familyFlows {
	if len(families) == 0 {
		return nil
	}
	return &familyFlows{
		families: families,
		written:  make([]atomic.Int64, len(families)+1),
		freed:    make([]atomic.Int64, len(families)+1),
	}
}

// familyOf returns the index of the first family that prefixes key, or
// len(families) for a key under none of them.
func (f *familyFlows) familyOf(key []byte) int {
	for i, p := range f.families {
		if bytes.HasPrefix(key, p) {
			return i
		}
	}
	return len(f.families)
}

// add adds a committed transaction's per family counts.
func (f *familyFlows) add(pending []Flow) {
	for i, p := range pending {
		if p.Written != 0 {
			f.written[i].Add(p.Written)
		}
		if p.Freed != 0 {
			f.freed[i].Add(p.Freed)
		}
	}
}

// Flows returns the values each key family in Pragmas.Families stored and
// freed in the write transactions committed since the store opened, in the
// order of Pragmas.Families, followed by the keys under none of them. It is
// nil for a store opened without families.
func (s *Store[T]) Flows() []Flow {
	// Load each family's counters.
	f := s.familyFlows
	if f == nil {
		return nil
	}
	out := make([]Flow, len(f.written))
	for i := range out {
		out[i] = Flow{Written: f.written[i].Load(), Freed: f.freed[i].Load()}
	}
	return out
}
