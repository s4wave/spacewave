//go:build !js && !wasip1

package spacewave_cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	volume_s4db "github.com/s4wave/spacewave/db/volume/s4db"
	"github.com/sirupsen/logrus"
)

// prewarmStateRootVolumes briefly opens each .s4wave Volume under statePath
// read-only (excluding runtime-lock.s4wave) to fault its superblock, manifest,
// and index pages into the OS page cache while an outgoing daemon still owns
// the writer lock, then immediately closes every handle so zero reader slots
// or in-process file claims remain held before writable startup.
func prewarmStateRootVolumes(ctx context.Context, le *logrus.Entry, statePath string) int {
	// Resolve statePath and list .s4wave Volume files without failing startup on errors.
	if strings.TrimSpace(statePath) == "" {
		return 0
	}
	entries, err := os.ReadDir(statePath)
	if err != nil {
		return 0
	}

	// Open each .s4wave file read-only through a short-lived ReadOnlyPool and close immediately.
	pool := volume_s4db.NewReadOnlyPool(le, volume_s4db.DefaultReadOnlyCacheBytes)
	defer func() { _ = pool.Close() }()
	warmed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".s4wave") || name == statePathLeaseFile {
			continue
		}
		if ctx.Err() != nil {
			break
		}
		fullPath := filepath.Join(statePath, name)
		id, statErr := volume_s4db.StatVolumeIdentity(strings.TrimSuffix(name, ".s4wave"), fullPath)
		if statErr != nil {
			continue
		}
		if _, openErr := pool.OpenRawDB(id); openErr == nil {
			warmed++
		}
	}
	return warmed
}
