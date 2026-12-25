package os_devimage

import (
	"context"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
)

// treeTime is the modification time of every file in an image, so that two builds
// of the same files are the same tree.
var treeTime = time.Unix(1767225600, 0).UTC()

// WriteTree writes the directory dir through cs as a UnixFS tree with its
// symbolic links, and returns the tree's root. It writes each file's content as
// it goes, so it holds only the names in memory.
func WriteTree(ctx context.Context, cs *bucket_lookup.Cursor, dir string) (*block.BlockRef, error) {
	// Start an empty tree.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close() //nolint:errcheck
	ts := timestamp.New(treeTime)
	btx, bcs := cs.BuildTransactionAtRef(nil, nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, ts), true)
	tree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
	if err != nil {
		return nil, err
	}

	// Add the directory's contents and write the tree.
	if err := writeDir(ctx, root, ".", tree, ts); err != nil {
		return nil, err
	}
	ref, _, err := btx.Write(ctx, true)
	return ref, err
}

// writeDir adds the entries of the directory name to tree.
func writeDir(ctx context.Context, root *os.Root, name string, tree *unixfs_block.FSTree, ts *timestamp.Timestamp) error {
	// List the directory in name order.
	entries, err := fs.ReadDir(root.FS(), name)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		// Add each entry by type.
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := writeEntry(ctx, root, path.Join(name, entry.Name()), entry, tree, ts); err != nil {
			return errors.Wrap(err, path.Join(name, entry.Name()))
		}
	}
	return nil
}

// writeEntry adds one directory entry, the file at name, to tree.
func writeEntry(ctx context.Context, root *os.Root, name string, entry fs.DirEntry, tree *unixfs_block.FSTree, ts *timestamp.Timestamp) error {
	// Store a link by its target.
	if entry.Type() == fs.ModeSymlink {
		target, err := root.Readlink(name)
		if err != nil {
			return err
		}
		rel, absolute := strings.CutPrefix(target, "/")
		_, err = tree.Symlink(true, entry.Name(), &unixfs_block.FSSymlink{TargetPath: &unixfs_block.FSPath{
			Nodes:    strings.Split(rel, "/"),
			Absolute: absolute,
		}}, ts)
		return err
	}

	// Descend into a directory.
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if entry.IsDir() {
		child, err := tree.Mknod(entry.Name(), unixfs_block.NodeType_NodeType_DIRECTORY, nil, info.Mode().Perm(), ts)
		if err != nil {
			return err
		}
		return writeDir(ctx, root, name, child, ts)
	}
	if !entry.Type().IsRegular() {
		return errors.Errorf("unsupported file type %s", entry.Type())
	}

	// Write a file's content, then the node that holds it.
	file, err := root.Open(name)
	if err != nil {
		return err
	}
	defer file.Close() //nolint:errcheck
	var content *block.BlockRef
	if info.Size() != 0 {
		content, err = tree.BuildContent(ctx, info.Size(), file)
		if err != nil {
			return err
		}
	}
	return tree.MknodWithContent(ctx, []string{entry.Name()}, unixfs_block.NodeType_NodeType_FILE, info.Mode().Perm(), ts, content)
}
