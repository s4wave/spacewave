package os_build

import (
	"cmp"
	"context"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_iofs "github.com/s4wave/spacewave/db/unixfs/iofs"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

var (
	// ErrSymlinkEscape is returned when a symlink target is absolute or traverses
	// outside its UnixFS tree root.
	ErrSymlinkEscape = errors.New("os/build: symlink target escapes tree root")
	// ErrUnsupportedEntry is returned when a transported filesystem tree contains
	// an unsupported entry type or an unreadable or malformed symlink.
	ErrUnsupportedEntry = errors.New("os/build: unsupported filesystem entry")
)

// guestRootRoleArtifactPrefix identifies verified guest rootfs role artifacts
// produced by system-sources assembly (for example, "role:base_root").
const guestRootRoleArtifactPrefix = "role:"

// symlinkPolicy controls which symlink targets are accepted when inspecting or
// transporting a UnixFS tree.
type symlinkPolicy uint8

const (
	// symlinkPolicyStrictRelative accepts only non-escaping, non-ambiguous
	// relative symlinks. All inputs and non-role outputs use this policy.
	symlinkPolicyStrictRelative symlinkPolicy = iota
	// symlinkPolicyGuestRoot additionally preserves guest-root absolute symlinks
	// (such as bin/sh -> /usr/bin/dash) inside verified role:* rootfs outputs
	// without following links on the host, while still rejecting escapes and
	// ambiguous ".." segments.
	symlinkPolicyGuestRoot
	// symlinkPolicySkiffOSOverlay preserves guest-root absolute and safe relative
	// symlinks inside root_overlay/ subtrees while enforcing strict relative
	// symlinks outside root_overlay/ and rejecting guest-root escapes.
	symlinkPolicySkiffOSOverlay
	// symlinkPolicySkiffOSOverlayStripAbsolute enforces the same validation as
	// symlinkPolicySkiffOSOverlay but omits validated absolute guest symlinks
	// inside root_overlay/ so sandbox checkouts never create host-pointing
	// absolute symlinks on disk (the caller replays selected overlays via hook).
	symlinkPolicySkiffOSOverlayStripAbsolute
	// symlinkPolicyAsStored accepts every readable target and reports it as
	// stored. Inspection of system-source handoff trees uses it; promotion
	// validates those trees with symlinkPolicyGuestRoot.
	symlinkPolicyAsStored
)

// IsSkiffOSOverlayInputName reports whether inputName is a SkiffOS primary or
// extra layer source whose root_overlay/ subtrees may contain guest-root
// symlinks (such as systemd masks pointing to /dev/null).
func IsSkiffOSOverlayInputName(inputName string) bool {
	return inputName == "skiffos" || strings.HasPrefix(inputName, "layer-")
}

// CutRootOverlayRel extracts the guest-rootfs-relative path beneath a
// root_overlay/ directory component.
func CutRootOverlayRel(slashRel string) (string, bool) {
	return cutRootOverlayRel(slashRel)
}

// symlinkPolicyForPinnedInput returns the child-Space materialization symlink
// policy for a pinned input name. SkiffOS and extra layer sources validate and
// strip root_overlay/ absolute guest symlinks for sandbox safety; all other
// inputs remain strictly relative.
func symlinkPolicyForPinnedInput(inputName string) symlinkPolicy {
	if IsSkiffOSOverlayInputName(inputName) {
		return symlinkPolicySkiffOSOverlayStripAbsolute
	}
	return symlinkPolicyStrictRelative
}

// symlinkPolicyForArtifact returns the transport and inspection symlink policy
// for artifactName. Only verified guest root role outputs ("role:*") allow
// guest-root absolute symlinks; all other trees remain strictly relative.
func symlinkPolicyForArtifact(artifactName string) symlinkPolicy {
	if strings.HasPrefix(artifactName, guestRootRoleArtifactPrefix) {
		return symlinkPolicyGuestRoot
	}
	return symlinkPolicyStrictRelative
}

// StoreFSAsWorldObject creates or replaces objKey in engine with the UnixFS
// tree imported from srcFS, preserving safe relative symlinks and rejecting
// escaping symlinks or unsupported entry types.
func StoreFSAsWorldObject(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	srcFS fs.FS,
	ts time.Time,
) (*block.BlockRef, error) {
	return storeFSAsWorldObjectWithPolicy(ctx, engine, objKey, srcFS, ts, symlinkPolicyStrictRelative)
}

// StoreSkiffOSSourceDirAsUnixFS imports a host SkiffOS directory into engine
// under objKey without following host symlinks. Validated guest-root symlinks
// inside root_overlay/ subtrees (such as systemd /dev/null masks) are preserved
// in UnixFS; non-overlay paths remain strictly relative and escapes fail closed.
func StoreSkiffOSSourceDirAsUnixFS(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	dir string,
	ts time.Time,
) (*block.BlockRef, error) {
	// Confirm dir exists as a directory before opening a confined os.Root over it.
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.Errorf("%s is not a directory", dir)
	}

	// Stream the confined SkiffOS directory tree into engine without following links.
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return storeFSAsWorldObjectWithPolicy(ctx, engine, objKey, root.FS(), ts, symlinkPolicySkiffOSOverlay)
}

