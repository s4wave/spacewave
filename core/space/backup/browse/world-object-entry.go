// Package space_backup_browse defines the read-only inspection record types
// returned when browsing a mounted Space backup.
package space_backup_browse

const (
	// ObjectKindUnixFS classifies a UnixFS filesystem World object.
	ObjectKindUnixFS = "unixfs"
	// ObjectKindGitRepo classifies a git/repo World object.
	ObjectKindGitRepo = "git"
	// ObjectKindSecret classifies a spacewave/secret World object.
	ObjectKindSecret = "secret"
	// ObjectKindOther classifies any other typed World object.
	ObjectKindOther = "other"
)

// WorldObjectEntry describes one typed World object in a mounted backup.
type WorldObjectEntry struct {
	// Key is the World object key.
	Key string
	// Kind classifies the object as unixfs, git, secret, or other.
	Kind string
	// Types lists the sorted World type IDs attached to the object.
	Types []string
	// Summary gives a short human-readable status note for the object.
	Summary string
}
