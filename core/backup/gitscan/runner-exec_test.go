//go:build unix

package backup_gitscan_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	backup_gitscan "github.com/s4wave/spacewave/core/backup/gitscan"
)

// useFakeGit puts a shell script named git first on PATH.
func useFakeGit(t *testing.T, script string) {
	t.Helper()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// useFakeGitBesideChild puts a git on PATH that runs a shell script beside a
// child that keeps the output open for 20 seconds. It returns the file the child
// then writes.
func useFakeGitBesideChild(t *testing.T, script string) string {
	t.Helper()
	ended := filepath.Join(t.TempDir(), "ended")
	useFakeGit(t, "(sleep 20; : >'"+ended+"') &\n"+script)
	return ended
}

// requireRunning fails the test when the child of the fake git has ended.
func requireRunning(t *testing.T, ended string) {
	t.Helper()
	if _, err := os.Stat(ended); !os.IsNotExist(err) {
		t.Fatalf("run waited for the child: stat = %v", err)
	}
}

// TestExecGitRunnerReturnsBesideBackgroundProcess checks that a process git
// leaves holding its output does not hold up the scan.
func TestExecGitRunnerReturnsBesideBackgroundProcess(t *testing.T) {
	// Succeed while a child keeps the output open.
	ended := useFakeGitBesideChild(t, "echo done")
	out, err := backup_gitscan.NewExecGitRunner().Run(t.Context(), t.TempDir(), "status")
	if err != nil || string(out) != "done\n" {
		t.Fatalf("run = %q, %v", out, err)
	}
	requireRunning(t, ended)
}

// TestExecGitRunnerStopsAtDeadline checks that a timed out git returns even
// though its child keeps the output open.
func TestExecGitRunnerStopsAtDeadline(t *testing.T) {
	// Wait on a child past the deadline.
	ended := useFakeGitBesideChild(t, "wait; echo done")
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err := backup_gitscan.NewExecGitRunner().Run(ctx, t.TempDir(), "status")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run = %v, want the deadline", err)
	}
	requireRunning(t, ended)
}

// TestExecGitRunnerTakesNoOptionalLocks checks that a scan does not lock the
// index against the user's own git commands.
func TestExecGitRunnerTakesNoOptionalLocks(t *testing.T) {
	useFakeGit(t, `echo "$GIT_OPTIONAL_LOCKS"`)
	out, err := backup_gitscan.NewExecGitRunner().Run(t.Context(), t.TempDir(), "status")
	if err != nil || string(out) != "0\n" {
		t.Fatalf("GIT_OPTIONAL_LOCKS = %q, %v, want 0", out, err)
	}
}