// StoreSkiffOSSourceFSAsWorldObject imports an fs.FS SkiffOS source tree under
// symlinkPolicySkiffOSOverlay, preserving validated root_overlay/ guest symlinks
// while keeping non-overlay paths strictly relative.
func StoreSkiffOSSourceFSAsWorldObject(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	srcFS fs.FS,
	ts time.Time,
) (*block.BlockRef, error) {
	return storeFSAsWorldObjectWithPolicy(ctx, engine, objKey, srcFS, ts, symlinkPolicySkiffOSOverlay)
}

// storeFSAsWorldObjectWithPolicy copies srcFS into objKey under policy inside
// one World write transaction.
func storeFSAsWorldObjectWithPolicy(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	srcFS fs.FS,
	ts time.Time,
	policy symlinkPolicy,
) (*block.BlockRef, error) {
	return storeUnixFSWorldObject(ctx, engine, objKey, ts, func(ctx context.Context, fsTree *unixfs_block.FSTree, pbTS *timestamp.Timestamp) error {
		if srcFS == nil {
			return nil
		}
		return copyFSWithSymlinksToFSTree(ctx, srcFS, fsTree, pbTS, policy)
	})
}

// StoreUnixFSHandleAsWorldObject creates or replaces objKey in engine with the
// UnixFS directory tree read from handle, preserving safe relative symlinks
// and rejecting absolute symlinks, escaping symlinks, or unsupported entries.
func StoreUnixFSHandleAsWorldObject(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	handle *unixfs.FSHandle,
	ts time.Time,
) (*block.BlockRef, error) {
	return storeUnixFSHandleAsWorldObjectWithPolicy(ctx, engine, objKey, handle, ts, symlinkPolicyStrictRelative)
}

// StoreSkiffOSSourceUnixFSHandleForSandbox creates or replaces objKey in engine
// with a verified SkiffOS UnixFS or Git tree for child-Space sandbox staging.
// Non-overlay symlinks remain strictly relative, root_overlay/ relative links
// are preserved, and validated root_overlay/ absolute guest links are stripped
// so sandbox checkout never writes host-pointing absolute symlinks on disk.
func StoreSkiffOSSourceUnixFSHandleForSandbox(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	handle *unixfs.FSHandle,
	ts time.Time,
) (*block.BlockRef, error) {
	return storeUnixFSHandleAsWorldObjectWithPolicy(ctx, engine, objKey, handle, ts, symlinkPolicySkiffOSOverlayStripAbsolute)
}

