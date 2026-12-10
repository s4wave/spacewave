package s4wave_session

import (
	"context"

	account_settings "github.com/s4wave/spacewave/core/account/settings"
)

// SetSpaceBackup saves a backup of a Space to a storage backend on the
// daemon's device and returns it with its ID.
func (s *Session) SetSpaceBackup(ctx context.Context, backup *account_settings.SpaceBackup) (*account_settings.SpaceBackup, error) {
	resp, err := s.service.SetSpaceBackup(ctx, &SetSpaceBackupRequest{Backup: backup})
	return resp.GetBackup(), err
}

// RunSpaceBackup starts a pass of a backup, or joins the running one, and
// streams its state until the pass settles.
func (s *Session) RunSpaceBackup(ctx context.Context, backupID string) (SRPCSessionResourceService_RunSpaceBackupClient, error) {
	return s.service.RunSpaceBackup(ctx, &RunSpaceBackupRequest{BackupId: backupID})
}

// WatchSpaceBackups streams the state of every backup on the daemon's device.
func (s *Session) WatchSpaceBackups(ctx context.Context) (SRPCSessionResourceService_WatchSpaceBackupsClient, error) {
	return s.service.WatchSpaceBackups(ctx, &WatchSpaceBackupsRequest{})
}
