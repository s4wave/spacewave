package s4db

import (
	"golang.org/x/sys/unix"
)

// flushDurable makes earlier writes durable on the drive.
func (f *osFile) flushDurable() error {
	_, err := unix.FcntlInt(f.Fd(), unix.F_FULLFSYNC, 0)
	return err
}

// evict does nothing: darwin has no call that drops a file's cached pages.
func (f *osFile) evict() error {
	return nil
}

// writeback pushes dirty file pages to the drive without a full-drive
// F_FULLFSYNC barrier so background merges do not stall foreground commits.
// Manifest publication still calls flushDurable before committing.
func (f *osFile) writeback([]uint64) error {
	return unix.Fsync(int(f.Fd()))
}

// lowerThreadPriority puts the calling thread in the background band, which
// throttles its CPU and disk use while other work runs.
func lowerThreadPriority() error {
	return unix.Setpriority(unix.PRIO_DARWIN_THREAD, 0, unix.PRIO_DARWIN_BG)
}
