package logindex

// Options configures an Index.
type Options struct {
	// CheckpointBytes is the log length that starts a checkpoint once the log
	// is also longer than half the last checkpoint. Zero selects 4 MiB.
	CheckpointBytes int64
	// Foreground runs each checkpoint inside the commit that starts it and
	// returns its error from that commit, fixing the device call order.
	Foreground bool
}
