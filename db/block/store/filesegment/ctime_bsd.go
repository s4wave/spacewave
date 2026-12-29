//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package block_store_filesegment

import (
	"io/fs"
	"syscall"
)

// StatChangeTime returns the status-change time (ctime) of info in Unix
// nanoseconds, or 0 when unavailable.
func StatChangeTime(info fs.FileInfo) int64 {
	if info == nil {
		return 0
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st == nil {
		return 0
	}
	return st.Ctimespec.Nano()
}
