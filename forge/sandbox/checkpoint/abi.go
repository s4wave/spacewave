package forge_sandbox_checkpoint

import (
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
)

// RestorePlan describes the validated restore artifacts selected by
// ValidateRestoreABI for launching a sandbox from a SandboxCheckpoint.
type RestorePlan struct {
	// OverlayRootRef is the immutable frozen upper overlay root to mount as a
	// read-only lower layer under a fresh writable upper layer.
	OverlayRootRef *block.BlockRef
	// RestoreRAM reports whether guest RAM state should be streamed into the
	// backend during restore. False in disk-only cold-boot mode or when the
	// checkpoint captured no RAM state.
	RestoreRAM bool
	// VmStateManifestRef is the Hydra block reference of the VmStateManifest
	// when RestoreRAM is true and a manifest ref was recorded.
	VmStateManifestRef *block.BlockRef
	// VmStateManifest is the inline VmStateManifest when RestoreRAM is true and
	// an inline manifest was recorded.
	VmStateManifest *VmStateManifest
	// EffectiveMode is the normalized RestoreMode applied by validation.
	EffectiveMode RestoreMode
}

// ValidateRestoreABI enforces the strict backend_abi_version fence before a
// checkpoint restore begins.
//
// In RESTORE_MODE_FULL (the default when mode is RESTORE_MODE_UNKNOWN), both
// backend_id and backend_abi_version must match the host backend exactly, or
// validation fails closed with an ABIMismatchError wrapping
// ErrCheckpointABIMismatch.
//
// In RESTORE_MODE_DISK_ONLY_COLD_BOOT, the caller explicitly opts into
// restoring overlay_root_ref alone while discarding any stored VM RAM state,
// permitting cold boot across ABI versions.
func ValidateRestoreABI(
	cp *SandboxCheckpoint,
	hostBackendID string,
	hostABIVersion string,
	mode RestoreMode,
) (*RestorePlan, error) {
	// Require a valid checkpoint with an immutable overlay root reference.
	if cp == nil {
		return nil, errors.Wrap(ErrCheckpointInvalid, "checkpoint is nil")
	}
	overlayRef := cp.GetOverlayRootRef()
	if overlayRef == nil || overlayRef.GetEmpty() {
		return nil, errors.Wrap(ErrCheckpointInvalid, "overlay_root_ref is required")
	}
	if hostBackendID == "" {
		return nil, errors.Wrap(ErrCheckpointInvalid, "host backend_id is required")
	}

	// Normalize an unset restore mode to full restore.
	effectiveMode := mode
	if effectiveMode == RestoreMode_RESTORE_MODE_UNKNOWN {
		effectiveMode = RestoreMode_RESTORE_MODE_FULL
	}

	// Allow disk-only cold boot across ABI versions by discarding RAM state.
	if effectiveMode == RestoreMode_RESTORE_MODE_DISK_ONLY_COLD_BOOT {
		return &RestorePlan{
			OverlayRootRef: overlayRef.Clone(),
			RestoreRAM:     false,
			EffectiveMode:  effectiveMode,
		}, nil
	}
	if effectiveMode != RestoreMode_RESTORE_MODE_FULL {
		return nil, errors.Wrapf(ErrCheckpointInvalid, "unsupported restore mode %v", mode)
	}

	// Fail closed when backend_id or backend_abi_version differs in full mode.
	if cp.GetBackendId() != hostBackendID || cp.GetBackendAbiVersion() != hostABIVersion {
		return nil, &ABIMismatchError{
			CheckpointBackendID:  cp.GetBackendId(),
			HostBackendID:        hostBackendID,
			CheckpointABIVersion: cp.GetBackendAbiVersion(),
			HostABIVersion:       hostABIVersion,
		}
	}

	// Include VM RAM state references when the checkpoint recorded RAM state.
	manifestRef := cp.GetVmStateManifestRef()
	inlineManifest := cp.GetVmStateManifest()
	hasRAM := (manifestRef != nil && !manifestRef.GetEmpty()) ||
		(inlineManifest != nil && len(inlineManifest.GetChunks()) > 0)
	return &RestorePlan{
		OverlayRootRef:     overlayRef.Clone(),
		RestoreRAM:         hasRAM,
		VmStateManifestRef: manifestRef.Clone(),
		VmStateManifest:    inlineManifest,
		EffectiveMode:      effectiveMode,
	}, nil
}
