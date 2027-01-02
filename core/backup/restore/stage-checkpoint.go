package backup_restore

// StageCheckpoint persists idempotent resume progress for one restore stage.
// It never stores secret payloads or credentials.
type StageCheckpoint struct {
	// Status is the stage's last persisted status.
	Status StageStatus
	// CompletedItems tracks finished per-item keys inside the stage so an
	// interrupted stage resumes cleanly without duplicating or re-displacing work.
	// It is sorted and holds no duplicates.
	CompletedItems []string
	// Warnings lists non-fatal warnings emitted during the stage.
	Warnings []string
	// WaitingSpaces lists delegated folders waiting on a closed owning Space.
	WaitingSpaces []WaitingSpaceFolder
	// DisplacedFiles lists existing dotfiles backed up before replacement.
	DisplacedFiles []DisplacedFile
	// Error records the last fatal stage error, if any.
	Error string
}
