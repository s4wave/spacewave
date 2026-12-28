package resource_git

// CommitSnapshot holds snapshot data for a single commit.
type CommitSnapshot struct {
	// Hash is the commit hash.
	Hash string
	// Message is the commit message.
	Message string
	// AuthorName is the author name.
	AuthorName string
	// AuthorEmail is the author email.
	AuthorEmail string
	// AuthorTimestamp is the author time as Unix seconds.
	AuthorTimestamp int64
}