// CheckoutSkiffOSHandleCapturingOverlaySymlinks checks out a verified SkiffOS
// UnixFS or Git handle into dstDir on disk without creating or following any
// absolute symlink on the host. Non-overlay symlinks remain strictly relative,
// validated root_overlay/ absolute guest symlinks are captured in the returned
// slash-path -> target map and omitted from dstDir, and escapes fail closed.
func CheckoutSkiffOSHandleCapturingOverlaySymlinks(
	ctx context.Context,
	handle *unixfs.FSHandle,
	dstDir string,
) (map[string]string, error) {
	// Require a valid handle and destination directory before traversing.
	if handle == nil {
		return nil, errors.Wrap(ErrOutputUnreadable, "unixfs source handle is nil")
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return nil, err
	}
	captured := make(map[string]string)
	if err := checkoutUnixFSHandleCapturingOverlay(ctx, handle, "", dstDir, captured); err != nil {
		return nil, err
	}
	return captured, nil
}

// StoreGuestRootUnixFSHandleAsWorldObject creates or replaces objKey in engine
// with a verified guest rootfs UnixFS tree read from handle, preserving exact
// guest-root absolute and safe relative symlinks without following links on the
// host while rejecting escaping, ambiguous, or malformed symlinks.
func StoreGuestRootUnixFSHandleAsWorldObject(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	handle *unixfs.FSHandle,
	ts time.Time,
) (*block.BlockRef, error) {
	return storeUnixFSHandleAsWorldObjectWithPolicy(ctx, engine, objKey, handle, ts, symlinkPolicyGuestRoot)
}

// storeUnixFSHandleAsWorldObjectWithPolicy copies handle into objKey under the
// requested symlinkPolicy inside one World write transaction.
func storeUnixFSHandleAsWorldObjectWithPolicy(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	handle *unixfs.FSHandle,
	ts time.Time,
	policy symlinkPolicy,
) (*block.BlockRef, error) {
	return storeUnixFSWorldObject(ctx, engine, objKey, ts, func(ctx context.Context, fsTree *unixfs_block.FSTree, pbTS *timestamp.Timestamp) error {
		if handle == nil {
			return errors.Wrap(ErrOutputUnreadable, "unixfs source handle is nil")
		}
		return copyUnixFSHandleToFSTree(ctx, handle, "", fsTree, pbTS, policy)
	})
}

// storeUnixFSWorldObject writes a UnixFS directory tree and points objKey at it,
// recording the UnixFS node World TypeID with the new root.
func storeUnixFSWorldObject(
	ctx context.Context,
	engine world.Engine,
	objKey string,
	ts time.Time,
	populate func(ctx context.Context, fsTree *unixfs_block.FSTree, pbTS *timestamp.Timestamp) error,
) (*block.BlockRef, error) {
	// Require a valid destination engine and object key before storing blocks.
	if engine == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "destination engine is nil")
	}
	if strings.TrimSpace(objKey) == "" {
		return nil, errors.Wrap(ErrInvalidSpec, "destination object key is empty")
	}

	// Write the tree into staged storage, which needs no World writer and keeps
	// the blocks until objKey refers to them.
	stage, err := engine.StageWorldState(ctx)
	if err != nil {
		return nil, err
	}
	defer stage.Release()
	pbTS := timestamp.New(ts)
	treeRef, err := world.AccessObject(ctx, stage.AccessWorldState, nil, func(bcs *block.Cursor) error {
		// Initialize the root directory inode and populate it via the caller callback.
		rootNode := unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, pbTS)
		bcs.SetBlock(rootNode, true)
		fsTree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY)
		if err != nil {
			return err
		}
		return populate(ctx, fsTree, pbTS)
	})
	if err != nil {
		return nil, err
	}

	// Anchor the tree and its UnixFS node World TypeID in one write transaction.
	err = world.ExecTransaction(ctx, engine, true, func(ctx context.Context, ws world.WorldState) error {
		if err := setObjectRoot(ctx, ws, objKey, treeRef); err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, objKey, unixfs_block.FSNodeTypeID)
	})
	if err != nil {
		return nil, err
	}
	return treeRef.GetRootRef(), nil
}

