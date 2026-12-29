//go:build windows || js

package unixfs_block

// ReadDiskXattrs is a no-op on platforms without extended attribute support.
func ReadDiskXattrs(string) ([]*FSXattr, bool, error) {
	return nil, false, nil
}

// readFileXattrs is a no-op on platforms without extended attribute support.
func readFileXattrs(string) ([]*FSXattr, error) {
	return nil, nil
}
