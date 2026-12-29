package backup_macos_brew

// Document holds the parsed entries, hash, and issues from a Brewfile.
type Document struct {
	// Entries lists every directive in source order.
	Entries []Entry
	// Issues lists non-fatal findings such as duplicate directives.
	Issues []ParseIssue
	// SHA256 holds the lowercase hex SHA-256 digest of the raw Brewfile text.
	SHA256 string
}
