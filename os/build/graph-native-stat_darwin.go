//go:build darwin

package os_build

import (
	"io/fs"
	"syscall"
)

// toolRootStatExtra extracts the macOS change timestamp and inode number from
// info so metadata-only cache checks catch in-place file rewrites and chmods.
func toolRootStatExtra(info fs.FileInfo) (int64, uint64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0
	}
	return st.Ctimespec.Nano(), st.Ino
}
