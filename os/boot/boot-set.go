package boot

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
)

// BootSetDir names the directory inside a unified signed image tree that holds
// the board's boot set (kernel, firmware, device tree, initramfs).
const BootSetDir = "boot-set"

// AttachBootSet copies every regular file and subdirectory of src into
// /boot-set inside image and returns the updated ObjectRef carrying the same
// inline transform.
func AttachBootSet(
	ctx context.Context,
	cs *bucket_lookup.Cursor,
	image *bucket.ObjectRef,
	src *unixfs.FSHandle,
) (*bucket.ObjectRef, error) {
	// Require a valid image ref and source boot-set handle.
	if image == nil || image.GetRootRef() == nil {
		return nil, errors.New("boot-set: image root ref is required")
	}
	if src == nil {
		return nil, errors.New("boot-set: source handle is required")
	}

	// Open a writable UnixFS view over the image's root tree.
	tree := cs.Clone()
	tree.SetRootRef(image.GetRootRef())
	wfs := unixfs_block_fs.NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, tree)
	defer wfs.Release()
	root, err := unixfs.NewFSHandle(wfs)
	if err != nil {
		return nil, err
	}
	defer root.Release()

	// Create /boot-set and copy the board's boot-set tree into it.
	ts := time.Unix(0, 0).UTC()
	dst, err := root.MkdirLookup(ctx, BootSetDir, 0o755, ts)
	if err != nil {
		return nil, errors.Wrap(err, "create boot-set dir")
	}
	defer dst.Release()
	if err := copyBootSetTree(ctx, dst, src, ts); err != nil {
		return nil, err
	}

	// Return a copy of image pointing at the new root with the same transform.
	out := image.CloneVT()
	out.RootRef = tree.GetRef().GetRootRef()
	return out, nil
}

// copyBootSetTree recursively copies directories and regular files from src
// into dst.
func copyBootSetTree(ctx context.Context, dst, src *unixfs.FSHandle, ts time.Time) error {
	// Walk every entry in src and copy subdirectories or regular files into dst.
	var entries []unixfs.FSCursorDirent
	if err := src.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		entries = append(entries, ent)
		return nil
	}); err != nil {
		return err
	}
	for _, ent := range entries {
		name := ent.GetName()
		childSrc, err := src.Lookup(ctx, name)
		if err != nil {
			return err
		}
		if ent.GetIsDirectory() {
			childDst, err := dst.MkdirLookup(ctx, name, 0o755, ts)
			if err != nil {
				childSrc.Release()
				return err
			}
			err = copyBootSetTree(ctx, childDst, childSrc, ts)
			childDst.Release()
			childSrc.Release()
			if err != nil {
				return err
			}
			continue
		}
		if ent.GetIsFile() {
			err = copyBootSetFile(ctx, dst, src, name, ts)
			childSrc.Release()
			if err != nil {
				return err
			}
			continue
		}
		childSrc.Release()
	}
	return nil
}

// copyBootSetFile streams one regular file from src into dst under name.
func copyBootSetFile(ctx context.Context, dst, src *unixfs.FSHandle, name string, ts time.Time) error {
	// Open the source file and stream it directly into dst without buffering.
	f, err := unixfs_iofs.NewFS(ctx, src).Open(name)
	if err != nil {
		return err
	}
	defer f.Close() //nolint:errcheck
	info, err := f.Stat()
	if err != nil {
		return err
	}
	return dst.MknodWithContent(ctx, name, unixfs.NewFSCursorNodeType_File(), info.Size(), f, 0o644, ts)
}
