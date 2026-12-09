package forge_sandbox

import forge_runtime "github.com/s4wave/spacewave/forge/runtime"

// ReconcileResult reports whether a persisted runtime is still alive on this
// host.
type ReconcileResult struct {
	// Running is true when the persisted runtime is still active on the host.
	Running bool
	// Cleanup holds a confirmed CleanupReceipt when Running is false.
	Cleanup *forge_runtime.CleanupReceipt
}
