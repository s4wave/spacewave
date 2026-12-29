//go:build !js && !wasm

package backup_restore_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"

	backup_restore "github.com/s4wave/spacewave/core/backup/restore"
	s4wave_backup "github.com/s4wave/spacewave/sdk/backup"
)

// failOnceGitCloner writes partial files into the staging directory and fails
// on its first call, then delegates to inner on subsequent calls.
type failOnceGitCloner struct {
	// inner handles clones after the first simulated failure.
	inner backup_restore.GitCloner
	// failedOnce records whether the simulated mid-clone failure has already fired.
	failedOnce atomic.Bool
}

// CloneCheckout fails once after writing partial data into destDir, then delegates.
func (f *failOnceGitCloner) CloneCheckout(ctx context.Context, rec *s4wave_backup.GitCheckoutRecord, destDir string) error {
	// Simulate a mid-clone interruption after creating partial files in destDir.
	if f.failedOnce.CompareAndSwap(false, true) {
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			return err
		}
		_ = os.WriteFile(filepath.Join(destDir, "partial.tmp"), []byte("partial"), 0o600)
		return errors.New("simulated network drop mid-clone")
	}
	return f.inner.CloneCheckout(ctx, rec, destDir)
}

// _ is a type assertion
var _ backup_restore.GitCloner = ((*failOnceGitCloner)(nil))
