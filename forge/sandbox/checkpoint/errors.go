// Package forge_sandbox_checkpoint implements content-addressed sandbox
// checkpoints backed by Hydra copy-on-write UnixFS overlays, streaming chunked
// zstd VM RAM blocks, strict backend ABI fencing, and immutable World objects.
package forge_sandbox_checkpoint

import (
	"fmt"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

var (
	// ErrCheckpointABIMismatch is returned when restoring a checkpoint in full
	// mode on a backend whose ID or ABI version differs from the checkpoint.
	ErrCheckpointABIMismatch = forge_sandbox.ErrAbiMismatch
	// ErrCheckpointExists is returned when writing to an already committed
	// immutable SandboxCheckpoint object key.
	ErrCheckpointExists = errors.New("sandbox checkpoint: object key already exists")
	// ErrCheckpointNotFound is returned when loading a missing checkpoint key.
	ErrCheckpointNotFound = errors.New("sandbox checkpoint: not found")
	// ErrCheckpointInvalid is returned when a SandboxCheckpoint is missing
	// required fields such as backend_id or overlay_root_ref.
	ErrCheckpointInvalid = errors.New("sandbox checkpoint: invalid checkpoint")
	// ErrRAMChunkNotFound is returned when a referenced RAM chunk block is
	// missing from the Hydra block store during restore.
	ErrRAMChunkNotFound = errors.New("sandbox checkpoint: RAM chunk block not found")
	// ErrRAMManifestInvalid is returned when a VmStateManifest has an
	// unsupported codec, invalid chunk size, or mismatched chunk metadata.
	ErrRAMManifestInvalid = errors.New("sandbox checkpoint: invalid VM state manifest")
	// ErrOverlayReleased is returned when operating on a released
	// OverlayCheckpoint.
	ErrOverlayReleased = errors.New("sandbox checkpoint: overlay checkpoint released")
)

// ABIMismatchError describes a rejected full checkpoint restore caused by a
// backend ID or ABI version mismatch. It unwraps to ErrCheckpointABIMismatch.
type ABIMismatchError struct {
	// CheckpointBackendID is the backend recorded in the checkpoint.
	CheckpointBackendID string
	// HostBackendID is the target host backend attempting the restore.
	HostBackendID string
	// CheckpointABIVersion is the ABI version recorded in the checkpoint.
	CheckpointABIVersion string
	// HostABIVersion is the target host backend ABI version.
	HostABIVersion string
}

// Error formats the ABI mismatch details.
func (e *ABIMismatchError) Error() string {
	return fmt.Sprintf(
		"%v: checkpoint=(backend=%q abi=%q) host=(backend=%q abi=%q)",
		ErrCheckpointABIMismatch,
		e.CheckpointBackendID,
		e.CheckpointABIVersion,
		e.HostBackendID,
		e.HostABIVersion,
	)
}

// Unwrap allows errors.Is(err, ErrCheckpointABIMismatch) and
// errors.Is(err, forge_sandbox.ErrAbiMismatch) to match this error.
func (e *ABIMismatchError) Unwrap() error {
	return ErrCheckpointABIMismatch
}
