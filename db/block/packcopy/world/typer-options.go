package packcopy_world

import (
	"time"

	"github.com/sirupsen/logrus"
)

// Options configures NewWithOptions.
type Options struct {
	// ProgressInterval bounds how often progress is logged during type listing.
	// Zero uses defaultTypeLogInterval.
	ProgressInterval time.Duration
	// Stats supplies extra source and cache counters for progress and
	// completion logs when set.
	Stats func() logrus.Fields
	// ListingPath is the type listing file when set. A listing saved there
	// for the same heads is read, and only the types it lacks are listed. A
	// listing in which no type failed is saved there. The heads must be
	// pinned: a listing of a moving head is stale on the next run.
	ListingPath string
	// Lookup types each Object when the walk reaches it, from the World root
	// the walk came from, in place of listing every object of the head. It
	// reads a listing saved at ListingPath for the same heads and saves none.
	Lookup bool
	// ScanUntyped reads the refs of every block from its bytes, beside what its
	// type declares when one is known, and corrects the list its store recorded
	// by them. An old list may name a hash that is no block, or lack a child. A
	// type given to a block without a known one cannot be saved.
	ScanUntyped bool
}
