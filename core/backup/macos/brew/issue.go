package backup_macos_brew

// ParseIssue records a non-fatal syntax note such as a duplicate Brewfile entry.
type ParseIssue struct {
	// Line is the 1-based line number where the issue occurred.
	Line int
	// Message explains the issue in plain text.
	Message string
}
