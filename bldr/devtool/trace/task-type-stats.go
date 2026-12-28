package trace

import "time"

// TaskTypeStats holds aggregated statistics for all instances of a task type.
type TaskTypeStats struct {
	// Name is the task type name.
	Name string
	// Count is the total number of task instances seen.
	Count int
	// Complete counts instances that finished within the trace.
	Complete int
	// Total is the summed duration of completed instances.
	Total time.Duration
	// Min is the shortest completed instance duration.
	Min time.Duration
	// Max is the longest completed instance duration.
	Max time.Duration
	// P50 is the median completed instance duration.
	P50 time.Duration
	// P99 is the 99th percentile completed instance duration.
	P99 time.Duration
}
