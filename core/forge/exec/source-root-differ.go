//go:build !js && !tinygo

package space_exec

import (
	"context"
	"io"
	"maps"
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

// sourceRootSnapshot holds the content-addressed block refs of regular files
// and directories observed at one accepted Space source root.
type sourceRootSnapshot struct {
	// dirRefs maps relative directory path ("" for root) to its block ref.
	dirRefs map[string]*block.BlockRef
	// fileRefs maps canonical relative file path to its block ref.
	fileRefs map[string]*block.BlockRef
}

// sourceRootDiffer computes incremental file edits between accepted Space
// UnixFS source roots directly from block storage without writing to host disk.
// Unchanged subtrees and files are skipped in O(1) via their content-addressed
// block refs, while equal-size same-mtime edits are detected via ref changes.
type sourceRootDiffer struct {
	// current holds the last committed source root snapshot.
	current sourceRootSnapshot
}

// newSourceRootDiffer constructs an empty source root differ.
func newSourceRootDiffer() *sourceRootDiffer {
	return &sourceRootDiffer{
		current: sourceRootSnapshot{
			dirRefs:  make(map[string]*block.BlockRef),
			fileRefs: make(map[string]*block.BlockRef),
		},
	}
}

// Seed records the initial block refs of rootRef without reading file contents.
func (d *sourceRootDiffer) Seed(
	ctx context.Context,
	handle forge_target.ExecControllerHandle,
	rootRef *bucket.ObjectRef,
) error {
	// Walk only directory metadata and file node refs for the initial snapshot.
	next := sourceRootSnapshot{
		dirRefs:  make(map[string]*block.BlockRef),
		fileRefs: make(map[string]*block.BlockRef),
	}
	err := handle.AccessStorage(ctx, rootRef, func(cursor *bucket_lookup.Cursor) error {
		fsys := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cursor.Clone(), nil)
		defer fsys.Release()
		return d.walkSnapshot(ctx, fsys, "", &next, nil)
	})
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
	next := sourceRootSnapshot{
		dirRefs:  make(map[string]*block.BlockRef, len(d.current.dirRefs)),
		fileRefs: make(map[string]*block.BlockRef, len(d.current.fileRefs)),
	}
	var writes []*bldr_sandbox.SandboxSourceChange
	err := handle.AccessStorage(ctx, rootRef, func(cursor *bucket_lookup.Cursor) error {
		fsys := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, cursor.Clone(), nil)
		defer fsys.Release()
		return d.walkSnapshot(ctx, fsys, "", &next, &writes)
	})
	if err != nil {
		return nil, nil, err
	}

	// Emit unlinks before adds and changes in deterministic sorted order so
	// replacing a file with a directory at the same path in one revision
	// removes the file before creating its child paths.
	changes := make([]*bldr_sandbox.SandboxSourceChange, 0, len(writes))
	for _, oldPath := range slices.Sorted(maps.Keys(d.current.fileRefs)) {
		if _, ok := next.fileRefs[oldPath]; ok {
			continue
		}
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

// walkSnapshot recursively walks dirCursor into next. When changes is non-nil,
// unchanged subtrees and files are copied directly from d.current without
// reading their children or contents, and added/changed files are read and
// appended to changes.
func (d *sourceRootDiffer) walkSnapshot(
	ctx context.Context,
	dirCursor unixfs.FSCursor,
	dirPath string,
	next *sourceRootSnapshot,
	changes *[]*bldr_sandbox.SandboxSourceChange,
) error {
	// Resolve proxy cursors, inspect the directory ops, and skip unchanged subtrees.
	ops, releaseOps, err := resolveCursorOps(ctx, dirCursor)
	if err != nil {
		return err
	}
	defer releaseOps()
	dirRef := cursorBlockRef(ops)
	if dirRef != nil {
		next.dirRefs[dirPath] = dirRef.CloneVT()
		if changes != nil {
			if prevRef, ok := d.current.dirRefs[dirPath]; ok && prevRef != nil && prevRef.EqualsRef(dirRef) {
				d.copyUnchangedSubtree(dirPath, next)
				return nil
			}
		}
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
		return err
	}
	slices.SortFunc(items, func(a, b direntItem) int {
		return strings.Compare(a.name, b.name)
	})

	// Visit each child directory or regular file, ignoring reserved trees and symlinks.
	for _, item := range items {
		if item.name == "" || item.name == "." || item.name == ".." {
			continue
		}
		if dirPath == "" && (item.name == ".bldr" || item.name == "node_modules") {
			continue
		}
		if !item.isDir && !item.isReg {
			continue
		}
		relPath := item.name
		if dirPath != "" {
			relPath = path.Join(dirPath, item.name)
		}
		child, err := ops.Lookup(ctx, item.name)
		if err != nil {
			return err
		}
		if item.isDir {
			walkErr := d.walkSnapshot(ctx, child, relPath, next, changes)
			child.Release()
			if walkErr != nil {
				return walkErr
			}
			continue
		}
		fileErr := d.visitFile(ctx, child, relPath, next, changes)
		child.Release()
		if fileErr != nil {
			return fileErr
		}
	}
	return nil
}

// visitFile records one regular file block ref and, when diffing against
// d.current, reads its contents if the file was added or its block ref changed.
func (d *sourceRootDiffer) visitFile(
	ctx context.Context,
	fileCursor unixfs.FSCursor,
	relPath string,
	next *sourceRootSnapshot,
	changes *[]*bldr_sandbox.SandboxSourceChange,
) error {
	// Validate the workspace-relative path and capture the file node ref.
	normPath, err := bldr_sandbox.NormalizeRelativePath(relPath)
	if err != nil {
		return nil
	}
	ops, releaseOps, err := resolveCursorOps(ctx, fileCursor)
	if err != nil {
		return err
	}
	defer releaseOps()
	fileRef := cursorBlockRef(ops)
	if fileRef != nil {
		next.fileRefs[normPath] = fileRef.CloneVT()
	} else {
		next.fileRefs[normPath] = nil
	}
	if changes == nil {
		return nil
	}

	// Skip reading file bytes when the content-addressed block ref is unchanged.
	prevRef, existed := d.current.fileRefs[normPath]
	if existed && prevRef != nil && fileRef != nil && prevRef.EqualsRef(fileRef) {
		return nil
	}

	// Read the modified or newly added regular file bytes and permissions.
	size, err := ops.GetSize(ctx)
	if err != nil {
		return errors.Wrapf(err, "stat source file %q", normPath)
	}
	if size > maxLiveSourceFileBytes {
		return errors.Errorf("source file %q exceeds %d byte live sync limit", normPath, maxLiveSourceFileBytes)
	}
	data := make([]byte, size)
	if size > 0 {
		n, readErr := ops.ReadAt(ctx, 0, data)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return errors.Wrapf(readErr, "read source file %q", normPath)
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
	return nil
}

// copyUnchangedSubtree carries forward previously recorded directory and file
// refs under dirPath without reopening unchanged blocks.
func (d *sourceRootDiffer) copyUnchangedSubtree(dirPath string, next *sourceRootSnapshot) {
	prefix := ""
	if dirPath != "" {
		prefix = dirPath + "/"
	}
	for p, ref := range d.current.dirRefs {
		if dirPath == "" || p == dirPath || strings.HasPrefix(p, prefix) {
			if ref != nil {
				next.dirRefs[p] = ref.CloneVT()
			}
		}
	}
	for p, ref := range d.current.fileRefs {
		if dirPath == "" || strings.HasPrefix(p, prefix) {
			if ref != nil {
				next.fileRefs[p] = ref.CloneVT()
			} else {
				next.fileRefs[p] = nil
			}
		}
	}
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
