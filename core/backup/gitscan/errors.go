// Package backup_gitscan inspects Git checkouts, linked worktrees, and
// .gitmodules submodules (keyed by path) with bounded concurrency and
// per-repository timeouts.
package backup_gitscan

import "github.com/pkg/errors"

var (
	// ErrUnsupportedPlatform is returned when a host-only Git subprocess runner
	// is invoked on js/wasm.
	ErrUnsupportedPlatform = errors.New("gitscan: git subprocess scanning is unsupported on js/wasm")
	// ErrGitCommandFailed is returned when a git inspection command fails.
	ErrGitCommandFailed = errors.New("gitscan: git command failed")
)
