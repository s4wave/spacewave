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
	// Error records the unmount errors, joined with semicolons, or is empty.
	Error string
	// LostWrites names the mounts that lost writes and why, joined with semicolons,
	// or is empty. The container is gone all the same.
	LostWrites string
	// RemoveCgroup is set when the container's cgroup could not be removed. Each
	// call tries again and returns nil once the cgroup is gone.
	RemoveCgroup func() error
}
