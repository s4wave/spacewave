package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// mountProc mounts /proc when this process is the first of a PID namespace that
// has none. Shells, Go and other tools read their own process there. Only a
// process inside the namespace can mount it. A virtual machine's init and other
// sandboxes mount it before they start this command.
func mountProc() error {
	// Keep a /proc someone else mounted.
	if os.Getpid() != 1 {
		return nil
	}
	if _, err := os.Lstat("/proc/self"); err == nil {
		return nil
	}

	// Mount the processes of this namespace.
	if err := os.MkdirAll("/proc", 0o555); err != nil {
		return err
	}
	if err := unix.Mount("proc", "/proc", "proc", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC, ""); err != nil {
		return &os.PathError{Op: "mount", Path: "/proc", Err: err}
	}
	return nil
}
