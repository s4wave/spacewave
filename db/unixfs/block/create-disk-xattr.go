//go:build !windows && !js

package unixfs_block

import (
	"cmp"
	"slices"

	"golang.org/x/sys/unix"
)

// ReadDiskXattrs reads non-ephemeral extended attributes from path without
// following symbolic links, and reports whether path carries
// BackupExcludeXattr. Missing xattr support or errors return nil, false, nil
// because extended attributes are best-effort across filesystems.
func ReadDiskXattrs(path string) ([]*FSXattr, bool, error) {
	// Read the extended attribute name list when the filesystem supports it.
	sz, err := unix.Llistxattr(path, nil)
	if err != nil || sz <= 0 {
		return nil, false, nil
	}
	buf := make([]byte, sz)
	sz, err = unix.Llistxattr(path, buf)
	if err != nil || sz <= 0 {
		return nil, false, nil
	}
	buf = buf[:sz]

	// Parse the null-terminated name list, detecting backup exclusion before
	// fetching any attribute values.
	var names []string
	for len(buf) > 0 {
		idx := 0
		for idx < len(buf) && buf[idx] != 0 {
			idx++
		}
		if idx == 0 {
			buf = buf[1:]
			continue
		}
		name := string(buf[:idx])
		next := buf[idx:]
		if len(next) > 0 {
			next = next[1:]
		}
		buf = next
		if name == BackupExcludeXattr {
			return nil, true, nil
		}
		if IsTransientXattr(name) {
			continue
		}
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil, false, nil
	}

	// Read each retained attribute value and return them sorted by name.
	slices.Sort(names)
	xattrs := make([]*FSXattr, 0, len(names))
	for _, name := range names {
		vsz, err := unix.Lgetxattr(path, name, nil)
		if err != nil || vsz < 0 {
			continue
		}
		val := make([]byte, vsz)
		vsz, err = unix.Lgetxattr(path, name, val)
		if err != nil || vsz > len(val) {
			// An empty buffer asks for the size again, so a value set between
			// the two calls reports more bytes than val holds.
			continue
		}
		xattrs = append(xattrs, &FSXattr{Name: name, Value: val[:vsz]})
	}
	slices.SortFunc(xattrs, func(a, b *FSXattr) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
	return xattrs, false, nil
}

// readFileXattrs reads extended attributes from a filesystem path for
// CreateFromDisk.
func readFileXattrs(path string) ([]*FSXattr, error) {
	xattrs, _, err := ReadDiskXattrs(path)
	return xattrs, err
}
