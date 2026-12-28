package s4wave_flowgraph

import "strconv"

// StaleRevisionError refuses an edit whose expected revision is not the graph's
// current one.
type StaleRevisionError struct {
	// Expected is the revision the edit was composed against.
	Expected uint64
	// Current is the graph the edit would have replaced.
	Current *FlowgraphSnapshot
}

// Error returns the expected and the current revision.
func (e *StaleRevisionError) Error() string {
	return "the flowgraph is at revision " + strconv.FormatUint(e.Current.GetRevision(), 10) +
		", not the expected revision " + strconv.FormatUint(e.Expected, 10)
}

// _ is a type assertion.
var _ error = (*StaleRevisionError)(nil)
