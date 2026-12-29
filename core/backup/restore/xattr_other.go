//go:build windows || js

package backup_restore

import "github.com/s4wave/spacewave/db/unixfs"

// applyFileXattrs is a no-op on platforms without POSIX lsetxattr support.
func applyFileXattrs(_ string, _ []unixfs.FSXattr) error {
	return nil
}
