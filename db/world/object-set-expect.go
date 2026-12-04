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

// ObjectRootMovedError refuses a root set whose expected root is not the root
// the World holds: another writer moved the object after this writer read it.
// It is a supersession, so the writer reads again and rebuilds its root. It
// names the object and both roots so a refusal at replay can be traced.
type ObjectRootMovedError struct {
	// Key is the object key.
	Key string
	// Expected is the root the writer read.
	Expected *bucket.ObjectRef
	// Held is the root the World holds.
	Held *bucket.ObjectRef
}

// Error describes the refused set.
func (e *ObjectRootMovedError) Error() string {
	return "object " + e.Key + " root moved: expected " +
		e.Expected.GetRootRef().MarshalString() + ", held " +
		e.Held.GetRootRef().MarshalString() + ": " + ErrSuperseded.Error()
}

// Unwrap returns ErrSuperseded.
func (e *ObjectRootMovedError) Unwrap() error {
	return ErrSuperseded
}
