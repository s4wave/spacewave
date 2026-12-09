package forge_sandbox

// RestoreRequest carries the checkpoint and target runtime identity for
// SandboxRuntime.Restore.
type RestoreRequest struct {
	// Start carries the base start parameters for the restored sandbox.
	Start *StartRequest
	// CheckpointKey is the SandboxCheckpoint object key being restored.
	CheckpointKey string
	// ExpectedAbiVersion is the checkpoint's recorded backend ABI version.
	ExpectedAbiVersion string
	// DiskOnlyColdBoot allows cold-booting from the disk overlay when memory
	// state ABI does not match.
	DiskOnlyColdBoot bool
}
