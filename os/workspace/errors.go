package os_workspace

import "github.com/pkg/errors"

var (
	// ErrRevisionConflict is returned when SaveWorkspaceOp's expected_revision
	// does not match the current stored workspace draft_revision.
	ErrRevisionConflict = errors.New("workspace: revision conflict")
	// ErrWorkspaceNotFound is returned when a requested os/workspace object does not exist.
	ErrWorkspaceNotFound = errors.New("workspace: not found")
	// ErrStaleDraftRevision is returned when a solve result belongs to an older draft revision.
	ErrStaleDraftRevision = errors.New("workspace: stale draft revision")
	// ErrUnsavedConflicts is returned when saving a draft that still has blocking conflicts.
	ErrUnsavedConflicts = errors.New("workspace: cannot save with unresolved conflicts")
	// ErrRoundtripUnverified is returned when saving a draft whose Kconfig round trip is unverified.
	ErrRoundtripUnverified = errors.New("workspace: Kconfig round-trip verification required before save")
	// ErrWrongObjectType is returned when SaveWorkspaceOp targets an existing World object of another type.
	ErrWrongObjectType = errors.New("workspace: target World object has a different type")
	// ErrInvalidObjectKey is returned when SaveWorkspaceOp carries a malformed World object key.
	ErrInvalidObjectKey = errors.New("workspace: invalid object key")
)
