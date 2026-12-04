package world

import (
	"os"

	"github.com/s4wave/spacewave/db/bucket"
)

// ObjectSetExpectEnv selects the expected-root guard. It defaults on; "off"
// makes new root sets unconditional without changing stored records.
const ObjectSetExpectEnv = "SPACEWAVE_WORLD_OBJECT_SET_EXPECT"

// ObjectSetExpectedRootEnabled reports whether this process records an
// expected root on new root sets and requires one on prepared RPC sets.
//
// The switch governs only what a writer records. Replay decides a stored
// OBJECT_SET from its record alone, checking a present expectation on every
// replica, because a per-device policy at replay would fork replicas.
func ObjectSetExpectedRootEnabled() bool {
	return os.Getenv(ObjectSetExpectEnv) != "off"
}

// ObjectSetExpectation returns the expectation a writer passes on a new root
// set: expectedRootRef while the guard is on, and nil, an unconditional set,
// while it is off.
func ObjectSetExpectation(expectedRootRef *bucket.ObjectRef) *bucket.ObjectRef {
	if !ObjectSetExpectedRootEnabled() {
		return nil
	}
	return expectedRootRef
}
