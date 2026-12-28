package forge_sandbox_checkpoint

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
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

// Store bundles the Hydra and World handles used by SandboxRuntime backends to
// freeze copy-on-write overlays, stream chunked VM RAM blocks, and persist
// immutable SandboxCheckpoint World objects.
type Store struct {
	// WorldEngine persists and loads immutable SandboxCheckpoint World objects.
	WorldEngine world.Engine
	// BlockStore stores chunked VM RAM blocks and VmStateManifest records.
	// When nil, BucketTemplate.GetBlockStore() is used when BucketTemplate is set.
	BlockStore block.StoreOps
	// BucketTemplate supplies the Hydra bucket cursor template for O(1)
	// copy-on-write OverlayCheckpoint allocation and restore.
	BucketTemplate *bucket_lookup.Cursor
	// RAMChunkSize overrides DefaultRAMChunkSize when positive.
	RAMChunkSize int
}

// Configured reports whether s has at least one Hydra or World handle wired.
func (s *Store) Configured() bool {
	return s != nil && (s.WorldEngine != nil || s.BlockStore != nil || s.BucketTemplate != nil)
}

// ResolvedBlockStore returns BlockStore when set, falling back to
// BucketTemplate.GetBlockStore() when BucketTemplate is configured.
func (s *Store) ResolvedBlockStore() block.StoreOps {
	if s == nil {
		return nil
	}
	if s.BlockStore != nil {
		return s.BlockStore
	}
	if s.BucketTemplate != nil {
		return s.BucketTemplate.GetBlockStore()
	}
	return nil
}

// NewCheckpointKey allocates a unique SandboxCheckpoint World object key
// derived from runtimeID and random entropy.
func NewCheckpointKey(runtimeID string) string {
	// Sanitize runtimeID into a single path-safe prefix.
	var prefix strings.Builder
	for _, r := range strings.TrimSpace(runtimeID) {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			prefix.WriteRune(r)
		default:
			prefix.WriteByte('-')
		}
	}
	if prefix.Len() == 0 {
		prefix.WriteString("cp")
	}

	// Append 8 random bytes so repeated snapshots never collide across restarts.
	var suffix [8]byte
	_, _ = rand.Read(suffix[:])
	return BuildObjectKey(prefix.String() + "-" + hex.EncodeToString(suffix[:]))
}

// SpecDigest returns a deterministic sha256 content digest for spec, or an
// empty string when spec is nil.
func SpecDigest(spec *forge_sandbox.SandboxSpec) string {
	// Marshal spec deterministically and hash its bytes with SHA-256.
	if spec == nil {
		return ""
	}
	raw, err := spec.MarshalVT()
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:])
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
	if cp.GetOverlayRootRef().GetEmpty() {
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
