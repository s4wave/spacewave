package backup_restore

import (
	"context"

	backup_macos_launchagent "github.com/s4wave/spacewave/core/backup/macos/launchagent"
	backup_macos_preferences "github.com/s4wave/spacewave/core/backup/macos/preferences"
	backup_macos_toolchain "github.com/s4wave/spacewave/core/backup/macos/toolchain"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
	s4wave_space "github.com/s4wave/spacewave/sdk/space"
)

// SnapshotSource supplies a BackupSnapshot, portable secrets, UnixFS trees,
// and optional macOS app/settings manifests to the restore Orchestrator.
type SnapshotSource interface {
	// BackupSpaceID returns the Personal Backup Space identifier.
	BackupSpaceID() string
	// Snapshot loads the target BackupSnapshot metadata.
	Snapshot(ctx context.Context) (*s4wave_backup.BackupSnapshot, error)
	// ListSecrets returns metadata for restorable portable secrets and manual
	// actions for hardware-bound or skipped secrets without reading payloads.
	ListSecrets(ctx context.Context) ([]SecretItem, []ManualAction, error)
	// ReadSecret returns the raw plaintext bytes for objectKey. Callers must
	// scrub the returned slice immediately after writing it with 0600 permissions.
	ReadSecret(ctx context.Context, objectKey string) ([]byte, error)
	// RestoreUnixFS extracts objectKey (and optional subpath inside it) to
	// destPath preserving permissions, symlinks, and non-ephemeral xattrs.
	RestoreUnixFS(ctx context.Context, objectKey, subpath, destPath string) error
	// ReadBrewfile returns the captured Brewfile text, if present.
	ReadBrewfile(ctx context.Context) (string, bool, error)
	// ReadToolchainManifest returns the captured language toolchain manifest, if present.
	ReadToolchainManifest(ctx context.Context) (*backup_macos_toolchain.Manifest, bool, error)
	// ReadPreferences returns all captured macOS preference domains, if present.
	ReadPreferences(ctx context.Context) ([]backup_macos_preferences.Domain, error)
	// ReadLaunchAgents returns all captured user-authored LaunchAgents, if present.
	ReadLaunchAgents(ctx context.Context) ([]backup_macos_launchagent.Agent, error)
}

// CrossSpaceRestorer checks owning-Space accessibility and restores delegated
// CrossSpaceRef folders under the operator's authenticated Session.
type CrossSpaceRestorer interface {
	// CheckSpaceAccess reports whether spaceID is currently open to the Session.
	CheckSpaceAccess(ctx context.Context, spaceID string) SpaceAccessStatus
	// RestoreCrossSpace restores ref into destDir (checking out branch when
	// applicable). It returns ErrSpaceClosed when ref.SpaceId is closed.
	RestoreCrossSpace(ctx context.Context, ref *s4wave_space.CrossSpaceRef, destDir string, branch string) error
}

// GitCloner clones standalone Git checkouts and submodules in Stage 6.
type GitCloner interface {
	// CloneCheckout clones rec into destDir at its recorded pushed commit or branch.
	CloneCheckout(ctx context.Context, rec *s4wave_backup.GitCheckoutRecord, destDir string) error
}

// DeviceRetirer retires a lost Device under the operator's Session after
// explicit user confirmation.
type DeviceRetirer interface {
	// RetireDevice revokes deviceObjectKey inside spaceID and marks it retired.
	RetireDevice(ctx context.Context, spaceID, deviceObjectKey string) error
}
