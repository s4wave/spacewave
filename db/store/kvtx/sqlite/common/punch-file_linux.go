//go:build linux

package common

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// punchFile hands the blocks of n bytes at off back to the file system. The
// range reads as zeros and the file keeps its size.
func punchFile(f *os.File, off, n int64) error {
	for {
		err := unix.Fallocate(int(f.Fd()), unix.FALLOC_FL_PUNCH_HOLE|unix.FALLOC_FL_KEEP_SIZE, off, n)
		if err != unix.EINTR {
			return err
		}
	}
}

// nextData returns the bounds of the first range at or past off that holds
// blocks, and ok false when none does.
func nextData(f *os.File, off int64) (start, end int64, ok bool, err error) {
	// Find the range's start, then the hole that ends it, which every file has
	// at its end.
	start, err = unix.Seek(int(f.Fd()), off, unix.SEEK_DATA)
	if errors.Is(err, unix.ENXIO) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	end, err = unix.Seek(int(f.Fd()), start, unix.SEEK_HOLE)
	if errors.Is(err, unix.ENXIO) {
		return 0, 0, false, nil
	}
	return start, end, err == nil, err
}
