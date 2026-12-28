//go:build !js && !windows

package bldr_tui_host

import "io"

// Config configures one generic Bun TuiView host.
type Config struct {
	// BunPath is the path to the bun executable.
	BunPath string
	// ModuleURL is the URL of the TUI module to load.
	ModuleURL string
	// ExportName is the module export invoked as the entrypoint.
	ExportName string
	// PluginID identifies the plugin hosting the TUI.
	PluginID string
	// DaemonSocketPath is the path to the daemon Unix socket.
	DaemonSocketPath string
	// SessionIndex selects the Session index within the daemon.
	SessionIndex uint32
	// SessionObjectKey identifies the Session object to attach to.
	SessionObjectKey string
	// SpaceName names the Space to open.
	SpaceName string
	// StateStoreID identifies the persistent state store.
	StateStoreID string
	// RestartLimit bounds consecutive restarts before failing.
	RestartLimit uint
	// Stdin supplies standard input to the hosted TUI process.
	Stdin io.Reader
	// Stdout receives standard output from the hosted TUI process.
	Stdout io.Writer
	// Stderr receives standard error from the hosted TUI process.
	Stderr io.Writer
}
