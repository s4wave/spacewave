package kvtx

import "time"

// FreePageReclaimStats reports a background free page reclaim.
type FreePageReclaimStats struct {
	// Running is set while the job runs.
	Running bool
	// Punched counts the pages punched since the volume opened.
	Punched int64
	// Busy counts the punch slices a reader or checkpoint refused.
	Busy int64
	// Reclaimed counts the pages cut off the file since the volume opened.
	Reclaimed int64
	// Free is the free page count the last slice read, -1 before one.
	Free int64
	// Slices counts the slices committed since the volume opened.
	Slices int64
	// Hold sums the writer hold of those slices.
	Hold time.Duration
	// LastHold is the writer hold of the last slice.
	LastHold time.Duration
	// LastPages is the page count the last slice asked for.
	LastPages int64
}
