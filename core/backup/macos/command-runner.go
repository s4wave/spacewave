// Package backup_macos provides shared command execution, warning, and plist
// normalization primitives for macOS workstation backup and restore adapters.
package backup_macos

import (
	"bytes"
	"context"
	stderrors "errors"
	"os"
	"os/exec"
)

// CommandRunner executes external host commands for macOS backup adapters.
type CommandRunner interface {
	// Run executes req and returns its captured output and exit status.
	Run(ctx context.Context, req CommandRequest) (CommandResult, error)
	// LookPath resolves an executable name on PATH.
	LookPath(file string) (string, error)
}

// ExecCommandRunner executes host commands through os/exec.
type ExecCommandRunner struct{}

// NewExecCommandRunner constructs an ExecCommandRunner backed by os/exec.
func NewExecCommandRunner() *ExecCommandRunner {
	return &ExecCommandRunner{}
}

// Run executes req as an OS subprocess bound to ctx.
func (r *ExecCommandRunner) Run(ctx context.Context, req CommandRequest) (CommandResult, error) {
	// Build the subprocess command with explicit environment and I/O buffers.
	cmd := exec.CommandContext(ctx, req.Name, req.Args...) //nolint:gosec // callers invoke fixed macOS backup tools.
	if len(req.Env) > 0 {
		cmd.Env = append(os.Environ(), req.Env...)
	}
	if req.Dir != "" {
		cmd.Dir = req.Dir
	}
	if len(req.Stdin) > 0 {
		cmd.Stdin = bytes.NewReader(req.Stdin)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// Execute the command and collect captured streams and exit status.
	err := cmd.Run()
	res := CommandResult{
		Stdout: stdout.Bytes(),
		Stderr: stderr.Bytes(),
	}
	if err == nil {
		return res, nil
	}

	// Preserve context cancellation errors unwrapped and record exit codes.
	if ctx.Err() != nil {
		return res, ctx.Err()
	}
	if exitErr, ok := stderrors.AsType[*exec.ExitError](err); ok {
		res.ExitCode = exitErr.ExitCode()
	}
	return res, err
}

// LookPath resolves file on the host PATH.
func (r *ExecCommandRunner) LookPath(file string) (string, error) {
	return exec.LookPath(file)
}

// _ is a type assertion
var _ CommandRunner = ((*ExecCommandRunner)(nil))
