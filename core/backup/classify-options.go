package core_backup

import s4wave_backup "github.com/s4wave/spacewave/sdk/backup"

// ClassifyOptions configures automatic home-folder classification.
type ClassifyOptions struct {
	// ExistingProfile preserves user-confirmed FolderRule choices across runs,
	// except for forbidden Spacewave state directories which stay locked out.
	ExistingProfile *s4wave_backup.MachineProfile
	// SpaceFolders lists folders known to belong to another Space.
	SpaceFolders []KnownSpaceFolder
	// PersonalSpaceID is the ID of the Personal Backup Space itself.
	PersonalSpaceID string
	// ExtraForbiddenRoots adds additional paths refused alongside ~/.spacewave/.
	ExtraForbiddenRoots []string
	// NeedsChoiceNames names additional top-level folders kept out until the
	// user picks a disposition.
	NeedsChoiceNames []string
}
