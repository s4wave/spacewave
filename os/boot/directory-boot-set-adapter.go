package boot

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// DirectoryBootSetAdapter stages a board's boot set into a local directory
// layout (<dir>/active, <dir>/trial, <dir>/prev) using synced temporary writes
// and atomic renames so the previously accepted boot set stays intact for
// rollback.
type DirectoryBootSetAdapter struct {
	// baseDir holds the active, trial, and prev boot-set directories.
	baseDir string
}

// NewDirectoryBootSetAdapter constructs a DirectoryBootSetAdapter rooted at
// baseDir.
func NewDirectoryBootSetAdapter(baseDir string) (*DirectoryBootSetAdapter, error) {
	if baseDir == "" {
		return nil, errors.New("boot-set: base directory is required")
	}
	return &DirectoryBootSetAdapter{baseDir: baseDir}, nil
}

// StageBootSet writes src into a synced temporary directory and atomically
// publishes it at <baseDir>/trial without modifying <baseDir>/active.
func (a *DirectoryBootSetAdapter) StageBootSet(ctx context.Context, src *unixfs.FSHandle) error {
	// Ensure baseDir exists and write into a fresh staging directory.
	if err := os.MkdirAll(a.baseDir, 0o755); err != nil { //nolint:gosec // boot-set directory owned by init
		return err
	}
	tmp, err := os.MkdirTemp(a.baseDir, "stage-*")
	if err != nil {
		return err
	}
	if err := exportDirSynced(ctx, tmp, src); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}

	// Replace any stale trial directory atomically and sync baseDir.
	trialPath := filepath.Join(a.baseDir, "trial")
	if err := os.RemoveAll(trialPath); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	if err := os.Rename(tmp, trialPath); err != nil {
		_ = os.RemoveAll(tmp)
		return err
	}
	return syncDir(a.baseDir)
}

// RollbackBootSet removes any failed <baseDir>/trial directory while leaving
// <baseDir>/active intact.
func (a *DirectoryBootSetAdapter) RollbackBootSet(_ context.Context) error {
	// Drop the failed trial directory and sync baseDir.
	if err := os.RemoveAll(filepath.Join(a.baseDir, "trial")); err != nil {
		return err
	}
	return syncDir(a.baseDir)
}

// exportDirSynced recursively writes directories and regular files from src
// into dstDir, syncing every file and directory to disk.
func exportDirSynced(ctx context.Context, dstDir string, src *unixfs.FSHandle) error {
	// Enumerate src entries before recursing.
	var entries []unixfs.FSCursorDirent
	if err := src.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		entries = append(entries, ent)
		return nil
	}); err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.GetName()
		dstPath := filepath.Join(dstDir, name)
		if ent.GetIsDirectory() {
			if err := os.MkdirAll(dstPath, 0o755); err != nil { //nolint:gosec // boot-set subdir
				return err
			}
			child, err := src.Lookup(ctx, name)
			if err != nil {
				return err
			}
			err = exportDirSynced(ctx, dstPath, child)
			child.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsFile() {
			if err := copyFileSynced(ctx, dstPath, src, name); err != nil {
				return err
			}
		}
	}
	return syncDir(dstDir)
}

// copyFileSynced streams one file from src into dstPath and calls Sync.
func copyFileSynced(ctx context.Context, dstPath string, src *unixfs.FSHandle, name string) error {
	// Stream file content from UnixFS to disk and flush before closing.
	in, err := unixfs_iofs.NewFS(ctx, src).Open(name)
	if err != nil {
		return err
	}
	defer in.Close()                                                            //nolint:errcheck
	out, err := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644) //nolint:gosec // boot-set file
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	if err := out.Sync(); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// syncDir opens dir and calls Sync so directory entry updates are durable.
func syncDir(dir string) error {
	// Open the directory descriptor and flush its entries to disk.
	d, err := os.Open(dir) //nolint:gosec // local directory managed by boot adapter
	if err != nil {
		return err
	}
	err = d.Sync()
	_ = d.Close()
	return err
}

// _ is a type assertion.
var _ BootSetAdapter = (*DirectoryBootSetAdapter)(nil)
