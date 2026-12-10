package resource_session

import (
	"context"

	"github.com/pkg/errors"
	account_settings "github.com/s4wave/spacewave/core/account/settings"
	provider_storage "github.com/s4wave/spacewave/core/provider/storage"
	s4wave_session "github.com/s4wave/spacewave/sdk/session"
)

// errSpaceBackupsUnsupported is returned when a provider account cannot back
// up its Spaces from this device.
var errSpaceBackupsUnsupported = errors.New("Space backups are not supported by this provider account")

// spaceBackupProvider returns the provider account's Space backups.
func (r *SessionResource) spaceBackupProvider() (provider_storage.SpaceBackupProvider, error) {
	prov, ok := r.session.GetProviderAccount().(provider_storage.SpaceBackupProvider)
	if !ok || prov == nil {
		return nil, errSpaceBackupsUnsupported
	}
	return prov, nil
}

// SetSpaceBackup saves a backup of a Space to a storage backend on this
// device.
func (r *SessionResource) SetSpaceBackup(
	ctx context.Context,
	req *s4wave_session.SetSpaceBackupRequest,
) (*s4wave_session.SetSpaceBackupResponse, error) {
	// Resolve the provider account's backups.
	prov, err := r.spaceBackupProvider()
	if err != nil {
		return nil, err
	}

	// Save the backup.
	conf, err := prov.SetSpaceBackup(ctx, req.GetBackup())
	if err != nil {
		return nil, err
	}
	return &s4wave_session.SetSpaceBackupResponse{Backup: conf}, nil
}

// RunSpaceBackup starts a pass of a backup, or joins the running one, and
// streams its state until the pass settles.
func (r *SessionResource) RunSpaceBackup(
	req *s4wave_session.RunSpaceBackupRequest,
	strm s4wave_session.SRPCSessionResourceService_RunSpaceBackupStream,
) error {
	// Resolve the provider account's backups.
	prov, err := r.spaceBackupProvider()
	if err != nil {
		return err
	}

	// Stream the pass's states.
	return prov.RunSpaceBackup(strm.Context(), req.GetBackupId(), strm.Send)
}

// WatchSpaceBackups streams the state of every backup on this device.
func (r *SessionResource) WatchSpaceBackups(
	_ *s4wave_session.WatchSpaceBackupsRequest,
	strm s4wave_session.SRPCSessionResourceService_WatchSpaceBackupsStream,
) error {
	// Resolve the provider account's backups.
	prov, err := r.spaceBackupProvider()
	if err != nil {
		return err
	}

	// Stream each changed list.
	return prov.WatchSpaceBackups(strm.Context(), func(list *account_settings.SpaceBackupList) error {
		return strm.Send(list)
	})
}
