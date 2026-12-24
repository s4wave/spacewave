package os_container

// ExecCleanup records the ordered teardown facts of one Linux namespace
// container execution. Unmounting completes before closing /dev/s4fs.
type ExecCleanup struct {
	// RuntimeStopped records that the container process exited or never started.
	RuntimeStopped bool
	// MountsUnmounted counts the inner mounts (/dev, bind, UnixFS) unmounted in
	// reverse order.
	MountsUnmounted int
	// UnmountedRoot records that the root s4fs mountpoint was unmounted before
	// closing the /dev/s4fs device file descriptor.
	UnmountedRoot bool
	// Error records the teardown errors, joined with semicolons, or is empty.
	Error string
}

// addError records one teardown error.
func (c *ExecCleanup) addError(msg string) {
	if c.Error != "" {
		c.Error += "; "
	}
	c.Error += msg
}
