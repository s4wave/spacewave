//go:build !js && !wasm

package backup_gitscan

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strings"

	"github.com/pkg/errors"
)

// ExecGitRunner invokes the host git binary with repository environment
// overrides stripped so linked worktrees and nested repositories inspect only
// their target directory.
type ExecGitRunner struct{}

// NewExecGitRunner constructs a subprocess GitRunner.
func NewExecGitRunner() *ExecGitRunner {
	return &ExecGitRunner{}
}

// Run executes git with args in dir and returns stdout.
func (r *ExecGitRunner) Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	// Build a clean environment without inherited GIT_DIR or interactive prompts.
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = cleanGitEnv()
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	// Run git and wrap non-context errors with redacted stderr output.
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		errMsg := strings.TrimSpace(stderr.String())
		if errMsg != "" {
			return nil, errors.Wrapf(ErrGitCommandFailed, "git %s: %s (%v)", strings.Join(args, " "), errMsg, err)
		}
		return nil, errors.Wrapf(ErrGitCommandFailed, "git %s: %v", strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

// cleanGitEnv returns the host environment stripped of repository overrides
// that would redirect git away from cmd.Dir.
func cleanGitEnv() []string {
	// Copy the host environment while dropping GIT_* directory overrides.
	env := os.Environ()
	out := make([]string, 0, len(env)+2)
	for _, kv := range env {
		if strings.HasPrefix(kv, "GIT_DIR=") ||
			strings.HasPrefix(kv, "GIT_WORK_TREE=") ||
			strings.HasPrefix(kv, "GIT_INDEX_FILE=") ||
			strings.HasPrefix(kv, "GIT_OBJECT_DIRECTORY=") ||
			strings.HasPrefix(kv, "GIT_ALTERNATE_OBJECT_DIRECTORIES=") {
			continue
		}
		out = append(out, kv)
	}

	// Disable interactive prompts and normalize locale for porcelain parsing.
	out = append(out, "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	return out
}

// _ is a type assertion
var _ GitRunner = (*ExecGitRunner)(nil)
