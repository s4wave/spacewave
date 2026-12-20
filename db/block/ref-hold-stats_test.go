package block

// RefHoldStats describes the held table.
type RefHoldStats struct {
	// Blocks is the number of distinct held blocks.
	Blocks int
	// Slots is the number of slots allocated, held or free.
	Slots int
}

// ReadRefHoldStats returns the held table's size.
func ReadRefHoldStats() RefHoldStats {
	var st RefHoldStats
	for i := range heldRefs {
		s := &heldRefs[i]
		s.mtx.Lock()
		st.Blocks += len(s.index)
		st.Slots += len(s.keys)
		s.mtx.Unlock()
	}
	return st
}
