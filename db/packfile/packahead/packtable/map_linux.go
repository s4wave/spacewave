package packtable

import (
	"os"
	"strings"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"
)

// openPrivate opens the file at path that this user's earlier process left. It
// refuses a link, and a file that another user owns or can write, whose
// locations could name any bytes of the packs.
func openPrivate(path string) (*os.File, error) {
	// Open the file itself, not what a link names.
	f, err := os.OpenFile(path, os.O_RDWR|unix.O_NOFOLLOW, 0) // #nosec G304 -- the caller chooses the path.
	if err != nil {
		return nil, err
	}

	// Check its owner and mode on the open file, which nobody can swap.
	var stat unix.Stat_t
	if err = unix.Fstat(int(f.Fd()), &stat); err == nil { //nolint:gosec // a descriptor fits an int.
		if stat.Mode&unix.S_IFMT != unix.S_IFREG || stat.Mode&0o077 != 0 || int(stat.Uid) != os.Geteuid() {
			err = errors.New("the table's file is not private to this user")
		}
	}
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return f, nil
}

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
