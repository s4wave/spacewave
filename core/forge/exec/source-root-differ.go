//go:build !js && !tinygo

package space_exec

import (
	"context"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/pkg/errors"
	bldr_sandbox "github.com/s4wave/spacewave/bldr/sandbox"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	forge_target "github.com/s4wave/spacewave/forge/target"
)

const (
	// maxLiveSourceFileBytes bounds a single live-synced source file read into
	// memory for pushing over the sandbox Unix socket.
	maxLiveSourceFileBytes = 32 << 20
)

// sourceNode is a regular file or directory of an accepted Space source root. A
// node is immutable, so successive roots share the subtrees they have in common.
type sourceNode struct {
	// ref is the content-addressed block ref, nil if the source has none.
	ref *block.BlockRef
	// isDir reports a directory.
	isDir bool
	// children maps an entry name of a directory to its node.
	children map[string]*sourceNode
}

// sourceRootDiffer computes incremental file edits between accepted Space
// UnixFS source roots directly from block storage without writing to host disk.
// Unchanged subtrees and files are skipped in O(1) via their content-addressed
// block refs, while equal-size same-mtime edits are detected via ref changes.
type sourceRootDiffer struct {
	// current is the last committed source root, nil before Seed.
	current *sourceNode
}

// newSourceRootDiffer constructs an empty source root differ.
func newSourceRootDiffer() *sourceRootDiffer {
	return &sourceRootDiffer{}
}

// Seed records the initial block refs of rootRef without reading file contents.
func (d *sourceRootDiffer) Seed(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	rootRef *bucket.ObjectRef,
) error {
	next, err := walkSourceRoot(ctx, handle, rootRef, nil, nil)
	if err != nil {
		return err
	}
	d.current = next
	return nil
}

// Diff compares rootRef against the last committed snapshot, reading bytes only
// for newly added or modified regular files, and returns the ordered changes
// plus a commit callback to advance the snapshot after the sandbox applies them.
func (d *sourceRootDiffer) Diff(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	rootRef *bucket.ObjectRef,
) ([]*bldr_sandbox.SandboxSourceChange, func(), error) {
	// Walk rootRef while skipping any directory or file whose block ref matches current.
	var writes []*bldr_sandbox.SandboxSourceChange
	next, err := walkSourceRoot(ctx, handle, rootRef, d.current, &writes)
	if err != nil {
		return nil, nil, err
	}

	// Emit unlinks before adds and changes in deterministic sorted order so
	// replacing a file with a directory at the same path in one revision
	// removes the file before creating its child paths.
	unlinks := appendRemovedFiles(nil, d.current, next, "")
	slices.Sort(unlinks)
	changes := make([]*bldr_sandbox.SandboxSourceChange, 0, len(unlinks)+len(writes))
	for _, oldPath := range unlinks {
		changes = append(changes, &bldr_sandbox.SandboxSourceChange{
			Path: oldPath,
			Kind: bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_UNLINK,
		})
	}
	changes = append(changes, writes...)
	commit := func() {
		d.current = next
	}
	return changes, commit, nil
}

// appendRemovedFiles appends the path of each regular file in prev that next has
// no regular file for. It descends only into directories that differ.
func appendRemovedFiles(removed []string, prev, next *sourceNode, nodePath string) []string {
	// Skip what the two roots share.
	if prev == nil || prev == next {
		return removed
	}
	if !prev.isDir {
		if next == nil || next.isDir {
			removed = append(removed, nodePath)
		}
		return removed
	}

	// Compare each entry of the changed directory.
	for name, child := range prev.children {
		var nextChild *sourceNode
		if next != nil {
			nextChild = next.children[name]
		}
		removed = appendRemovedFiles(removed, child, nextChild, path.Join(nodePath, name))
	}
	return removed
}

// walkSourceRoot runs walkSourceDir on the directory at rootRef.
func walkSourceRoot(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	rootRef *bucket.ObjectRef,
	prev *sourceNode,
	changes *[]*bldr_sandbox.SandboxSourceChange,
) (*sourceNode, error) {
	// Keep the root the walk returns.
	var root *sourceNode
	err := handle.AccessStorage(ctx, rootRef, func(cursor *bucket_lookup.Cursor) error {
		// Mount the directory while its storage is open and walk it.
		fsys := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cursor.Clone(), nil)
		defer fsys.Release()
		var err error
		root, err = walkSourceDir(ctx, fsys, "", prev, changes)
		return err
	})
	return root, err
}

