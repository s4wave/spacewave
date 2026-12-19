//go:build !linux && !darwin

package os_build

import "io/fs"

// toolRootStatExtra returns zero platform stat metadata on non-Linux/macOS hosts.
func toolRootStatExtra(_ fs.FileInfo) (int64, uint64) {
	return 0, 0
}
