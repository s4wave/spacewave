//go:build linux

package main

import (
	"os"

	os_mounthelper "github.com/s4wave/spacewave/os/mounthelper"
)

// runMountHelper makes one FUSE mount and reports true when this process was
// started as the mount helper.
func runMountHelper() bool {
	if !os_mounthelper.Invoked() {
		return false
	}
	if err := os_mounthelper.Run(os.Args[1:]); err != nil {
		_, _ = os.Stderr.WriteString("spacewave-guestbridge: " + err.Error() + "\n")
		os.Exit(1)
	}
	return true
}
