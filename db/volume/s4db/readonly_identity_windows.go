//go:build windows

package volume_s4db

import "os"

// fileDevIno returns zero on Windows where os.SameFile compares file handles.
func fileDevIno(_ os.FileInfo) (uint64, uint64) {
	return 0, 0
}