// setObjectRoot creates objKey with root or points the existing object at it.
func setObjectRoot(ctx context.Context, ws world.WorldState, objKey string, root *bucket.ObjectRef) error {
	// Look up the object.
	obj, exists, err := ws.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}

	// Create the object or replace its root.
	if !exists {
		created, err := ws.CreateObject(ctx, objKey, root)
		world.ReleaseObjectState(created)
		return err
	}
	current, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return err
	}
	_, err = obj.SetRootRef(ctx, root, current)
	return err
}

// copyFSWithSymlinksToFSTree copies srcFS into fsTree while enforcing policy
// on symlinks and rejecting escapes or unsupported entry types.
func copyFSWithSymlinksToFSTree(
	ctx context.Context,
	srcFS fs.FS,
	fsTree *unixfs_block.FSTree,
	writeTs *timestamp.Timestamp,
	policy symlinkPolicy,
) error {
	// Track directories to visit iteratively so deep trees cannot overflow the stack.
	type dirFrame struct {
		srcPath  string
		destNode *unixfs_block.FSTree
	}
	rlfs, canReadLink := srcFS.(fs.ReadLinkFS)
	stack := []dirFrame{{srcPath: ".", destNode: fsTree}}

	// Traverse each directory in deterministic sorted entry order.
	for len(stack) > 0 {
		frame := stack[len(stack)-1]
		stack = stack[:len(stack)-1]

		dirents, err := fs.ReadDir(srcFS, frame.srcPath)
		if err != nil {
			return err
		}
		for _, ent := range dirents {
			entName := ent.Name()
			if err := validateTransportEntryName(frame.srcPath, entName); err != nil {
				return err
			}
			entPath := entName
			if frame.srcPath != "." {
				entPath = frame.srcPath + "/" + entName
			}

			entType := ent.Type()
			switch {
			case entType&fs.ModeSymlink != 0:
				if !canReadLink {
					return errors.Wrapf(ErrUnsupportedEntry, "cannot read symlink %q from fs.FS without ReadLinkFS", entPath)
				}
				target, err := rlfs.ReadLink(entPath)
				if err != nil {
					return errors.Wrapf(err, "readlink %q", entPath)
				}
				nodes, outAbs, strip, err := validateSymlinkTargetWithPolicy(entPath, target, policy)
				if err != nil {
					return err
				}
				if strip {
					continue
				}
				if _, err := frame.destNode.Symlink(
					false,
					entName,
					unixfs_block.NewFSSymlink(unixfs_block.NewFSPath(nodes, outAbs)),
					writeTs,
				); err != nil {
					return &fs.PathError{Op: "symlink", Path: entPath, Err: err}
				}
			case entType.IsDir():
				entInfo, err := ent.Info()
				if err != nil {
					return err
				}
				entNode, err := frame.destNode.Mknod(entName, unixfs_block.NodeType_NodeType_DIRECTORY, nil, entInfo.Mode().Perm(), writeTs)
				if err != nil {
					return &fs.PathError{Op: "mknod", Path: entPath, Err: err}
				}
				stack = append(stack, dirFrame{srcPath: entPath, destNode: entNode})
			case entType.IsRegular():
				entInfo, err := ent.Info()
				if err != nil {
					return err
				}
				entNode, err := frame.destNode.Mknod(entName, unixfs_block.NodeType_NodeType_FILE, nil, entInfo.Mode().Perm(), writeTs)
				if err != nil {
					return &fs.PathError{Op: "mknod", Path: entPath, Err: err}
				}
				srcFile, err := srcFS.Open(entPath)
				if err != nil {
					return err
				}
				initErr := entNode.InitFileWithReader(ctx, srcFile, nil)
				_ = srcFile.Close()
				if initErr != nil {
					return initErr
				}
			default:
				return errors.Wrapf(ErrUnsupportedEntry, "unsupported filesystem entry %q (%s)", entPath, entType.String())
			}
		}
	}
	return nil
}

