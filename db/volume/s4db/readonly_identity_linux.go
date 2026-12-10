//go:build linux

package volume_s4db

import (
	"os"
	"syscall"
)

// fileDevIno extracts POSIX device and inode numbers from info.
func fileDevIno(info os.FileInfo) (uint64, uint64) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0, 0
	}
	return st.Dev, st.Ino
}
