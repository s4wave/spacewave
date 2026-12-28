package forge_sandbox_checkpoint

import (
	"context"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
)

// CrashCheckpointParams carries metadata for CaptureCrashCheckpoint.
type CrashCheckpointParams struct {
	// Key is the target World object key (from BuildObjectKey).
	Key string
	// SpecDigest is the SandboxSpec content digest.
	SpecDigest string
	// BackendID identifies the backend that ran the failed sandbox.
	BackendID string
	// BackendABIVersion records the backend ABI version.
	BackendABIVersion string
	// ParentCheckpointKey optionally links the crash checkpoint to an ancestor.
	ParentCheckpointKey string
	// Label optionally describes the failure context.
	Label string
	// ThumbnailRef optionally attaches the last captured graphical frame.
	ThumbnailRef *block.BlockRef
	// CreatedAt overrides time.Now().UTC() when non-zero.
	CreatedAt time.Time
}

// CaptureCrashCheckpoint freezes overlay's writable upper layer in O(1) and
// commits an immutable SandboxCheckpoint marked crash_checkpoint=true so dirty
// guest writes remain inspectable for post-mortem debugging.
func CaptureCrashCheckpoint(
	ctx context.Context,
	eng world.Engine,
	overlay *OverlayCheckpoint,
	params CrashCheckpointParams,
) (*SandboxCheckpoint, error) {
	// Require a World engine and live overlay before freezing crash state.
	if eng == nil {
		return nil, errors.New("sandbox checkpoint: world engine is required")
	}
	if overlay == nil {
		return nil, errors.Wrap(ErrOverlayReleased, "overlay is nil")
	}

	// Freeze the dirty upper overlay in O(1) so subsequent cleanup cannot alter it.
	overlayRef, err := overlay.FreezeUpperOverlay(ctx)
	if err != nil {
		return nil, errors.Wrap(err, "freeze crash overlay")
	}

	// Build and persist the immutable crash checkpoint World object.
	createdAt := params.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	cp := &SandboxCheckpoint{
		SpecDigest:          params.SpecDigest,
		BackendId:           params.BackendID,
		BackendAbiVersion:   params.BackendABIVersion,
		OverlayRootRef:      overlayRef,
		ParentCheckpointKey: params.ParentCheckpointKey,
		CrashCheckpoint:     true,
		ThumbnailRef:        params.ThumbnailRef.Clone(),
		CreatedAt:           timestamp.New(createdAt),
		Label:               params.Label,
	}
	if err := SaveCheckpoint(ctx, eng, params.Key, cp); err != nil {
		return nil, err
	}
	return cp, nil
}
