package flowgraph_run

// ClearPausedResult reports how many paused branches and queued arrivals
// ClearPausedBranches removed.
type ClearPausedResult struct {
	// ClearedBranches is the number of entries removed from PausedBranches.
	ClearedBranches int
	// DroppedArrivals is the number of queued Arrivals removed.
	DroppedArrivals int
}
