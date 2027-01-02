package space_backup_browse

// GitRepoSummary describes the read-only metadata of a git/repo World object.
type GitRepoSummary struct {
	// ObjectKey is the World object key of the Git repository.
	ObjectKey string
	// Head describes HEAD as either a symbolic ref or a detached commit hash.
	Head string
	// Refs lists all non-HEAD references in sorted order.
	Refs []GitRefEntry
}
