package unixfs_block

import (
	"context"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// MergeDirectoryByRef merges entries from a stored directory block referenced
// by srcRef into dst without copying or re-encoding unchanged subtrees.
// Entries whose names are set in exclude are skipped. When both dst and srcRef
// hold a directory under the same name, their entries merge recursively; other
// collisions replace the existing entry with the incoming reference.
func MergeDirectoryByRef(
	ctx context.Context,
	dst *FSTree,
	srcRef *block.BlockRef,
	exclude map[string]bool,
	ts *timestamp.Timestamp,
) error {
	// Require a destination directory and ignore an empty source reference.
	if dst.GetNodeType() != NodeType_NodeType_DIRECTORY {
		return unixfs_errors.ErrNotDirectory
	}
	if srcRef.GetEmpty() {
		return nil
	}

	// Open the source directory in a detached read transaction so its entries
	// can be inspected without attaching it to dst's write transaction.
	srcTree, err := dst.OpenVersion(ctx, srcRef)
	if err != nil {
		return err
	}
	if srcTree.GetNodeType() != NodeType_NodeType_DIRECTORY {
		return unixfs_errors.ErrNotDirectory
	}

	// Attach each non-excluded entry by reference, recursing only on colliding
	// directories so disjoint subtrees are never traversed or rewritten.
	ts = FillPlaceholderTimestamp(ts)
	for _, ent := range srcTree.DirectoryEntries {
		name := ent.GetName()
		if exclude[name] {
			continue
		}
		if err := attachOrMergeDirent(ctx, dst, name, ent.GetNodeType(), ent.GetNodeRef(), ts); err != nil {
			return err
		}
	}
	return nil
}

// AttachOrMergeDirectoryByRef attaches the stored directory block at srcRef
// under parent as name by reference. When name already exists as a directory in
// parent, the entries of srcRef are merged into it recursively.
func AttachOrMergeDirectoryByRef(
	ctx context.Context,
	parent *FSTree,
	name string,
	srcRef *block.BlockRef,
	ts *timestamp.Timestamp,
) error {
	// Require a parent directory and ignore an empty source reference.
	if parent.GetNodeType() != NodeType_NodeType_DIRECTORY {
		return unixfs_errors.ErrNotDirectory
	}
	if srcRef.GetEmpty() {
		return nil
	}
	return attachOrMergeDirent(ctx, parent, name, NodeType_NodeType_DIRECTORY, srcRef, FillPlaceholderTimestamp(ts))
}

// attachOrMergeDirent places one stored inode reference under dst at name,
// merging recursively when both the existing and incoming entries are
// directories.
func attachOrMergeDirent(
	ctx context.Context,
	dst *FSTree,
	name string,
	nodeType NodeType,
	nodeRef *block.BlockRef,
	ts *timestamp.Timestamp,
) error {
	// Look up any existing entry under name before mutating dst.
	existing, existingDirent, err := dst.LookupFollowDirent(name)
	if err != nil {
		return err
	}
	if existingDirent == nil {
		_, err := dst.Mknod(name, nodeType, nodeRef.Clone(), 0, ts)
		return err
	}

	// Merge colliding directories in place and update the modified directory's
	// timestamp to match the composition commit time.
	if existingDirent.GetNodeType() == NodeType_NodeType_DIRECTORY && nodeType == NodeType_NodeType_DIRECTORY {
		if err := MergeDirectoryByRef(ctx, existing, nodeRef, nil, ts); err != nil {
			return err
		}
		return existing.SetModTimestamp(ts)
	}

	// Replace a non-directory collision with the incoming reference.
	if _, err := dst.Remove([]string{name}, ts); err != nil {
		return err
	}
	_, err = dst.Mknod(name, nodeType, nodeRef.Clone(), 0, ts)
	return err
}