// copyUnixFSHandleToFSTree recursively copies srcDir into destNode while
// enforcing policy on symlinks and rejecting escapes or unsupported entries.
func copyUnixFSHandleToFSTree(
	ctx context.Context,
	srcDir *unixfs.FSHandle,
	prefix string,
	destNode *unixfs_block.FSTree,
	writeTs *timestamp.Timestamp,
	policy symlinkPolicy,
) error {
	// Read and sort directory entries so block layout stays deterministic.
	var dirents []unixfs.FSCursorDirent
	if err := srcDir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		dirents = append(dirents, ent)
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(dirents, func(a, b unixfs.FSCursorDirent) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})

	// Copy each directory, file, or safe relative symlink into destNode.
	dirIOFS := unixfs_iofs.NewFS(ctx, srcDir)
	for _, ent := range dirents {
		name := ent.GetName()
		if err := validateTransportEntryName(prefix, name); err != nil {
			return err
		}
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}

		switch {
		case ent.GetIsDirectory():
			child, err := srcDir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			perm, permErr := child.GetPermissions(ctx)
			if permErr != nil {
				child.Release()
				return permErr
			}
			entNode, mkErr := destNode.Mknod(name, unixfs_block.NodeType_NodeType_DIRECTORY, nil, perm.Perm(), writeTs)
			if mkErr != nil {
				child.Release()
				return &fs.PathError{Op: "mknod", Path: rel, Err: mkErr}
			}
			copyErr := copyUnixFSHandleToFSTree(ctx, child, rel, entNode, writeTs, policy)
			child.Release()
			if copyErr != nil {
				return copyErr
			}
		case ent.GetIsSymlink():
			child, err := srcDir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			parts, isAbs, readErr := child.Readlink(ctx, "")
			child.Release()
			if readErr != nil {
				return errors.Wrapf(readErr, "readlink %q", rel)
			}
			nodes, outAbs, strip, err := validateSymlinkPartsWithPolicy(rel, parts, isAbs, policy)
			if err != nil {
				return err
			}
			if strip {
				continue
			}
			if _, err := destNode.Symlink(
				false,
				name,
				unixfs_block.NewFSSymlink(unixfs_block.NewFSPath(nodes, outAbs)),
				writeTs,
			); err != nil {
				return &fs.PathError{Op: "symlink", Path: rel, Err: err}
			}
		case ent.GetIsFile():
			srcFile, err := dirIOFS.Open(name)
			if err != nil {
				return err
			}
			stat, statErr := srcFile.Stat()
			if statErr != nil {
				_ = srcFile.Close()
				return statErr
			}
			entNode, mkErr := destNode.Mknod(name, unixfs_block.NodeType_NodeType_FILE, nil, stat.Mode().Perm(), writeTs)
			if mkErr != nil {
				_ = srcFile.Close()
				return &fs.PathError{Op: "mknod", Path: rel, Err: mkErr}
			}
			initErr := entNode.InitFileWithReader(ctx, srcFile, nil)
			_ = srcFile.Close()
			if initErr != nil {
				return initErr
			}
		default:
			return errors.Wrapf(ErrUnsupportedEntry, "unsupported unixfs entry %q", rel)
		}
	}
	return nil
}

// validateTransportEntryName rejects empty, dot, or slash-containing entry names.
func validateTransportEntryName(parent, name string) error {
	if name == "" || name == "." || name == ".." || strings.Contains(name, "/") || strings.ContainsRune(name, 0) {
		return errors.Wrapf(ErrUnsupportedEntry, "invalid entry name %q under %q", name, parent)
	}
	return nil
}

