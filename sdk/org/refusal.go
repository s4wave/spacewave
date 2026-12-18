package s4wave_org

import (
	"errors"

	"github.com/s4wave/spacewave/db/world"
)

// OrgOpRefusedError is an organization operation refused by the OrgState it
// applies to: a decision from the operation and that state alone, such as a
// member that already exists or an invite that is not found. Every replica
// that applies the operation to the same state refuses it the same way.
//
// The organization body is applied both as a SharedObject operation on
// OrgState, which has no World, and as a World operation on an org object.
// This type is the refusal of the shared state apply. The World operations
// convert it with refuseWorldOp, so a SharedObject apply never returns a World
// type.
type OrgOpRefusedError struct {
	// Err is the refusal.
	Err error
}

// Error returns the refusal message.
func (e *OrgOpRefusedError) Error() string { return e.Err.Error() }

// Unwrap returns the refusal.
func (e *OrgOpRefusedError) Unwrap() error { return e.Err }

// newOrgOpRefusedError returns an *OrgOpRefusedError wrapping err.
func newOrgOpRefusedError(err error) error {
	return &OrgOpRefusedError{Err: err}
}

// IsOrgOpRefusedError reports whether err is or wraps an *OrgOpRefusedError.
func IsOrgOpRefusedError(err error) bool {
	var refused *OrgOpRefusedError
	return errors.As(err, &refused)
}

// refuseWorldOp returns err as a *world.OpRefusedError when it is an
// organization refusal, and err unchanged otherwise, so a failure that is not
// a decision of the operation and its state, such as a random source error,
// stays a system error.
func refuseWorldOp(err error) error {
	if IsOrgOpRefusedError(err) {
		return world.NewOpRefusedError(err)
	}
	return err
}
