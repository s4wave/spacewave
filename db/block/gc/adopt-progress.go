package block_gc

// AdoptProgress is how far an adoption in progress has come.
type AdoptProgress struct {
	// Phase is the pass in progress; meaningful when Clearing is false.
	Phase AdoptPhase
	// Clearing reports that the run is clearing a prior run's records before
	// counting roots or after abandoning a failed run.
	Clearing bool
	// Slices counts the slices handled in the current stage (clearing or
	// counting); clearing slices clear up to sliceRecords parked keys or
	// clearSliceRecords adoption keys, and counting slices handle up to
	// sliceRecords records.
	Slices uint64
	// Blocks counts the stored blocks settled so far, by every run.
	Blocks uint64
	// Queued counts the settled blocks queued at zero.
	Queued uint64
}

// AdoptWatcher is implemented by a Store that follows an adoption, which takes
// as long as the Volume is large and otherwise reports only its end.
type AdoptWatcher interface {
	// AdoptProgress is called for each slice of an adoption (inside a count
	// slice's transaction or right after a clearing slice commits), so it
	// returns at once.
	AdoptProgress(p AdoptProgress)
}
