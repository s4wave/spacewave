package kvtx

import (
	"errors"
	"time"
)

// FreePageReclaimPace paces a background return of a FreePageStore's free
// pages. The job punches them, which shrinks what the file takes on disk and
// not its size. With Vacuum it then moves pages from the file's end into them
// to cut it off, which is slow while many pages are free. Each slice aims to
// hold the writer for Hold: the job doubles the slice after a hold under half
// of Hold and halves it after one over Hold, between 32 and MaxPages pages.
// MaxPages bounds a slice that lands on cold pages, each moved page costing
// random reads of its parent and pointer map page; a punch slice may pass it by
// the free pages one page lists. After each slice the job rests Rest times as
// long as the slice held the writer, so it holds the writer at most 1/(1+Rest)
// of the time; with YieldToWriters it rests again, Hold at a time, while
// foreground writers queue. Foreground writers take the writer turn before the
// job's next slice either way.
type FreePageReclaimPace struct {
	// Hold is the writer hold each slice aims for.
	Hold time.Duration
	// MaxPages caps the pages one slice moves.
	MaxPages int
	// Rest is the rest after a slice as a multiple of its hold.
	Rest float64
	// YieldToWriters rests again while foreground writers queue.
	YieldToWriters bool
	// Vacuum also cuts free pages off the file's end once none is left to
	// punch.
	Vacuum bool
}

// DefaultFreePageReclaimPace is the pace a reclaim keeps until its owner sets
// another: 25 ms slices, the checkpointer's own bound, of at most 1024 pages,
// each followed by an equal rest, holding the writer at most half the time.
func DefaultFreePageReclaimPace() FreePageReclaimPace {
	return FreePageReclaimPace{Hold: 25 * time.Millisecond, MaxPages: 1024, Rest: 1}
}

// Validate refuses a pace without a positive hold, with fewer than 32 pages
// a slice, or with a negative or non-finite rest.
func (p FreePageReclaimPace) Validate() error {
	switch {
	case p.Hold <= 0:
		return errors.New("free page reclaim pace: hold must be positive")
	case p.MaxPages < 32:
		return errors.New("free page reclaim pace: max pages must be at least 32")
	case !(p.Rest >= 0 && p.Rest <= 1e6):
		return errors.New("free page reclaim pace: rest must be between 0 and 1e6")
	}
	return nil
}
