//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package block_store_filesegment

import "io/fs"

// StatChangeTime returns 0 on platforms whose FileInfo carries no ctime.
func StatChangeTime(fs.FileInfo) int64 {
	return 0
}
