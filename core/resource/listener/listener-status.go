package resource_listener

// ListenerStatus is the current listener state emitted to UI
// subscribers.
type ListenerStatus struct {
	// SocketPath is the resolved absolute socket path. Populated as
	// soon as the controller resolves the configured path, before the
	// first bind attempt.
	SocketPath string
	// Listening is true when the listener has an open Unix socket.
	// False before the first bind, while the runtime is handed off,
	// and while tearing down.
	Listening bool
	// ConnectedClients is the count of currently accepted client
	// connections on the listener socket.
	ConnectedClients uint32
}
