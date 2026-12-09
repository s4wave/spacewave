package virtual

// CompositorLaunch holds the deterministic command, arguments, environment, and
// Wayland socket path for launching a headless compositor inside a sandbox.
type CompositorLaunch struct {
	// Kind is the resolved compositor mode.
	Kind CompositorKind
	// Binary is the executable to launch.
	Binary string
	// Args holds the command arguments.
	Args []string
	// Env holds sorted KEY=VALUE environment entries for the compositor.
	Env []string
	// WaylandSocketPath is the absolute Wayland socket path inside the sandbox.
	WaylandSocketPath string
}
