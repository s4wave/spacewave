// Package forge_lib_util_inputfs reads a Forge input that holds a UnixFS tree,
// and stores a directory as such a tree for an output.
package forge_lib_util_inputfs

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	unixfs_checkout "github.com/s4wave/spacewave/db/unixfs/checkout"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

// Open returns a read-only handle on the UnixFS directory the named input
// holds. The handle reads through a clone of cs, so the handle is valid only
// within the storage access that produced cs. The caller releases the handle.
func Open(
	ctx context.Context,
	cs *bucket_lookup.Cursor,
	inputVals forge_target.InputMap,
	name string,
) (*unixfs.FSHandle, error) {
	// Resolve the input to the root of its tree.
	ref, err := inputVals.ObjectRef(name)
	if err != nil {
		return nil, err
	}

	// Read the tree through a cursor at its root with no writer.
	inputCs := cs.Clone()
	inputCs.SetRootRef(ref.GetRootRef())
	fs := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, inputCs, nil)
	handle, err := unixfs.NewFSHandle(fs)
	if err != nil {
		fs.Release()
		return nil, errors.Wrapf(err, "input %q", name)
	}
	return handle, nil
}

// Checkout writes the UnixFS directory the named input holds to dir on disk,
// replacing whatever dir held.
func Checkout(
	ctx context.Context,
	cs *bucket_lookup.Cursor,
	inputVals forge_target.InputMap,
	name, dir string,
) error {
	handle, err := Open(ctx, cs, inputVals, name)
	if err != nil {
		return err
	}
	defer handle.Release()
	return errors.Wrapf(unixfs_checkout.Checkout(ctx, dir, handle, nil), "check out input %q", name)
}

// ValidateName checks that name can identify an input's directory under a
// checkout root: non-empty, one path element, and not hidden. The directory's
// path becomes part of runtimes' option lists, so name also holds no comma or
// control character.
func ValidateName(name string) error {
	if name == "" || strings.ContainsAny(name, "/\\") || strings.HasPrefix(name, ".") ||
		strings.ContainsFunc(name, func(r rune) bool { return r == ',' || unicode.IsControl(r) }) {
		return errors.Errorf("input must be a plain name: %q", name)
	}
	return nil
}

// CheckoutAll writes each named input to dir/<name> in the order given, all
// within one storage access of handle.
func CheckoutAll(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	inputVals forge_target.InputMap,
	dir string,
	names []string,
) error {
	if len(names) == 0 {
		return nil
	}
	return handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		for _, name := range names {
			if err := Checkout(ctx, cs, inputVals, name, filepath.Join(dir, name)); err != nil {
				return err
			}
		}
		return nil
	})
}

// File returns the path of the regular file name in the tree that CheckoutAll
// wrote to dir. It refuses a symbolic link at any element of name, since the
// link's target may be a file of the Worker's host. The tree must have no other
// writer, or the file could change after the check.
func File(dir, name string) (string, error) {
	// Refuse a name that leaves the tree.
	if !filepath.IsLocal(name) {
		return "", errors.Errorf("input file must be a path in the input: %q", name)
	}

	// Check each element from the tree's root down.
	elems := strings.Split(filepath.Clean(name), string(filepath.Separator))
	path := dir
	for i, elem := range elems {
		path = filepath.Join(path, elem)
		info, err := os.Lstat(path)
		if err != nil {
			return "", err
		}
		if last := i == len(elems)-1; last && !info.Mode().IsRegular() || !last && !info.IsDir() {
			return "", errors.Errorf("input file %q: %q is %s", name, elem, info.Mode().Type())
		}
	}
	return path, nil
}

// StoreDir writes the directory dir as a UnixFS tree into the Execution's
// World stage and returns its root, the value an output carries and a later
// input checks out. File contents stream through the blob builder. Symbolic
// links are skipped, never followed, so a tree written by a container cannot
// reach a host file. dir itself must be a directory, not a link.
func StoreDir(ctx context.Context, handle forge_target.ExecControllerHandle, dir string) (*block.BlockRef, error) {
	// Refuse a missing directory or a link in its place.
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		if err == nil {
			err = errors.Errorf("is %s, not a directory", info.Mode().Type())
		}
		return nil, errors.Wrap(err, dir)
	}

	return storeTree(ctx, handle, os.DirFS(dir))
}

// StoreOutputTree streams a completed sandbox output into UnixFS. Reject
// unsupported entries instead of silently publishing a partial artifact.
// The caller owns the directory and must stop all writers before capture.
func StoreOutputTree(ctx context.Context, handle forge_target.ExecControllerHandle, dir string) (*block.BlockRef, error) {
	// Refuse a top-level link before opening a confined filesystem.
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.Errorf("%s is not a directory", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return storeTree(ctx, handle, outputFS{FS: root.FS()})
}

// outputFS validates each directory in the importer's existing traversal.
type outputFS struct{ fs.FS }

// ReadDir refuses links and special files the regular importer would skip.
func (o outputFS) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(o.FS, name)
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		if !entry.IsDir() && !entry.Type().IsRegular() {
			return nil, errors.Errorf("unsupported sandbox output entry %s/%s", name, entry.Name())
		}
	}
	return entries, nil
}

// storeTree writes one UnixFS root into the execution stage.
func storeTree(ctx context.Context, handle forge_target.ExecControllerHandle, src fs.FS) (*block.BlockRef, error) {
	// Build the tree under the Execution's World stage and write it.
	var root *block.BlockRef
	err := handle.AccessStorage(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Import the directory, then write its blocks and keep the root.
		btx, bcs := cs.BuildTransactionAtRef(nil, nil)
		if err := unixfs_block.CreateFromFS(ctx, bcs, src, handle.GetTimestamp()); err != nil {
			return err
		}
		var err error
		root, _, err = btx.Write(ctx, true)
		return err
	})
	return root, err
}
