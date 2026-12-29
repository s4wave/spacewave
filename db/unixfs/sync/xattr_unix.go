//go:build !windows && !js

package unixfs_sync

import (
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"golang.org/x/sys/unix"
)

// SetXattrs writes non-privileged extended attributes onto the named entry
// inside the sync root without following symbolic links or escaping the root
// through intermediate symlink components.
func (f *rootChtimesFS) SetXattrs(name string, xattrs []unixfs.FSXattr) error {
	// Skip empty attribute sets without touching the filesystem.
	if len(xattrs) == 0 {
		return nil
	}

	// Resolve and verify the destination path stays confined within f.root.
	target, err := f.safePath(name)
	if err != nil {
		return err
	}

	// Apply each allowed extended attribute without following the leaf link.
	for _, xa := range xattrs {
		if isUnsafeRestoreXattr(xa.Name) {
			continue
		}
		err := unix.Lsetxattr(target, xa.Name, xa.Value, 0)
		if err == nil || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EPERM) {
			continue
		}
		return errors.Wrapf(err, "set xattr %s on %s", xa.Name, name)
	}
	return nil
}

// safePath validates name through f.root and resolves every parent directory
// symlink to guarantee unix.Lsetxattr cannot escape f.outPath.
func (f *rootChtimesFS) safePath(name string) (string, error) {
	// Resolve the canonical root directory before validating any child path.
	resolvedBase, err := filepath.EvalSymlinks(filepath.Clean(f.outPath))
	if err != nil {
		return "", errors.Wrap(err, "resolve sync root")
	}
	resolvedBase = filepath.Clean(resolvedBase)
	if name == "" || name == "." {
		return resolvedBase, nil
	}

	// Normalize the relative path and reject lexical escapes or absolute paths.
	slash := filepath.ToSlash(name)
	if strings.HasPrefix(slash, "/") {
		return "", errors.Errorf("xattr target must be relative: %s", name)
	}
	cleanRel := path.Clean(slash)
	if cleanRel == ".." || strings.HasPrefix(cleanRel, "../") {
		return "", errors.Errorf("xattr target escapes root: %s", name)
	}
	if cleanRel == "." {
		return resolvedBase, nil
	}

	// Require os.Root.Lstat to accept every intermediate component inside f.root.
	relFS := filepath.FromSlash(cleanRel)
	if _, err := f.root.Lstat(relFS); err != nil {
		return "", errors.Wrapf(err, "xattr target outside root: %s", name)
	}

	// Resolve parent directory symlinks to eliminate intermediate link traversal.
	parentRel := filepath.Dir(relFS)
	resolvedParent, err := filepath.EvalSymlinks(filepath.Join(resolvedBase, parentRel))
	if err != nil {
		return "", errors.Wrapf(err, "resolve xattr parent for %s", name)
	}
	resolvedParent = filepath.Clean(resolvedParent)

	// Verify the resolved parent stays contained inside resolvedBase.
	checkRel, err := filepath.Rel(resolvedBase, resolvedParent)
	if err != nil {
		return "", err
	}
	checkSlash := filepath.ToSlash(checkRel)
	if checkSlash == ".." || strings.HasPrefix(checkSlash, "../") {
		return "", errors.Errorf("xattr target parent escapes root: %s", name)
	}
	return filepath.Join(resolvedParent, filepath.Base(relFS)), nil
}

// isUnsafeRestoreXattr reports whether name belongs to a privileged or
// transient namespace that restore must never write.
func isUnsafeRestoreXattr(name string) bool {
	return name == "" ||
		strings.HasPrefix(name, "security.") ||
		strings.HasPrefix(name, "system.") ||
		strings.HasPrefix(name, "trusted.") ||
		unixfs_block.IsTransientXattr(name)
}
