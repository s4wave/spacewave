package backup_macos

// CommandResult carries the captured outputs and exit status of a subprocess call.
type CommandResult struct {
	// Stdout holds the bytes written to standard output.
	Stdout []byte
	// Stderr holds the bytes written to standard error.
	Stderr []byte
	// ExitCode holds the process exit status, or 0 on success.
	ExitCode int
}
