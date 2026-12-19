package os_workspace_authoring_bridge

import (
	"context"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_checkout "github.com/s4wave/spacewave/db/unixfs/checkout"
	unixfs_sync "github.com/s4wave/spacewave/db/unixfs/sync"
)

// symlinkDecision classifies how production source projection handles a
// symbolic link found inside a pinned Space World Git or UnixFS tree.
type symlinkDecision int

const (
	// symlinkReject aborts source projection with ErrSymlinkEscape.
	symlinkReject symlinkDecision = iota
	// symlinkKeep materializes a safe intra-tree relative symlink verbatim.
	symlinkKeep
	// symlinkOmit skips an upstream target-rootfs skeleton or overlay symlink
	// without following or writing it to the projected staging directory.
	symlinkOmit
)

// projectUnixFSHandle projects a verified Space World Git or UnixFS tree into
// dstDir for Kconfig authoring. Safe intra-tree relative symlinks are kept;
// upstream target-rootfs skeleton and root_overlay symlinks are omitted without
// being followed or materialized; any other absolute or escaping symlink aborts
// projection with ErrSymlinkEscape before touching disk.
func projectUnixFSHandle(ctx context.Context, handle *unixfs.FSHandle, dstDir string) error {
	// Project the Space World tree through the symlink filter before writing files.
	if err := unixfs_checkout.Checkout(ctx, dstDir, handle, newSourceProjectionFilter(handle)); err != nil {
		if errors.Is(err, ErrSymlinkEscape) {
			return err
		}
		return errors.Wrap(err, "project pinned source")
	}

	// Enforce the post-condition that zero absolute or escaping symlinks landed on disk.
	return validateNoEscapingSymlinks(dstDir)
}

// newSourceProjectionFilter builds a UnixFS checkout filter that inspects each
// symlink target directly from the Space World handle without following it.
func newSourceProjectionFilter(rootHandle *unixfs.FSHandle) unixfs_sync.FilterCb {
	return func(ctx context.Context, filterPath string, nodeType unixfs.FSCursorNodeType) (bool, error) {
		// Pass regular files and directories straight through checkout.
		if !nodeType.GetIsSymlink() {
			return true, nil
		}

		// Read the stored symlink target without following the link or touching host disk.
		ch, _, err := rootHandle.LookupPath(ctx, filterPath)
		if ch != nil {
			defer ch.Release()
		}
		if err != nil {
			return false, errors.Wrapf(ErrSymlinkEscape, "lookup symlink %s: %v", filterPath, err)
		}
		parts, isAbs, err := ch.Readlink(ctx, "")
		if err != nil {
			return false, errors.Wrapf(ErrSymlinkEscape, "readlink %s: %v", filterPath, err)
		}
		target := unixfs.JoinPath(parts, isAbs)

		// Apply the production symlink policy before any link is materialized on disk.
		switch classifySourceSymlink(filterPath, target, isAbs) {
		case symlinkKeep:
			return true, nil
		case symlinkOmit:
			return false, nil
		default:
			return false, errors.Wrapf(ErrSymlinkEscape, "escaping symlink %s -> %s", filterPath, target)
		}
	}
}

// classifySourceSymlink decides whether a symlink at relPath pointing to target
// is kept (safe intra-tree relative link), omitted (upstream target-rootfs
// skeleton or root_overlay link never used by Kconfig), or rejected.
func classifySourceSymlink(relPath, target string, isAbs bool) symlinkDecision {
	// Normalize relPath and refuse empty or parent-escaping entry paths.
	cleanRel := path.Clean(strings.TrimPrefix(filepath.ToSlash(relPath), "/"))
	if cleanRel == "" || cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
		return symlinkReject
	}

	// Keep relative symlinks whose cleaned target stays strictly inside the tree root.
	cleanTarget := filepath.ToSlash(target)
	if !isAbs && cleanTarget != "" && !strings.HasPrefix(cleanTarget, "/") {
		resolved := path.Clean(path.Join(path.Dir(cleanRel), cleanTarget))
		if resolved != ".." && !strings.HasPrefix(resolved, "../") && !strings.HasPrefix(resolved, "/") {
			return symlinkKeep
		}
	}

	// Omit unsafe symlinks strictly inside target-rootfs skeleton or overlay payloads.
	if isTargetRootfsPayloadPath(cleanRel) {
		return symlinkOmit
	}
	return symlinkReject
}

// isTargetRootfsPayloadPath reports whether cleanRel resides inside an upstream
// Buildroot skeleton or SkiffOS/Buildroot target rootfs overlay subtree whose
// symlinks describe target-image files and are never Kconfig or Makefile inputs.
func isTargetRootfsPayloadPath(cleanRel string) bool {
	// Require a nested path inside a known target-rootfs skeleton or overlay directory.
	parts := strings.Split(cleanRel, "/")
	if len(parts) < 3 {
		return false
	}

	// Match Buildroot system skeleton trees (buildroot/system/skeleton/... or system/skeleton/...).
	if len(parts) >= 4 && parts[0] == "buildroot" && parts[1] == "system" && parts[2] == "skeleton" {
		return true
	}
	if parts[0] == "system" && parts[1] == "skeleton" {
		return true
	}

	// Match Buildroot package skeleton trees (buildroot/package/<pkg>/skeleton/... or package/<pkg>/skeleton/...).
	if len(parts) >= 5 && parts[0] == "buildroot" && parts[1] == "package" && parts[2] != "" && parts[3] == "skeleton" {
		return true
	}
	if len(parts) >= 4 && parts[0] == "package" && parts[1] != "" && parts[2] == "skeleton" {
		return true
	}

	// Match SkiffOS layer root_overlay and Buildroot board rootfs_overlay subtrees.
	dirParts := parts[1 : len(parts)-1]
	return slices.Contains(dirParts, "root_overlay") || slices.Contains(dirParts, "rootfs_overlay")
}
