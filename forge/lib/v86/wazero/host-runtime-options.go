package v86_wazero

// HostRuntimeOptions configures the Go v86 env runtime.
type HostRuntimeOptions struct {
	// InitialMemoryPages is the initial linear memory size in wasm pages.
	InitialMemoryPages uint32
}
