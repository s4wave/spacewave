package world

import "slices"

// patternsScanned is the number of patterns, and of changed quads, up to which
// a patternSet tests each pair. Building the index costs more than the scan
// then.
const patternsScanned = 16

// patternSet is a list of graph patterns that finds the ones matching a quad.
// It scans a short list. Past patternsScanned patterns, index files each
// pattern under the field an index of quads keys it by, so a quad is tested
// only against the patterns that name one of its fields. The caller
// synchronizes add and index. The other methods only read.
type patternSet struct {
	// list holds the patterns in the order they were added.
	list []graphPattern
	// heads maps each filed quad field to the position after its newest
	// pattern in list.
	heads map[quadTerm]int
	// next holds, for each filed pattern, the position after the pattern filed
	// before it under the same field, or zero for none. Its length is the
	// number of filed patterns, the leading ones of list.
	next []int
	// every is set when a filed pattern names no field, so it matches every
	// quad.
	every bool
}

// add appends p to the set, unfiled.
func (s *patternSet) add(p graphPattern) {
	s.list = append(s.list, p)
}

// index files the patterns not filed yet, unless the set is short enough to
// scan. Filing costs one map write per pattern, once.
func (s *patternSet) index() {
	// Size the index for the patterns it is about to hold.
	if len(s.list) <= patternsScanned || len(s.next) == len(s.list) {
		return
	}
	if s.heads == nil {
		s.heads = make(map[quadTerm]int, len(s.list))
	}
	s.next = slices.Grow(s.next, len(s.list)-len(s.next))

	// Link each pattern before the ones filed under the same field.
	for i := len(s.next); i < len(s.list); i++ {
		term, ok := s.list[i].term()
		if !ok {
			s.every = true
			s.next = append(s.next, 0)
			continue
		}
		s.next = append(s.next, s.heads[term])
		s.heads[term] = i + 1
	}
}

// matchesAny reports whether a pattern of the set matches one of quads.
func (s *patternSet) matchesAny(quads []GraphQuad) bool {
	// Find each quad's patterns through the index, when there is one.
	if len(s.next) != 0 {
		return slices.ContainsFunc(quads, s.matches)
	}

	// Test each pair of a short list.
	for _, q := range quads {
		for i := range s.list {
			if s.list[i].matches(q) {
				return true
			}
		}
	}
	return false
}

// matches reports whether a pattern of the set matches q.
func (s *patternSet) matches(q GraphQuad) bool {
	// Find the filed patterns through the fields of q.
	if s.every {
		return true
	}
	if len(s.next) != 0 {
		for _, term := range quadTerms(q) {
			for at := s.heads[term]; at != 0; at = s.next[at-1] {
				if s.list[at-1].matches(q) {
					return true
				}
			}
		}
	}

	// Scan the unfiled ones.
	for _, p := range s.list[len(s.next):] {
		if p.matches(q) {
			return true
		}
	}
	return false
}
