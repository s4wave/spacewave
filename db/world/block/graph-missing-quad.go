package world_block

// GraphMissingQuad is a live quad with no log record.
type GraphMissingQuad struct {
	// ID is the quad ID.
	ID uint64
	// Dirs are the subject, predicate, object and label node IDs, by
	// quad.Direction minus one.
	Dirs [4]uint64
	// Known marks the directions a posting key gave.
	Known [4]bool
	// InLogHole is set when the ID's log key lies in a missing page.
	InLogHole bool
}

// Complete reports whether every direction but the label is known.
func (q *GraphMissingQuad) Complete() bool {
	return q.Known[0] && q.Known[1] && q.Known[2]
}
