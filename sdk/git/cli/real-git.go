//go:build !js

package git_cli

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"

	"github.com/pkg/errors"
)

const (
	// realGitVar names the program that runs the commands this package does not
	// implement. There is no real Git when it names none.
	realGitVar = "SPACEWAVE_REAL_GIT"
	// realGitPath is where a sandbox image keeps the real Git, because this
	// command takes its place in PATH.
	realGitPath = "/usr/libexec/spacewave/git"
	// versionLine is the version reported when there is no real Git. Tools
	// parse it to learn which options they can use.
	versionLine = "git version 2.47.0.spacewave"
)

// findRealGit returns the path of the real Git, or an empty string.
func (c *command) findRealGit() string {
	// Prefer the configured program and then the one of the image.
	if name := c.vars[realGitVar]; name != "" {
		if isProgram(name) {
			return name
		}
		return ""
	}
	if isProgram(realGitPath) {
		return realGitPath
	}

	// Search PATH for a git that is not this program.
	self, _ := os.Executable()
	selfInfo, _ := os.Stat(self)
	for _, dir := range filepath.SplitList(c.vars["PATH"]) {
		name := filepath.Join(dir, "git")
		if !filepath.IsAbs(name) || !isProgram(name) {
			continue
		}
		if info, err := os.Stat(name); err == nil && !os.SameFile(info, selfInfo) {
			return name
		}
	}
	return ""
}

// isProgram reports whether name is an executable file.
func isProgram(name string) bool {
	info, err := os.Stat(name)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

// runGit runs the whole command in the real Git. Without one it returns reason,
// which says why this package did not run the command.
func (c *command) runGit(ctx context.Context, reason error) error {
	// Find the real Git.
	git := c.findRealGit()
	if git == "" {
		var exit *exitError
		if errors.As(reason, &exit) {
			return reason
		}
		return refusef("%s, and no other git is installed", reason.Error())
	}

	// Trust the checkout, which another user may own. Its .git directory is
	// read-only, so Git must not try to refresh the index.
	args := c.Args
	environ := c.Environ
	if c.co != nil {
		args = slices.Concat([]string{"-c", "safe.directory=" + c.co.root}, c.globals, []string{c.name}, c.args)
		environ = append(slices.Clone(environ), "GIT_OPTIONAL_LOCKS=0")
	}

	// Run it with the streams of this command.
	cmd := exec.CommandContext(ctx, git, args...) //nolint:gosec // the user runs git.
	cmd.Dir = c.workingDir()
	cmd.Env = environ
	cmd.Stdin, cmd.Stdout, cmd.Stderr = c.Stdin, c.Stdout, c.Stderr
	return exitWith(cmd.Run())
}

// workingDir returns the directory for a child process. When no checkout was
// found, the arguments still hold any -C option, so it is the original one.
func (c *command) workingDir() string {
	if c.co != nil {
		return c.Dir
	}
	return c.startDir
}

// exitWith converts the failure of a child process, which has already printed
// its message, to an exit code.
func exitWith(err error) error {
	// A process that did not start has printed nothing.
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return err
	}

	// A process that a signal ended has no exit code.
	code := exit.ExitCode()
	if code < 0 {
		code = exitFatal
	}
	return &exitError{code: code}
}

// version prints the version of the real Git, or of the one emulated here.
func (c *command) version(ctx context.Context) error {
	if c.findRealGit() == "" {
		c.println(versionLine)
		return nil
	}
	return c.runGit(ctx, nil)
}
