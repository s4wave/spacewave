//go:build !js

package proxy

// TargetSnapshot summarizes one mounted RuntimeTarget inside a Pool for UI
// projection and diagnostics, matching MultiTargetWorkspace.tla.
type TargetSnapshot struct {
	// Target is the parsed RuntimeTarget endpoint.
	Target RuntimeTarget
	// State is the target's isolated connection phase and error state.
	State ProxyState
	// ReadPlane is "none", "srpc", or "s4db_ro" (never "s4db_ro" for remote targets).
	ReadPlane string
	// Focused reports whether this target is the workspace's activeView.
	Focused bool
}
