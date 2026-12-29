// Package s4wave_backup defines the World object schemas, World operations,
// and durability evaluation rules for Mac backup profiles and snapshots.
package s4wave_backup

import "github.com/pkg/errors"

var (
	// ErrSnapshotImmutable is returned when creating a BackupSnapshot at an
	// object key that already exists.
	ErrSnapshotImmutable = errors.New("backup snapshot already exists and is immutable")
	// ErrProfileRequired is returned when a MachineProfile payload is nil.
	ErrProfileRequired = errors.New("machine profile is required")
	// ErrSnapshotRequired is returned when a BackupSnapshot payload is nil.
	ErrSnapshotRequired = errors.New("backup snapshot is required")
	// ErrForbiddenFolderOverride is returned when a MachineProfile attempts to
	// back up the Spacewave state directory (~/.spacewave).
	ErrForbiddenFolderOverride = errors.New("~/.spacewave must remain excluded and locked")
)
