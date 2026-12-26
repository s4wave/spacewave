package packtable

import (
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// reserve makes the file system set memory aside for the n bytes of f at off,
// so a later write to their mapping cannot run out of it and fault.
func reserve(f *os.File, off, n int64) error {
	for {
		// A signal may interrupt it, and then nothing was set aside.
		err := unix.Fallocate(int(f.Fd()), 0, off, n) //nolint:gosec // a descriptor fits an int.
		if err != unix.EINTR {
			return err
		}
	}
}

// mapFile maps the n bytes of f at off for reads and writes that every mapping
// of the file shares.
func mapFile(f *os.File, off, n int64) ([]byte, error) {
	return unix.Mmap(int(f.Fd()), off, int(n), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED) //nolint:gosec // a descriptor fits an int.
}

// unmapFile ends a mapping. Nothing may read it any more.
func unmapFile(m []byte) error {
	return unix.Munmap(m)
}

// bootID names the current boot of the host.
func bootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	return strings.TrimSpace(string(data)), err
}
