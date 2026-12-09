package os_container

// ExecResult holds the combined output, exit status, and cleanup receipt of
// one namespace container execution.
type ExecResult struct {
	// Output holds the combined stdout and stderr emitted by the container.
	Output string
	// ExitCode is the process exit code, or -1 if the process did not exit
	// normally.
	ExitCode int
	// Cleanup records confirmed process stop and unmount-before-close facts.
	Cleanup ExecCleanup
}