// checkoutUnixFSHandleCapturingOverlay recursively exports srcDir into dstDir
// without writing absolute symlinks on disk, capturing validated root_overlay/
// absolute guest symlinks into captured and rejecting escapes or non-overlay
// absolute links.
func checkoutUnixFSHandleCapturingOverlay(
	ctx context.Context,
	srcDir *unixfs.FSHandle,
	prefix string,
	dstDir string,
	captured map[string]string,
) error {
	// Read and sort directory entries so traversal and capture order stay deterministic.
	var dirents []unixfs.FSCursorDirent
	if err := srcDir.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		dirents = append(dirents, ent)
		return nil
	}); err != nil {
		return err
	}
	slices.SortFunc(dirents, func(a, b unixfs.FSCursorDirent) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})

	// Materialize each directory, file, or safe relative symlink and capture overlay absolutes.
	dirIOFS := unixfs_iofs.NewFS(ctx, srcDir)
	for _, ent := range dirents {
		name := ent.GetName()
		if err := validateTransportEntryName(prefix, name); err != nil {
			return err
		}
		rel := name
		if prefix != "" {
			rel = prefix + "/" + name
		}
		dstPath := filepath.Join(dstDir, name)

		switch {
		case ent.GetIsDirectory():
			child, err := srcDir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			if err := os.MkdirAll(dstPath, 0o755); err != nil {
				child.Release()
				return err
			}
			copyErr := checkoutUnixFSHandleCapturingOverlay(ctx, child, rel, dstPath, captured)
			child.Release()
			if copyErr != nil {
				return copyErr
			}
		case ent.GetIsSymlink():
			child, err := srcDir.Lookup(ctx, name)
			if err != nil {
				return err
			}
			parts, isAbs, readErr := child.Readlink(ctx, "")
			child.Release()
			if readErr != nil {
				return errors.Wrapf(readErr, "readlink %q", rel)
			}
			nodes, outAbs, strip, err := validateSymlinkPartsWithPolicy(rel, parts, isAbs, symlinkPolicySkiffOSOverlayStripAbsolute)
			if err != nil {
				return err
			}
			target := formatValidatedSymlinkTarget(nodes, outAbs)
			if strip {
				captured[rel] = target
				continue
			}
			if err := os.Symlink(target, dstPath); err != nil {
				return err
			}
		case ent.GetIsFile():
			srcFile, err := dirIOFS.Open(name)
			if err != nil {
				return err
			}
			stat, statErr := srcFile.Stat()
			if statErr != nil {
				_ = srcFile.Close()
				return statErr
			}
			perm := stat.Mode().Perm()
			if perm == 0 {
				perm = 0o644
			}
			outFile, createErr := os.OpenFile(dstPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm|0o200)
			if createErr != nil {
				_ = srcFile.Close()
				return createErr
			}
			_, copyErr := io.Copy(outFile, srcFile)
			closeErr := outFile.Close()
			_ = srcFile.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil {
				return closeErr
			}
		default:
			return errors.Wrapf(ErrUnsupportedEntry, "unsupported unixfs entry %q", rel)
		}
	}
	return nil
}

// validateSymlinkTargetWithPolicy checks a raw symlink target string under
// policy and returns the validated UnixFS components, absolute flag, and
// whether the caller should omit the link from sandbox staging.
func validateSymlinkTargetWithPolicy(
	relPath string,
	target string,
	policy symlinkPolicy,
) ([]string, bool, bool, error) {
	// Reject empty or NUL-containing targets uniformly before policy dispatch.
	if target == "" {
		return nil, false, false, errors.Wrapf(ErrUnsupportedEntry, "symlink %q has empty target", relPath)
	}
	if strings.ContainsRune(target, 0) {
		return nil, false, false, errors.Wrapf(ErrUnsupportedEntry, "symlink %q target contains NUL byte", relPath)
	}
	isAbs := strings.HasPrefix(target, "/")
	if !isAbs {
		checkPath := relPath
		if policy == symlinkPolicySkiffOSOverlay || policy == symlinkPolicySkiffOSOverlayStripAbsolute {
			if overlayRel, inOverlay := cutRootOverlayRel(relPath); inOverlay {
				checkPath = overlayRel
			}
		}
		nodes, err := validateSafeRelativeSymlink(checkPath, target)
		if err != nil {
			if checkPath != relPath {
				return nil, false, false, errors.Wrapf(err, "root_overlay symlink %q", relPath)
			}
			return nil, false, false, err
		}
		return nodes, false, false, nil
	}
	trimmed := strings.TrimPrefix(target, "/")
	var parts []string
	if trimmed != "" {
		for seg := range strings.SplitSeq(trimmed, "/") {
			if seg != "" {
				parts = append(parts, seg)
			}
		}
	}
	return validateSymlinkPartsWithPolicy(relPath, parts, true, policy)
}

