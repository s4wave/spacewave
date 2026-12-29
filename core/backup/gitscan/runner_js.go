//go:build js || wasm

package backup_gitscan

import "context"

// ExecGitRunner is a stub GitRunner on js/wasm where subprocesses do not exist.
type ExecGitRunner struct{}

// NewExecGitRunner constructs a stub GitRunner on js/wasm.
func NewExecGitRunner() *ExecGitRunner {
	return &ExecGitRunner{}
}

// Run returns ErrUnsupportedPlatform on js/wasm.
func (r *ExecGitRunner) Run(_ context.Context, _ string, _ ...string) ([]byte, error) {
	return nil, ErrUnsupportedPlatform
}

// _ is a type assertion
var _ GitRunner = (*ExecGitRunner)(nil)
