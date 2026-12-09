package forge_sandbox_checkpoint

import (
	"context"
	"strings"
	"time"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

const (
	// ObjectKeyPrefix is the stable World object key prefix for
	// SandboxCheckpoint records.
	ObjectKeyPrefix = "sandbox-checkpoint/"
	// ParentCheckpointPredicate links a child SandboxCheckpoint to its parent
	// checkpoint object key in the World graph.
	ParentCheckpointPredicate = "<spacewave/sandbox-checkpoint/parent>"
)

// BuildObjectKey builds a World object key for a SandboxCheckpoint ID.
func BuildObjectKey(id string) string {
	return ObjectKeyPrefix + id
}

// ParseObjectKey extracts the checkpoint ID from a SandboxCheckpoint object
// key, rejecting keys outside ObjectKeyPrefix or with empty IDs.
func ParseObjectKey(key string) (string, error) {
	if !strings.HasPrefix(key, ObjectKeyPrefix) {
		return "", errors.Wrapf(ErrCheckpointInvalid, "key %q missing prefix %q", key, ObjectKeyPrefix)
	}
	id := strings.TrimPrefix(key, ObjectKeyPrefix)
	if id == "" || strings.Contains(id, "/") {
		return "", errors.Wrapf(ErrCheckpointInvalid, "invalid checkpoint id in key %q", key)
	}
	return id, nil
}

// ValidateCheckpoint verifies that cp carries the required immutable fields
// before it is committed to a World.
func ValidateCheckpoint(cp *SandboxCheckpoint) error {
	if cp == nil {
		return errors.Wrap(ErrCheckpointInvalid, "checkpoint is nil")
	}
	if cp.GetBackendId() == "" {
		return errors.Wrap(ErrCheckpointInvalid, "backend_id is required")
	}
	if cp.GetOverlayRootRef() == nil || cp.GetOverlayRootRef().GetEmpty() {
		return errors.Wrap(ErrCheckpointInvalid, "overlay_root_ref is required")
	}
	return nil
}

// PutCheckpoint commits an immutable SandboxCheckpoint World object inside the
// caller's write WorldState transaction, sets its World ObjectType, and records
// its parent lineage quad when parent_checkpoint_key is set.
func PutCheckpoint(ctx context.Context, ws world.WorldState, key string, cp *SandboxCheckpoint) error {
	// Validate the key, checkpoint fields, and immutability before writing.
	if _, err := ParseObjectKey(key); err != nil {
		return err
	}
	if err := ValidateCheckpoint(cp); err != nil {
		return err
	}
	exists, err := ws.HasObject(ctx, key)
	if err != nil {
		return errors.Wrapf(err, "check checkpoint existence %s", key)
	}
	if exists {
		return errors.Wrapf(ErrCheckpointExists, "%s", key)
	}

	// Write the SandboxCheckpoint block and tag its World ObjectType.
	if _, _, err := world.AccessWorldObject(ctx, ws, key, true, func(bcs *block.Cursor) error {
		bcs.SetBlock(cp, true)
		return nil
	}); err != nil {
		return errors.Wrapf(err, "persist sandbox checkpoint %s", key)
	}
	if err := world_types.SetObjectType(ctx, ws, key, SandboxCheckpointTypeID); err != nil {
		return errors.Wrapf(err, "set sandbox checkpoint object type %s", key)
	}

	// Record the parent lineage edge in the World graph when present.
	if parentKey := cp.GetParentCheckpointKey(); parentKey != "" {
		if err := ws.SetGraphQuad(ctx, world.NewGraphQuadWithKeys(key, ParentCheckpointPredicate, parentKey, "")); err != nil {
			return errors.Wrapf(err, "link parent checkpoint %s -> %s", key, parentKey)
		}
	}
	return nil
}

// GetCheckpoint reads a SandboxCheckpoint World object from ws.
func GetCheckpoint(ctx context.Context, ws world.WorldState, key string) (*SandboxCheckpoint, error) {
	// Check existence before opening the object block cursor.
	exists, err := ws.HasObject(ctx, key)
	if err != nil {
		return nil, errors.Wrapf(err, "check checkpoint %s", key)
	}
	if !exists {
		return nil, errors.Wrapf(ErrCheckpointNotFound, "%s", key)
	}

	// Unmarshal the SandboxCheckpoint block from the World object.
	var cp *SandboxCheckpoint
	if _, _, err := world.AccessWorldObject(ctx, ws, key, false, func(bcs *block.Cursor) error {
		var uErr error
		cp, uErr = block.UnmarshalBlock[SandboxCheckpoint](ctx, bcs)
		return uErr
	}); err != nil {
		return nil, errors.Wrapf(err, "read sandbox checkpoint %s", key)
	}
	return cp, nil
}

// SaveCheckpoint commits cp to eng in a single World write transaction,
// retrying on superseded roots.
func SaveCheckpoint(ctx context.Context, eng world.Engine, key string, cp *SandboxCheckpoint) error {
	const maxStaleRetries = 8
	var err error
	for attempt := 0; attempt <= maxStaleRetries; attempt++ {
		if err = ctx.Err(); err != nil {
			return err
		}
		err = world.ExecTransaction(ctx, eng, true, func(ctx context.Context, ws world.WorldState) error {
			return PutCheckpoint(ctx, ws, key, cp)
		})
		if !world.IsSuperseded(err) {
			return err
		}
	}
	return err
}

// LoadCheckpoint loads a SandboxCheckpoint from eng in a read-only World
// transaction.
func LoadCheckpoint(ctx context.Context, eng world.Engine, key string) (*SandboxCheckpoint, error) {
	var cp *SandboxCheckpoint
	err := world.ExecTransaction(ctx, eng, false, func(ctx context.Context, ws world.WorldState) error {
		var getErr error
		cp, getErr = GetCheckpoint(ctx, ws, key)
		return getErr
	})
	if err != nil {
		return nil, err
	}
	return cp, nil
}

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
