package sbset

import (
	"testing"

	"github.com/s4wave/spacewave/db/block"
	block_mock "github.com/s4wave/spacewave/db/block/mock"
)

// TestSubBlockSetIndexBounds checks that Move and Remove panic on an index out
// of bounds without changing the list. Without a check, Remove on an empty set
// walks four billion cursor references.
func TestSubBlockSetIndexBounds(t *testing.T) {
	// List the calls with an index out of bounds, by the length of the set.
	tests := []struct {
		name string
		size int
		call func(*SubBlockSet)
	}{
		{"remove from empty", 0, func(s *SubBlockSet) { s.Remove(0) }},
		{"remove negative", 2, func(s *SubBlockSet) { s.Remove(-1) }},
		{"remove past end", 2, func(s *SubBlockSet) { s.Remove(2) }},
		{"move in empty", 0, func(s *SubBlockSet) { s.Move(0, 0) }},
		{"move from negative", 2, func(s *SubBlockSet) { s.Move(-1, 0) }},
		{"move from past end", 2, func(s *SubBlockSet) { s.Move(2, 0) }},
		{"move to negative", 2, func(s *SubBlockSet) { s.Move(0, -1) }},
		{"move to past end", 2, func(s *SubBlockSet) { s.Move(0, 2) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Build a set of the given length with a cursor.
			items := make([]*block_mock.SubBlock, tt.size)
			for i := range items {
				items[i] = &block_mock.SubBlock{}
			}
			_, bcs := block.NewTransaction(nil, nil, nil, nil)
			set := NewSubBlockSet(&items, bcs)

			// Require the call to panic and leave the list as it was.
			defer func() {
				if recover() == nil {
					t.Error("an index out of bounds did not panic")
				}
				if len(items) != tt.size {
					t.Errorf("the set has %d elements, want %d", len(items), tt.size)
				}
			}()
			tt.call(set)
		})
	}
}
