package unixfs_block

import (
	"bytes"
	"cmp"
	"slices"

	"github.com/s4wave/spacewave/db/unixfs"
)

// BackupExcludeXattr marks a macOS file or directory excluded from backup.
const BackupExcludeXattr = "com.apple.metadata:com_apple_backup_excludeItem"

// transientXattrs are ephemeral platform xattrs omitted during capture.
var transientXattrs = map[string]bool{
	"com.apple.quarantine":                 true,
	"com.apple.lastuseddate#PS":            true,
	"com.apple.macl":                       true,
	"com.apple.metadata:kMDItemWhereFroms": true,
	BackupExcludeXattr:                     true,
}

// IsTransientXattr reports whether name is an ephemeral extended attribute
// that capture should omit.
func IsTransientXattr(name string) bool {
	return transientXattrs[name]
}

// FilterXattrs returns a sorted copy of xattrs with transient entries omitted
// and reports whether any entry named BackupExcludeXattr.
func FilterXattrs(xattrs []*FSXattr) ([]*FSXattr, bool) {
	// Detect backup exclusions and retain non-ephemeral entries.
	var out []*FSXattr
	for _, xa := range xattrs {
		name := xa.GetName()
		if name == BackupExcludeXattr {
			return nil, true
		}
		if name == "" || IsTransientXattr(name) {
			continue
		}
		out = append(out, &FSXattr{Name: name, Value: bytes.Clone(xa.GetValue())})
	}
	if len(out) == 0 {
		return nil, false
	}

	// Keep the result sorted by attribute name for deterministic storage.
	slices.SortFunc(out, func(a, b *FSXattr) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
	return out, false
}

// CloneXattrs returns a sorted deep copy of xattrs.
func CloneXattrs(xattrs []*FSXattr) []*FSXattr {
	// Copy each attribute value before sorting into deterministic name order.
	if len(xattrs) == 0 {
		return nil
	}
	out := make([]*FSXattr, len(xattrs))
	for i, xa := range xattrs {
		out[i] = &FSXattr{Name: xa.GetName(), Value: bytes.Clone(xa.GetValue())}
	}
	slices.SortFunc(out, func(a, b *FSXattr) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
	return out
}

// XattrsEqual reports whether a and b contain identical extended attributes.
// Both slices must be sorted by Name.
func XattrsEqual(a, b []*FSXattr) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].GetName() != b[i].GetName() || !bytes.Equal(a[i].GetValue(), b[i].GetValue()) {
			return false
		}
	}
	return true
}

// FSXattrsEqual reports whether unixfs records a and block records b match.
// Both slices must be sorted by Name.
func FSXattrsEqual(a []unixfs.FSXattr, b []*FSXattr) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].GetName() || !bytes.Equal(a[i].Value, b[i].GetValue()) {
			return false
		}
	}
	return true
}

// GetXattrValue returns the value of the named xattr, or nil if not found.
func (n *FSNode) GetXattrValue(name string) []byte {
	for _, xa := range n.GetXattrs() {
		if xa.GetName() == name {
			return xa.GetValue()
		}
	}
	return nil
}

// SetXattr sets or replaces an xattr. Maintains sorted order by name.
func (n *FSNode) SetXattr(name string, value []byte) {
	for i, xa := range n.Xattrs {
		if xa.GetName() == name {
			n.Xattrs[i].Value = value
			return
		}
	}
	n.Xattrs = append(n.Xattrs, &FSXattr{Name: name, Value: value})
	slices.SortFunc(n.Xattrs, func(a, b *FSXattr) int {
		return cmp.Compare(a.GetName(), b.GetName())
	})
}

// RemoveXattr removes the named xattr. Returns false if not found.
func (n *FSNode) RemoveXattr(name string) bool {
	for i, xa := range n.Xattrs {
		if xa.GetName() == name {
			n.Xattrs = append(n.Xattrs[:i], n.Xattrs[i+1:]...)
			return true
		}
	}
	return false
}

// ListXattrNames returns all xattr names in sorted order.
func (n *FSNode) ListXattrNames() []string {
	xattrs := n.GetXattrs()
	names := make([]string, 0, len(xattrs))
	for _, xa := range xattrs {
		names = append(names, xa.GetName())
	}
	return names
}
