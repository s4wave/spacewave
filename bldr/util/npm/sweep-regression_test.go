//go:build unix

package npm

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestInstallLockCancelClosesFileDescriptor(t *testing.T) {
	t.Parallel()

	// Hold the lock with one owner so the second owner blocks and cancels.
	lockPath := filepath.Join(t.TempDir(), "deps.lock")
	holder := newInstallLock(lockPath)
	if err := holder.Lock(t.Context()); err != nil {
		t.Fatalf("holder.Lock: %v", err)
	}
	defer func() { _ = holder.Unlock() }()

	// Cancel the contender after tryLock opens the file and observes EWOULDBLOCK.
	contender := newInstallLock(lockPath)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := contender.Lock(ctx); err == nil {
		t.Fatal("expected contender.Lock to fail on timeout")
	}
	if contender.file != nil {
		t.Fatal("contender.Lock leaked open lock file descriptor after cancellation")
	}
}
