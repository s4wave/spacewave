package block_gc

// FlipHold names the check that kept an Open generation from flipping in a
// pass that tried the flip, in the order the flip takes its checks. A pass
// that flipped, or stopped before the flip with work left, reports
// FlipHoldNone.
type FlipHold uint8

const (
	// FlipHoldNone means the pass flipped or did not try the flip.
	FlipHoldNone FlipHold = iota
	// FlipHoldAdoption means the Volume is not adopted: an adoption must
	// count it first.
	FlipHoldAdoption
	// FlipHoldGrace means the grace period since the adoption has not
	// passed.
	FlipHoldGrace
	// FlipHoldRelease means a paged release is in progress.
	FlipHoldRelease
	// FlipHoldRevive means a paged revive is in progress: a child of a
	// released park the revive has not reached yet lacks its holder.
	FlipHoldRevive
	// FlipHoldRecount means a list rewrite owes a recount, so the flip
	// returns the Volume to unadopted.
	FlipHoldRecount
	// FlipHoldRun means the unmarked run is not complete.
	FlipHoldRun
	// FlipHoldFront means the front holds an entry: a block without a
	// verified child list.
	FlipHoldFront
	// FlipHoldHoles means a recorded hole is not written off.
	FlipHoldHoles
	// FlipHoldRipe means a ripe block is queued to free, which the next free
	// parks.
	FlipHoldRipe
	// FlipHoldRaced means a write between the flip's snapshot and its
	// transaction changed what the snapshot proved, so the next pass proves
	// it again.
	FlipHoldRaced
	// FlipHoldHeldUpgrade means the format 13 background owe pass has not
	// finished yet.
	FlipHoldHeldUpgrade
)

// String returns the hold for an operator's log.
func (h FlipHold) String() string {
	switch h {
	case FlipHoldNone:
		return "none"
	case FlipHoldAdoption:
		return "adoption"
	case FlipHoldGrace:
		return "grace"
	case FlipHoldRelease:
		return "release"
	case FlipHoldRevive:
		return "revive"
	case FlipHoldRecount:
		return "recount"
	case FlipHoldRun:
		return "run"
	case FlipHoldFront:
		return "front"
	case FlipHoldHoles:
		return "holes"
	case FlipHoldRipe:
		return "ripe"
	case FlipHoldRaced:
		return "raced"
	case FlipHoldHeldUpgrade:
		return "held upgrade owe pass"
	default:
		return "unknown"
	}
}

// unfreeable names why the free may not run in state yet: the Volume is not
// adopted, the grace period since its adoption has not passed, or a paged
// release or revive is in progress. It returns FlipHoldNone when the free may
// run. The flip and the pop of the run take the same checks.
func (c *Collector) unfreeable(state *LivenessState) FlipHold {
	switch {
	case state.GetAdoption() != Adoption_ADOPTION_ADOPTED:
		return FlipHoldAdoption
	case c.opts.Now().UnixMilli()-state.GetAdoptAtUnixMilli() < c.opts.Grace.Milliseconds():
		return FlipHoldGrace
	case state.GetRelease().SizeVT() != 0:
		return FlipHoldRelease
	case state.Reviving():
		return FlipHoldRevive
	default:
		return FlipHoldNone
	}
}
