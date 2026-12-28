package trace

import (
	"time"

	parser "golang.org/x/exp/trace"
)

// TaskNode represents a single task instance in the critical path tree.
type TaskNode struct {
	// Name is the task type name.
	Name string
	// Duration is the task execution duration.
	Duration time.Duration
	// ParentPct is duration as a percentage of the parent task duration.
	ParentPct float64
	// TaskID is the original runtime/trace task identifier.
	TaskID parser.TaskID
	// Children holds nested child task instances.
	Children []*TaskNode
}
