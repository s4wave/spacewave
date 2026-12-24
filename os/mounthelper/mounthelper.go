//go:build linux

// Package os_mounthelper mounts UnixFS FUSE trees in a guest that has no
// fusermount3. The program that serves a mount runs itself as the helper.
package os_mounthelper

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// Name is the program name bazil runs to make a FUSE mount.
const Name = "fusermount3"

// Invoked reports whether this process was started as the mount helper.
func Invoked() bool {
	return filepath.Base(os.Args[0]) == Name
}

// EnsurePath adds this executable to the end of PATH as fusermount3 when the
// system has none.
func EnsurePath() error {
	// Prefer an installed helper, which an unprivileged process needs.
	if _, err := exec.LookPath(Name); err == nil {
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}

	// Link this executable under the helper's name in a private directory.
	dir, err := os.MkdirTemp("", "spacewave-fusermount-")
	if err != nil {
		return err
	}
	if err := os.Symlink(executable, filepath.Join(dir, Name)); err != nil {
		return errors.Join(err, os.RemoveAll(dir))
	}

	// Append it. An empty PATH takes no separator, since an empty entry means the
	// current directory.
	if path := os.Getenv("PATH"); path != "" {
		dir = path + string(filepath.ListSeparator) + dir
	}
	return os.Setenv("PATH", dir)
}

// Run implements bazil's privileged system/data mount handshake. Run is neither
// a setuid helper nor a replacement for general fusermount3.
func Run(args []string) error {
	// Accept the adapter's fixed filesystem identity and optional read-only flag.
	if os.Geteuid() != 0 || len(args) != 4 || args[0] != "-o" || args[2] != "--" {
		return errors.New("mount helper requires root and bazil mount arguments")
	}
	options := strings.Split(args[1], ",")
	if len(options) < 2 || len(options) > 4 {
		return errors.New("mount helper requires fsname, subtype and optional ro/allow_other")
	}
	seen := make(map[string]bool, 3)
	for _, option := range options {
		if seen[option] || (option != "ro" && option != "allow_other" && option != "fsname=hydrafs" && option != "subtype=hydrafs") {
			return errors.New("unsupported mount option: " + option)
		}
		seen[option] = true
	}
	if !seen["fsname=hydrafs"] || !seen["subtype=hydrafs"] {
		return errors.New("mount helper requires the UnixFS filesystem identity")
	}
	comm, err := strconv.Atoi(os.Getenv("_FUSE_COMMFD"))
	if err != nil || comm != 3 {
		return errors.New("mount helper requires bazil communication fd 3")
	}

	// Open the kernel channel outside the served root and mount it directly.
	fd, err := unix.Open("/dev/fuse", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	data := "fd=" + strconv.Itoa(fd) + ",rootmode=40000,user_id=0,group_id=0"
	if seen["allow_other"] {
		data += ",allow_other"
	}
	flags := uintptr(unix.MS_NOSUID | unix.MS_NODEV)
	if seen["ro"] {
		flags |= unix.MS_RDONLY
	}
	if err := unix.Mount("spacewave-os", args[3], "fuse.hydrafs", flags, data); err != nil {
		return err
	}

	// Transfer the open channel to bazil. Undo the mount if bazil cannot
	// receive the channel.
	if err := unix.Sendmsg(comm, []byte{0}, unix.UnixRights(fd), nil, 0); err != nil {
		return errors.Join(err, unix.Unmount(args[3], 0))
	}
	return nil
}
