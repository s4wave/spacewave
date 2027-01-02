package space_backup_browse

// GitRefEntry describes one Git reference inside a git/repo World object.
type GitRefEntry struct {
	// Name is the full reference name (such as refs/heads/main).
	Name string
	// Target is the commit hash or symbolic target of the reference.
	Target string
}
