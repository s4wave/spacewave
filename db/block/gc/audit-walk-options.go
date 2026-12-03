package block_gc

import (
	"context"
	"time"

	"github.com/sirupsen/logrus"
)

// WalkOptions configure one streaming audit walk.
type WalkOptions struct {
	// Run identifies the walk. A scratch store holding another run's
	// progress is refused. One holding this run's resumes the walk.
	// Required.
	Run string
	// Delay is how long a hole candidate waits before the walk rereads it.
	// Zero uses DefaultGrace, the collector's own wait for a record's writer.
	// A negative delay rereads at once, which suits a stopped copy that no
	// writer changes.
	Delay time.Duration
	// Now is the walk's clock. Nil uses time.Now.
	Now func() time.Time
	// Wait waits for d or until ctx ends. Nil waits on a timer.
	Wait func(ctx context.Context, d time.Duration) error
	// Log receives a line at each phase change, about once a walkLogEvery
	// within a phase, and before each confirm wait. Nil logs nothing.
	Log *logrus.Entry
	// ReadBytes reads the bytes of every named block the check phase finds
	// stored and verifies them against the block's ref, counting each block
	// that fails in the result. The store must implement WalkBlockReader.
	// The counts are this process's: a resumed walk does not reread the
	// blocks an earlier process checked.
	ReadBytes bool
}
