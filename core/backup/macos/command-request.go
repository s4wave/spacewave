package backup_macos

// CommandRequest describes a subprocess invocation executed through CommandRunner.
type CommandRequest struct {
	// Name is the executable name or path to run.
	Name string
	// Args lists the command-line arguments passed after Name.
	Args []string
	// Env lists extra KEY=VALUE pairs appended to the current process environment.
	Env []string
	// Stdin provides optional bytes written to standard input.
	Stdin []byte
	// Dir sets the optional working directory for the subprocess.
	Dir string
}
