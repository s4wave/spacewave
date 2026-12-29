//go:build windows || js

package unixfs_sync

import "github.com/s4wave/spacewave/db/unixfs"

// SetXattrs is a no-op on platforms without extended attribute support.
func (*rootChtimesFS) SetXattrs(string, []unixfs.FSXattr) error {
	return nil
}
