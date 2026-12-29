// Package flowgraph_timer implements a deterministic Flowgraph timer
// EventSourceService supporting daily defaults, fixed intervals, and 5-field
// UTC cron schedules with cursor-deduplicated restart recovery.
package flowgraph_timer

import "github.com/pkg/errors"

var (
	// ErrInvalidSchedule is returned when a timer schedule parameter cannot be parsed.
	ErrInvalidSchedule = errors.New("flowgraph timer: invalid schedule")
	// ErrInvalidCursor is returned when WatchEvents receives malformed cursor bytes.
	ErrInvalidCursor = errors.New("flowgraph timer: invalid cursor")
)