// validateSymlinkPartsWithPolicy checks a UnixFS Readlink result under policy
// and returns the validated path components, absolute flag, and whether the
// caller should omit the link from sandbox staging.
func validateSymlinkPartsWithPolicy(
	relPath string,
	parts []string,
	isAbs bool,
	policy symlinkPolicy,
) ([]string, bool, bool, error) {
	// Dispatch by explicit policy so guest-root absolute links are accepted only
	// for verified role:* outputs or SkiffOS root_overlay/ subtrees.
	switch policy {
	case symlinkPolicyGuestRoot:
		if isAbs {
			nodes, err := validateGuestRootAbsoluteSymlinkParts(relPath, parts)
			if err != nil {
				return nil, false, false, err
			}
			return nodes, true, false, nil
		}
		nodes, err := validateSafeRelativeSymlinkParts(relPath, parts, false)
		if err != nil {
			return nil, false, false, err
		}
		return nodes, false, false, nil
	case symlinkPolicySkiffOSOverlay, symlinkPolicySkiffOSOverlayStripAbsolute:
		if overlayRel, inOverlay := cutRootOverlayRel(relPath); inOverlay {
			if isAbs {
				nodes, err := validateGuestRootAbsoluteSymlinkParts(relPath, parts)
				if err != nil {
					return nil, false, false, err
				}
				return nodes, true, policy == symlinkPolicySkiffOSOverlayStripAbsolute, nil
			}
			// Relative symlinks inside root_overlay/ must stay within the guest root_overlay/.
			nodes, err := validateSafeRelativeSymlinkParts(overlayRel, parts, false)
			if err != nil {
				return nil, false, false, errors.Wrapf(err, "root_overlay symlink %q", relPath)
			}
			return nodes, false, false, nil
		}
		nodes, err := validateSafeRelativeSymlinkParts(relPath, parts, isAbs)
		if err != nil {
			return nil, false, false, err
		}
		return nodes, false, false, nil
	case symlinkPolicyAsStored:
		return parts, isAbs, false, nil
	default:
		nodes, err := validateSafeRelativeSymlinkParts(relPath, parts, isAbs)
		if err != nil {
			return nil, false, false, err
		}
		return nodes, false, false, nil
	}
}

// validateGuestRootAbsoluteSymlinkParts verifies that an absolute symlink
// inside a verified guest rootfs (such as bin/sh -> /usr/bin/dash) contains
// only valid components, no ambiguous ".." after a named segment, and never
// traverses above the guest root.
func validateGuestRootAbsoluteSymlinkParts(relPath string, parts []string) ([]string, error) {
	// Reject malformed components, root escapes, and ambiguous ".." hops.
	depth := 0
	seenNormal := false
	for _, part := range parts {
		if part == "" || strings.Contains(part, "/") || strings.ContainsRune(part, 0) {
			return nil, errors.Wrapf(ErrUnsupportedEntry, "symlink %q has invalid target component %q", relPath, part)
		}
		switch part {
		case ".":
			continue
		case "..":
			if seenNormal {
				return nil, errors.Wrapf(
					ErrSymlinkEscape,
					"symlink %q target \"/%s\" contains ambiguous \"..\" after named component",
					relPath,
					strings.Join(parts, "/"),
				)
			}
			depth--
			if depth < 0 {
				return nil, errors.Wrapf(ErrSymlinkEscape, "symlink %q target \"/%s\" escapes guest root", relPath, strings.Join(parts, "/"))
			}
		default:
			seenNormal = true
			depth++
		}
	}
	return slices.Clone(parts), nil
}

