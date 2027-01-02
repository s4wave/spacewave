//go:build unix

package backup_macos_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	backup_macos "github.com/s4wave/spacewave/core/backup/macos"
)

// shellBesideChild returns a request that runs a shell script beside a child
// that keeps the output open for 20 seconds, and the file the child then writes.
func shellBesideChild(t *testing.T, script string) (backup_macos.CommandRequest, string) {
	t.Helper()
	ended := filepath.Join(t.TempDir(), "ended")
	script = `(sleep 20; : >"$0") & ` + script
	return backup_macos.CommandRequest{Name: "/bin/sh", Args: []string{"-c", script, ended}}, ended
}

// requireRunning fails the test when the child of shellBesideChild has ended.
func requireRunning(t *testing.T, ended string) {
	t.Helper()
	if _, err := os.Stat(ended); !os.IsNotExist(err) {
		t.Fatalf("run waited for the child: stat = %v", err)
	}
}

// TestRunReturnsBesideBackgroundProcess checks that a process the command
// leaves holding its output does not hold up the backup.
func TestRunReturnsBesideBackgroundProcess(t *testing.T) {
	// Succeed while a child keeps the output open.
	req, ended := shellBesideChild(t, "echo done")
	res, err := backup_macos.NewExecCommandRunner().Run(t.Context(), req)
	if err != nil || string(res.Stdout) != "done\n" {
		t.Fatalf("run = %q, %v", res.Stdout, err)
	}
	requireRunning(t, ended)
}

// TestRunStopsAtDeadline checks that a timed out command returns even though
// its child keeps the output open.
func TestRunStopsAtDeadline(t *testing.T) {
	// Wait on a child past the deadline.
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	req, ended := shellBesideChild(t, "wait; echo done")
	_, err := backup_macos.NewExecCommandRunner().Run(ctx, req)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run = %v, want the deadline", err)
	}
	requireRunning(t, ended)
}
