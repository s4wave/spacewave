package world_block

import "github.com/aperturerobotics/cayley/quad"

// GraphMissingNode is a node with no log record.
type GraphMissingNode struct {
	// ID is the node ID.
	ID uint64
	// Hash is the value hash from the value index, nil when that is missing.
	Hash []byte
	// Refs is the stored reference count, -1 when unread.
	Refs int64
	// KnownRefs is the number of quad directions known to reference the
	// node.
	KnownRefs int
	// Value is the recovered value, nil when no candidate matched.
	Value quad.Value
	// InLogHole is set when the ID's log key lies in a missing page.
	InLogHole bool
}
