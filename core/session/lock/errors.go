package session_lock

import "github.com/pkg/errors"

var (
	// ErrDamagedLock is returned when persisted session lock files are
	// incomplete, conflicting, or carry invalid parameters.
	ErrDamagedLock = errors.New("session lock: damaged lock files")
)
