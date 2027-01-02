//go:build unix

package os_kconfig_native

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRunNativeCommandReturnsWhenCanceledWithBackgroundChild requires a
// canceled command to return while a child it started still holds its output.
func TestRunNativeCommandReturnsWhenCanceledWithBackgroundChild(t *testing.T) {
	// Cancel a shell that waits on a child sharing its stdout and stderr.
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	dir := t.TempDir()
	if _, err := runNativeCommand(ctx, dir, nil, "sh", "-c", "(sleep 20; echo >child-done) & wait"); err == nil {
		t.Fatal("a canceled command reported success")
	}

	// Require the return before the child finished.
	if _, err := os.Stat(filepath.Join(dir, "child-done")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the canceled command waited for its background child: %v", err)
	}
}
