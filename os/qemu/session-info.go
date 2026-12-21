package os_qemu

// SessionInfo reports the paths and liveness of a QEMU session directory.
type SessionInfo struct {
	// RuntimeDir is the session state directory.
	RuntimeDir string
	// PID is the recorded QEMU process ID, or 0 if not present.
	PID int
	// Running reports whether the recorded QEMU process is alive.
	Running bool
	// Accel records the resolved accelerator used when starting this session.
	Accel string
	// ConsoleSocket is the Unix domain socket path for interactive serial I/O.
	ConsoleSocket string
	// QMPSocket is the Unix domain socket path for QMP control commands.
	QMPSocket string
	// SerialLog is the persistent guest serial output log path.
	SerialLog string
	// PIDFile is the QEMU pidfile path.
	PIDFile string
	// SerialLogBytes is the current byte size of SerialLog.
	SerialLogBytes int64
}
