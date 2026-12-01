package refscan

import "sync/atomic"

// frontProve is the process-wide switch SetFrontProve sets.
var frontProve atomic.Bool

// SetFrontProve sets whether a collecting Volume's sweep proves its settle
// front online while the front holds the flip, with the provers its provider
// accounts register, which prove each front block's list with Verify under
// their Spaces' keys, so a list a copy wrote unverified stops holding the flip
// without a walk from the roots. Off, only a walk, such as debug ref-repair,
// proves the front. The sweep reads the switch on each pass. It returns the
// previous value.
func SetFrontProve(prove bool) bool {
	return frontProve.Swap(prove)
}

// FrontProve reports whether SetFrontProve turned the front proof on.
func FrontProve() bool {
	return frontProve.Load()
}