// formatValidatedSymlinkTarget formats validated UnixFS symlink components as a
// canonical POSIX target string for TreeManifest entries.
func formatValidatedSymlinkTarget(nodes []string, isAbs bool) string {
	if !isAbs {
		return strings.Join(nodes, "/")
	}
	if len(nodes) == 0 || (len(nodes) == 1 && nodes[0] == ".") {
		return "/"
	}
	return "/" + strings.Join(nodes, "/")
}

// validateSafeRelativeSymlinkParts checks a UnixFS Readlink result and returns
// its normalized relative path components when the link stays inside the tree.
func validateSafeRelativeSymlinkParts(relPath string, parts []string, isAbs bool) ([]string, error) {
	// Reject absolute targets and malformed empty or slash-bearing components.
	if isAbs {
		return nil, errors.Wrapf(ErrSymlinkEscape, "symlink %q has absolute target \"/%s\"", relPath, strings.Join(parts, "/"))
	}
	if len(parts) == 0 {
		return nil, errors.Wrapf(ErrUnsupportedEntry, "symlink %q has empty target", relPath)
	}
	for _, part := range parts {
		if part == "" || strings.Contains(part, "/") || strings.ContainsRune(part, 0) {
			return nil, errors.Wrapf(ErrUnsupportedEntry, "symlink %q has invalid target component %q", relPath, part)
		}
	}
	return validateSafeRelativeSymlink(relPath, strings.Join(parts, "/"))
}

// validateSafeRelativeSymlink verifies that target is a non-empty relative
// symlink that never escapes the tree root from relPath and contains no
// ambiguous ".." after a named component (whose POSIX meaning depends on
// whether an intermediate component is itself a symlink), returning the
// validated UnixFS path components.
func validateSafeRelativeSymlink(relPath, target string) ([]string, error) {
	// Reject empty, NUL-containing, or absolute symlink targets explicitly.
	if target == "" {
		return nil, errors.Wrapf(ErrUnsupportedEntry, "symlink %q has empty target", relPath)
	}
	if strings.ContainsRune(target, 0) {
		return nil, errors.Wrapf(ErrUnsupportedEntry, "symlink %q target contains NUL byte", relPath)
	}
	if strings.HasPrefix(target, "/") {
		return nil, errors.Wrapf(ErrSymlinkEscape, "symlink %q has absolute target %q", relPath, target)
	}

	// Walk raw segments in order without path.Clean so an intermediate symlink
	// followed by ".." is never silently rewritten and cannot escape the root.
	parentDepth := parentDepthOfRelPath(relPath)
	depth := parentDepth
	seenNormal := false
	rawSegs := strings.Split(target, "/")
	nodes := make([]string, 0, len(rawSegs))
	for _, seg := range rawSegs {
		switch seg {
		case "", ".":
			continue
		case "..":
			if seenNormal {
				return nil, errors.Wrapf(
					ErrSymlinkEscape,
					"symlink %q target %q contains ambiguous \"..\" after named component",
					relPath,
					target,
				)
			}
			depth--
			if depth < 0 {
				return nil, errors.Wrapf(ErrSymlinkEscape, "symlink %q target %q escapes tree root", relPath, target)
			}
			nodes = append(nodes, "..")
		default:
			seenNormal = true
			depth++
			nodes = append(nodes, seg)
		}
	}
	if len(nodes) == 0 {
		nodes = []string{"."}
	}
	return nodes, nil
}

// parentDepthOfRelPath returns the number of directory levels above relPath
// inside its tree root (0 for a top-level entry).
func parentDepthOfRelPath(relPath string) int {
	cleanRel := path.Clean(strings.TrimPrefix(relPath, "/"))
	parentDir := path.Dir(cleanRel)
	if parentDir == "." || parentDir == "" || parentDir == "/" {
		return 0
	}
	return len(strings.Split(parentDir, "/"))
}
