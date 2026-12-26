package os_build

import (
	"time"

	"github.com/s4wave/spacewave/db/block"
)

// TaskSnapshot captures the observed World ledger state of one Forge Task in a run.
type TaskSnapshot struct {
	// Name is the step name inside the Plan.
	Name string
	// TaskKey is the Forge Task World object key in the child Space.
	TaskKey string
	// State is the Forge Task state string.
	State string
	// CachedFromTask holds the earlier Task key when this Task was a cache hit.
	CachedFromTask string
	// PassCount is the number of Forge Passes created for this Task (0 on cache hit).
	PassCount int
	// Complete is true when the Task reached TaskState_COMPLETE.
	Complete bool
	// Failed is true when the Task completed with a non-canceled FailError.
	Failed bool
	// Canceled is true when the Task completed with Canceled set.
	Canceled bool
	// FailError holds the recorded failure message when Failed or Canceled.
	FailError string
	// Logs lists execution log lines recovered from the Task's Passes.
	Logs []string
	// LogTail holds a bounded UTF-8 tail of the task's declared log output (or
	// execution logs when no declared log file was written), preserved on nonzero exit.
	LogTail string
	// OutputRefs maps output name to its published BlockRef (including declared
	// diagnostic files preserved on nonzero exit, never partial output_trees).
	OutputRefs map[string]*block.BlockRef
	// InputRefs maps resolved Forge Task input name to its BlockRef in the child Space.
	InputRefs map[string]*block.BlockRef
	// StartedAt is the durable Forge Task creation or earliest execution timestamp.
	StartedAt time.Time
	// FinishedAt is the durable completion timestamp when Complete is true.
	FinishedAt time.Time
	// LastLogAt is the latest durable execution log entry timestamp.
	LastLogAt time.Time
}
