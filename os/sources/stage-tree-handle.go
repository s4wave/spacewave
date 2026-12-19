package os_sources

import (
	"context"
	"io"
	"path"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
)

// StageTreeHandle references a completed Forge Sandbox UnixFS output tree
// without buffering its files in memory. Callers stream files on demand via
// WithFile or ImportTarFromUnixFS.
type StageTreeHandle struct {
	// WorldState reads the UnixFS blocks of the published output tree.
	WorldState world.WorldState
	// RootRef is the content-addressed root BlockRef of the output tree.
	RootRef *block.BlockRef
	// TreeName names the declared Forge Sandbox output tree (for example, "staged").
	TreeName string
	// JobKey records the unique Forge Job key that produced this tree.
	JobKey string
}

// WithFile opens relPath inside h as a streaming io.Reader within a single
// WorldState storage access and passes it to fn without buffering the file.
func (h *StageTreeHandle) WithFile(ctx context.Context, relPath string, fn func(r io.Reader) error) error {
	// Require valid handle fields and a non-empty relative path.
	if h == nil || h.WorldState == nil || h.RootRef == nil || h.RootRef.GetEmpty() {
		return errors.Wrap(ErrSandboxFailed, "stage tree handle has empty world state or root ref")
	}
	clean := strings.TrimPrefix(path.Clean("/"+relPath), "/")
	if clean == "" || clean == "." {
		return errors.Wrap(ErrInvalidPin, "stage tree file path is required")
	}

	// Stream the file directly from UnixFS inside one storage read scope.
	return h.WorldState.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open a read-only UnixFS handle at h.RootRef.
		treeCs := cs.Clone()
		treeCs.SetRootRef(h.RootRef)
		rfs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCs, nil)
		defer rfs.Release()
		handle, err := unixfs.NewFSHandle(rfs)
		if err != nil {
			return err
		}
		defer handle.Release()

		// Open clean as a streaming file and invoke fn without full-file buffering.
		f, err := unixfs_iofs.NewFS(ctx, handle).Open(clean)
		if err != nil {
			return errors.Wrapf(ErrSandboxFailed, "open staged output %q: %v", clean, err)
		}
		defer f.Close() //nolint:errcheck
		return fn(f)
	})
}

// ReadFileBounded reads a small metadata file from h up to maxBytes, failing
// closed with ErrArtifactTooLarge if the file exceeds maxBytes.
func (h *StageTreeHandle) ReadFileBounded(ctx context.Context, relPath string, maxBytes int64) ([]byte, error) {
	// Stream through ReadBounded inside WithFile.
	var data []byte
	err := h.WithFile(ctx, relPath, func(r io.Reader) error {
		var rErr error
		data, rErr = ReadBounded(r, maxBytes, relPath)
		return rErr
	})
	return data, err
}
