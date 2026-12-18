package forge_task

import (
	"slices"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_value "github.com/s4wave/spacewave/forge/value"
)

// ErrUnknownState is returned if the state was unknown/unhandled.
var ErrUnknownState = errors.New("unexpected or unhandled state")

// validate checks the execution state is within known values.
func (s State) validate(allowUnknown bool) error {
	if s == State_TaskState_UNKNOWN {
		if allowUnknown {
			return nil
		}
	}

	switch s {
	case State_TaskState_PENDING:
	case State_TaskState_RUNNING:
	case State_TaskState_CHECKING:
	case State_TaskState_COMPLETE:
	case State_TaskState_RETRY:
	default:
		return errors.Wrap(ErrUnknownState, s.String())
	}

	return nil
}

// EnsureMatches checks if the state matches or returns an error.
func (s State) EnsureMatches(sts ...State) error {
	if !slices.Contains(sts, s) {
		return world.NewOpRefusedError(errors.Wrapf(
			forge_value.ErrUnknownState,
			"%s", s.String(),
		))
	}
	return nil
}
