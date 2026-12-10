//go:build !js && !wasip1

package service

// Status describes the installation and runtime state of the standing service.
type Status struct {
	// Platform is the service manager format (darwin or linux).
	Platform Platform
	// UnitPath is the manifest path on disk.
	UnitPath string
	// Installed reports whether the manifest file exists on disk.
	Installed bool
	// Active reports whether launchctl or systemctl reports the service loaded.
	Active bool
	// StatePath is the configured state directory.
	StatePath string
	// Detail holds raw diagnostic output from the service manager when queried.
	Detail string
}