// walkSourceDir returns the node of the directory at dirCursor. When changes is
// non-nil, an unchanged subtree of prev, which may be nil, is returned without
// reading its children or contents, and added or changed files are read and
// appended to changes.
func walkSourceDir(
	ctx context.Context,
	dirCursor unixfs.FSCursor,
	dirPath string,
	prev *sourceNode,
	changes *[]*bldr_sandbox.SandboxSourceChange,
) (*sourceNode, error) {
	// Resolve proxy cursors, inspect the directory ops, and skip unchanged subtrees.
	ops, releaseOps, err := resolveCursorOps(ctx, dirCursor)
	if err != nil {
		return nil, err
	}
	defer releaseOps()
	node := &sourceNode{ref: cursorBlockRef(ops).CloneVT(), isDir: true, children: make(map[string]*sourceNode)}
	if changes != nil && prev != nil && prev.isDir && prev.ref != nil && prev.ref.EqualsRef(node.ref) {
		return prev, nil
	}

	// Collect and sort directory entries for deterministic diff ordering.
	type direntItem struct {
		name  string
		isDir bool
		isReg bool
	}
	var items []direntItem
	if err := ops.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		items = append(items, direntItem{
			name:  ent.GetName(),
			isDir: ent.GetIsDirectory(),
			isReg: ent.GetIsFile(),
		})
		return nil
	}); err != nil {
		return nil, err
	}
	slices.SortFunc(items, func(a, b direntItem) int {
		return strings.Compare(a.name, b.name)
	})

	// Visit each child directory or regular file, ignoring reserved trees and symlinks.
	for _, item := range items {
		// Select the entry and its node in the previous root.
		if item.name == "" || item.name == "." || item.name == ".." {
			continue
		}
		if dirPath == "" && (item.name == ".bldr" || item.name == "node_modules") {
			continue
		}
		if !item.isDir && !item.isReg {
			continue
		}
		var prevChild *sourceNode
		if prev != nil {
			prevChild = prev.children[item.name]
		}

		// Record the entry.
		child, err := ops.Lookup(ctx, item.name)
		if err != nil {
			return nil, err
		}
		visit := visitSourceFile
		if item.isDir {
			visit = walkSourceDir
		}
		childNode, err := visit(ctx, child, path.Join(dirPath, item.name), prevChild, changes)
		child.Release()
		if err != nil {
			return nil, err
		}
		if childNode != nil {
			node.children[item.name] = childNode
		}
	}
	return node, nil
}

// visitSourceFile returns the node of one regular file, or nil if the sandbox
// accepts no such path. When diffing against prev, which may be nil, it reads the
// contents if the file was added or its block ref changed.
func visitSourceFile(
	ctx context.Context,
	fileCursor unixfs.FSCursor,
	relPath string,
	prev *sourceNode,
	changes *[]*bldr_sandbox.SandboxSourceChange,
) (*sourceNode, error) {
	// Validate the workspace-relative path and capture the file node ref.
	normPath, err := bldr_sandbox.NormalizeRelativePath(relPath)
	if err != nil {
		return nil, nil
	}
	ops, releaseOps, err := resolveCursorOps(ctx, fileCursor)
	if err != nil {
		return nil, err
	}
	defer releaseOps()
	node := &sourceNode{ref: cursorBlockRef(ops).CloneVT()}
	if changes == nil {
		return node, nil
	}

	// Skip reading file bytes when the content-addressed block ref is unchanged.
	existed := prev != nil && !prev.isDir
	if existed && prev.ref != nil && prev.ref.EqualsRef(node.ref) {
		return prev, nil
	}

	// Read the modified or newly added regular file bytes and permissions.
	size, err := ops.GetSize(ctx)
	if err != nil {
		return nil, errors.Wrapf(err, "stat source file %q", normPath)
	}
	if size > maxLiveSourceFileBytes {
		return nil, errors.Errorf("source file %q exceeds %d byte live sync limit", normPath, maxLiveSourceFileBytes)
	}
	data := make([]byte, size)
	if size > 0 {
		n, readErr := ops.ReadAt(ctx, 0, data)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, errors.Wrapf(readErr, "read source file %q", normPath)
		}
		data = data[:n]
	}

	// Record the change kind and normalized permissions for the sandbox sync.
	perm, err := ops.GetPermissions(ctx)
	if err != nil {
		perm = 0o644
	}
	kind := bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_ADD
	if existed {
		kind = bldr_sandbox.SandboxSourceChangeKind_SANDBOX_SOURCE_CHANGE_KIND_CHANGE
	}
	*changes = append(*changes, &bldr_sandbox.SandboxSourceChange{
		Path:    normPath,
		Kind:    kind,
		Content: data,
		Mode:    uint32(perm & 0o777),
	})
	return node, nil
}

// cursorBlockRef returns the underlying UnixFS block reference when ops is
// backed by unixfs_block_fs.
func cursorBlockRef(ops unixfs.FSCursorOps) *block.BlockRef {
	unwrapped := unixfs.UnwrapCursorOps(ops)
	if bfsOps, ok := unwrapped.(*unixfs_block_fs.FSCursorOps); ok {
		return bfsOps.GetNodeRef()
	}
	return nil
}

// resolveCursorOps follows GetProxyCursor redirections until a concrete
// FSCursorOps is obtained, returning a cleanup closure that releases any
// intermediate proxy cursors without releasing the caller-owned root cursor.
func resolveCursorOps(ctx context.Context, cursor unixfs.FSCursor) (unixfs.FSCursorOps, func(), error) {
	// Follow proxy cursors up to a bounded depth to guard against cycles.
	const maxProxyDepth = 16
	cur := cursor
	var owned []unixfs.FSCursor
	release := func() {
		for _, c := range slices.Backward(owned) {
			c.Release()
		}
	}
	for range maxProxyDepth {
		proxy, err := cur.GetProxyCursor(ctx)
		if err != nil {
			release()
			return nil, nil, err
		}
		if proxy == nil {
			break
		}
		owned = append(owned, proxy)
		cur = proxy
	}

	// Open the concrete FSCursorOps on the resolved cursor.
	ops, err := cur.GetCursorOps(ctx)
	if err != nil {
		release()
		return nil, nil, err
	}
	if ops == nil {
		release()
		return nil, nil, errors.New("unixfs cursor returned nil ops")
	}
	return ops, release, nil
}
