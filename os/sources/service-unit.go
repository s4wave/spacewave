package os_sources

// ServiceUnit records one init service or unit discovered inside a staged root.
type ServiceUnit struct {
	// Name is the unit or init script name (for example, "systemd-journald.service").
	Name string
	// InitSystem identifies the init system ("systemd", "openrc", "sysvinit",
	// "busybox", "spacewave-init").
	InitSystem string
	// Path is the staged root-relative path of the service unit file.
	Path string
	// EnabledByDefault reports whether the staged root enables this unit on boot.
	EnabledByDefault bool
	// ReconciledAction records how Spacewave OS handled this unit ("keep", "mask",
	// "defer-to-spacewave-init").
	ReconciledAction string
}
