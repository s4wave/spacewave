// Package backup_restore implements the resumable 6-stage Mac restore
// orchestrator, one-page preflight checklist, displaced-dotfile backup,
// graceful partial restore across closed Spaces, and checkpoint persistence.
package backup_restore

import "github.com/pkg/errors"

var (
	// ErrHomeDirRequired is returned when TargetHome / HomeDir is empty.
	ErrHomeDirRequired = errors.New("backup/restore: target home directory is required")
	// ErrSnapshotRequired is returned when no BackupSnapshot can be resolved.
	ErrSnapshotRequired = errors.New("backup/restore: backup snapshot is required")
	// ErrSourceRequired is returned when SnapshotSource is nil.
	ErrSourceRequired = errors.New("backup/restore: snapshot source is required")
	// ErrSpaceClosed is returned when an owning Space is closed or inaccessible.
	ErrSpaceClosed = errors.New("backup/restore: owning Space is closed or inaccessible")
	// ErrSnapshotMismatch is returned when an existing checkpoint belongs to a different snapshot.
	ErrSnapshotMismatch = errors.New("backup/restore: checkpoint belongs to a different snapshot")
	// ErrSymlinkEscape is returned when a restore path traverses a symlink or escapes HomeDir.
	ErrSymlinkEscape = errors.New("backup/restore: path escapes target home directory")
	// ErrForbiddenPath is returned when a restore path targets ~/.spacewave/.
	ErrForbiddenPath = errors.New("backup/restore: refusing to write into ~/.spacewave")
	// ErrNotConfirmed is returned when the user declines the preflight checklist.
	ErrNotConfirmed = errors.New("backup/restore: restore cancelled before writing")
)
