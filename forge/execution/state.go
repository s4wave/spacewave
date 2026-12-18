package forge_execution

import (
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
)

// Validate checks the execution state is within known values.
func (s State) Validate(allowUnknown bool) error {
	if s == State_ExecutionState_UNKNOWN && allowUnknown {
		return nil
	}
	switch s {
	case State_ExecutionState_PENDING:
	case State_ExecutionState_RUNNING:
	case State_ExecutionState_COMPLETE:
	case State_ExecutionState_CANCELING:
	default:
		return errors.Wrap(ErrUnknownState, s.String())
	}

	return nil
}

// EnsureMatches checks if the state matches or returns an error.
func (s State) EnsureMatches(sts ...State) error {
	if slices.Contains(sts, s) {
		return nil
	}
	return world.NewOpRefusedError(errors.Wrapf(
		ErrUnknownState,
		"%s", s.String(),
	))
}
