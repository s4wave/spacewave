package forge_sandbox

// SnapshotResult holds the references produced by SandboxRuntime.Snapshot.
type SnapshotResult struct {
	// BackendID identifies the backend that created the snapshot.
	BackendID string
	// AbiVersion identifies the checkpoint ABI compatibility version.
	AbiVersion string
	// OverlayRootRef is the frozen upper overlay root reference.
	OverlayRootRef string
	// VmStateRef is the optional chunked VM memory state reference.
	VmStateRef string
	// CheckpointKey is the World object key of the committed SandboxCheckpoint
	// when a WorldEngine is configured.
	CheckpointKey string
}
