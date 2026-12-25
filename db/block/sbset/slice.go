package sbset

import (
	"slices"

	"github.com/s4wave/spacewave/db/block"
)

// elements is the list of sub-blocks behind a set.
type elements interface {
	// get returns the element at i, or nil out of bounds.
	get(i int) block.SubBlock
	// length returns the number of elements.
	length() int
	// set replaces the element at i. It reports false when i is out of bounds
	// or v is not the list's element type.
	set(i int, v block.SubBlock) bool
	// move takes the element at from out and inserts it at to.
	move(from, to int)
	// remove drops the element at i.
	remove(i int)
}

// slice is the elements of a block's repeated field.
type slice[T block.SubBlock] struct {
	// v is the field. It follows appends the block's owner makes.
	v *[]T
}

// get returns the element at i, or nil out of bounds.
func (s slice[T]) get(i int) block.SubBlock {
	if i < 0 || i >= len(*s.v) {
		return nil
	}
	return (*s.v)[i]
}

// length returns the number of elements.
func (s slice[T]) length() int {
	return len(*s.v)
}

// set replaces the element at i.
func (s slice[T]) set(i int, v block.SubBlock) bool {
	next, ok := v.(T)
	if !ok || i < 0 || i >= len(*s.v) {
		return false
	}
	(*s.v)[i] = next
	return true
}

// move takes the element at from out and inserts it at to.
func (s slice[T]) move(from, to int) {
	v := *s.v
	moved := v[from]
	if from < to {
		copy(v[from:to], v[from+1:to+1])
	} else {
		copy(v[to+1:from+1], v[to:from])
	}
	v[to] = moved
}

// remove drops the element at i, leaving a nil field when none remain.
func (s slice[T]) remove(i int) {
	*s.v = slices.Delete(*s.v, i, i+1)
	if len(*s.v) == 0 {
		*s.v = nil
	}
}

// _ is a type assertion
var _ elements = slice[block.SubBlock]{}
