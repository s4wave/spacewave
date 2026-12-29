package backup_restore

// DisplacedFile records an existing dotfile that was moved to a timestamped
// backup directory instead of being overwritten.
type DisplacedFile struct {
	// OriginalRelPath is the home-relative path of the displaced file.
	OriginalRelPath string
	// BackupPath is the absolute path where the original file was moved.
	BackupPath string
}
