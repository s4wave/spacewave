//go:build windows

package space_world

import (
	"io/fs"
	"syscall"
	"testing"
)

// TestIsReplayGapClassifiesWindowsDiskFull checks that replay waits on the
// errors Windows returns for a full disk.
func TestIsReplayGapClassifiesWindowsDiskFull(t *testing.T) {
	// ERROR_HANDLE_DISK_FULL is 39 and ERROR_DISK_FULL is 112.
	for _, errno := range []syscall.Errno{39, 112} {
		if !isReplayGap(&fs.PathError{Op: "write", Path: "blocks", Err: errno}) {
			t.Errorf("error %d (%v) is not a replay gap", uint32(errno), errno)
		}
	}

	// Access denied is not a full disk.
	if isReplayGap(syscall.ERROR_ACCESS_DENIED) {
		t.Error("ERROR_ACCESS_DENIED is a replay gap")
	}
}
