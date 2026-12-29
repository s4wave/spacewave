//go:build !windows && !js

package backup_restore

import (
	"strings"
	"syscall"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	"golang.org/x/sys/unix"
)

// applyFileXattrs restores non-ephemeral, non-privileged extended attributes
// onto a single restored file or symlink without following symbolic links.
func applyFileXattrs(destPath string, xattrs []unixfs.FSXattr) error {
	// Skip empty attribute sets without touching the filesystem.
	if len(xattrs) == 0 {
		return nil
	}

	// Write each safe extended attribute via Lsetxattr, tolerating unsupported filesystems.
	for _, xa := range xattrs {
		if isUnsafeRestoreXattr(xa.Name) {
			continue
		}
		err := unix.Lsetxattr(destPath, xa.Name, xa.Value, 0)
		if err == nil || errors.Is(err, syscall.ENOTSUP) || errors.Is(err, syscall.EOPNOTSUPP) || errors.Is(err, syscall.EPERM) {
			continue
		}
		return errors.Wrapf(err, "set xattr %s on %s", xa.Name, destPath)
	}
	return nil
}

// isUnsafeRestoreXattr reports whether name is an OS-privileged or ephemeral
// xattr that restore must not write.
func isUnsafeRestoreXattr(name string) bool {
	if name == "" {
		return true
	}
	for _, prefix := range []string{"security.", "system.", "trusted."} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return name == "com.apple.quarantine" || name == "com.apple.lastuseddate#PS" || name == "com.apple.macl"
}
