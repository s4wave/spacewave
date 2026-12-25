//go:build unix

package git_world

import (
	"syscall"
	"testing"
)

// TestGitCreateWorktreeReplaysAcrossUmasks checks that two devices store the
// same worktree when their processes have different umasks.
func TestGitCreateWorktreeReplaysAcrossUmasks(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0o022))
	checkWorktreeReplays(t, func(run int) {
		syscall.Umask([]int{0o022, 0o077}[run])
	})
}
