//go:build !js

package git_cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/pkg/errors"
)

// hookPath returns the path of a hook, or an empty string when the checkout
// does not have it.
func (c *command) hookPath(name string) string {
	// Look in the configured directory, which is relative to the top.
	dir := c.config.get("core.hooksPath")
	rest, inHome := strings.CutPrefix(dir, "~/")
	switch {
	case dir == "":
		dir = filepath.Join(c.co.gitDir(), "hooks")
	case inHome:
		dir = filepath.Join(c.vars["HOME"], rest)
	case !filepath.IsAbs(dir):
		dir = filepath.Join(c.co.root, dir)
	}

	// Skip a file that is not executable, as Git does.
	file := filepath.Join(dir, name)
	if !isProgram(file) {
		return ""
	}
	return file
}

// runHook runs a hook at the top of the checkout. A hook that is missing
// succeeds. A hook prints to the standard error, so it cannot disturb a script
// that reads the output of the command.
func (c *command) runHook(ctx context.Context, name string, args ...string) error {
	// Find the hook.
	file := c.hookPath(name)
	if file == "" {
		return nil
	}
	environ := append(slices.Clone(c.Environ), "GIT_EDITOR=:")
	if c.co.prefix != "" {
		environ = append(environ, "GIT_PREFIX="+c.co.prefix+"/")
	}

	// Run it. A script without an interpreter line runs in the shell.
	run := func(program string, args ...string) error {
		// Send its output to the error stream.
		cmd := exec.CommandContext(ctx, program, args...) //nolint:gosec // the repository configures its hooks.
		cmd.Dir = c.co.root
		cmd.Env = environ
		cmd.Stdout, cmd.Stderr = c.Stderr, c.Stderr
		return cmd.Run()
	}
	err := run(file, args...)
	if errors.Is(err, syscall.ENOEXEC) {
		err = run("sh", append([]string{file}, args...)...)
	}

	// Refuse the command when the hook does.
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return &exitError{code: exitFailure}
	}
	return errors.Wrap(err, "run the "+name+" hook")
}

// runMessageHooks lets the hooks of a commit edit its message, and returns the
// result. The commit-msg hook runs only when verify is set.
func (c *command) runMessageHooks(ctx context.Context, message string, verify bool) (string, error) {
	// Write the message only for a hook that reads it.
	verify = verify && c.hookPath("commit-msg") != ""
	if !verify && c.hookPath("prepare-commit-msg") == "" {
		return message, nil
	}
	dir, err := os.MkdirTemp("", "spacewave-git-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "COMMIT_EDITMSG")
	if err := os.WriteFile(file, []byte(message+"\n"), 0o600); err != nil {
		return "", err
	}

	// Run the hooks in the order Git does.
	if err := c.runHook(ctx, "prepare-commit-msg", file, "message"); err != nil {
		return "", err
	}
	if verify {
		if err := c.runHook(ctx, "commit-msg", file); err != nil {
			return "", err
		}
	}
	edited, err := os.ReadFile(file) //nolint:gosec // the file was created above.
	return cleanMessage(string(edited)), err
}
