//go:build !js

package spacewave_cli

import (
	"context"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// backupRestoreRuntime bundles the opened SnapshotSource, CrossSpaceRestorer,
// DeviceRetirer, and cleanup callback for one spacewave backup restore run.
type backupRestoreRuntime struct {
	// source supplies the BackupSnapshot, portable secrets, UnixFS trees, and macOS manifests.
	source backup_restore.SnapshotSource
	// crossSpace checks and restores delegated CrossSpaceRef folders.
	crossSpace backup_restore.CrossSpaceRestorer
	// retirer retires the lost Device under the operator's Session after confirmation.
	retirer backup_restore.DeviceRetirer
	// runner optionally overrides the host CommandRunner (for tests).
	runner backup_macos.CommandRunner
	// hostOS optionally overrides runtime.GOOS (for tests).
	hostOS string
	// afterStage optionally runs after each completed stage (for interruption tests).
	afterStage func(stage backup_restore.StageID) error
	// release cleans up mounted Spaces, Session handles, or MountedBackup resources.
	release func()
}

// sessionDeviceRetirer adapts an authenticated Session to backup_restore.DeviceRetirer.
type sessionDeviceRetirer struct {
	// sess is the operator's mounted Session.
	sess *s4wave_session.Session
}

// RetireDevice revokes deviceObjectKey inside spaceID and marks it retired.
func (r *sessionDeviceRetirer) RetireDevice(ctx context.Context, spaceID, deviceObjectKey string) error {
	_, err := r.sess.RetireDevice(ctx, &s4wave_session.RetireDeviceRequest{
		ResourceId:      spaceID,
		DeviceObjectKey: deviceObjectKey,
	})
	return err
}

// _ is a type assertion
var _ backup_restore.DeviceRetirer = ((*sessionDeviceRetirer)(nil))
