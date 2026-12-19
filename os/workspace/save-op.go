package os_workspace

import (
	"context"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// WorldTypes lists the os/workspace block and World operation types registered
// in the Space World schema.
var WorldTypes = slices.Concat(WorkspaceTypes, AuthoringTypes)

// NewSaveWorkspaceOp constructs a SaveWorkspaceOp with optimistic revision
// checking.
func NewSaveWorkspaceOp(
	objectKey string,
	expectedRevision uint64,
	ws *SkiffOSWorkspace,
	ts time.Time,
) *SaveWorkspaceOp {
	return &SaveWorkspaceOp{
		ObjectKey:        objectKey,
		ExpectedRevision: expectedRevision,
		Workspace:        ws.CloneVT(),
		Timestamp:        timestamppb.New(ts),
	}
}

// Validate checks the operation key, timestamp, revision increment, and
// workspace payload.
func (o *SaveWorkspaceOp) Validate() error {
	// Require a valid, clean object key and timestamp.
	if err := validateWorkspaceObjectKey(o.GetObjectKey()); err != nil {
		return err
	}
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}

	// Require a valid workspace whose draft_revision advances expected_revision by one.
	ws := o.GetWorkspace()
	if ws == nil || ws.SizeVT() == 0 {
		return errors.New("workspace: payload is required")
	}
	if err := ws.Validate(); err != nil {
		return err
	}
	wantRev := o.GetExpectedRevision() + 1
	if ws.GetDraftRevision() != wantRev {
		return errors.Errorf("workspace: draft_revision %d must equal expected_revision+1 (%d)", ws.GetDraftRevision(), wantRev)
	}
	return nil
}

// ApplyWorldOp creates or updates the os/workspace object when the current
// stored draft_revision matches expected_revision.
func (o *SaveWorkspaceOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	ws world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// Validate the save intent before reading or mutating the World.
	if err := o.Validate(); err != nil {
		return false, world.NewOpRefusedError(err)
	}

	// Refuse to overwrite an existing World object whose recorded type is not os/workspace.
	objKey := o.GetObjectKey()
	objState, objExists, err := ws.GetObject(ctx, objKey)
	world.ReleaseObjectState(objState)
	if err != nil {
		return false, err
	}
	if objExists {
		objType, terr := world_types.GetObjectType(ctx, ws, objKey)
		if terr != nil {
			return false, terr
		}
		if objType != SkiffOSWorkspaceTypeID {
			return false, world.NewOpRefusedError(errors.Wrapf(
				ErrWrongObjectType,
				"object %s has type %q, want %q",
				objKey,
				objType,
				SkiffOSWorkspaceTypeID,
			))
		}
	}

	// Inspect the current stored workspace revision to enforce optimistic concurrency.
	existing, exists, err := ReadWorkspace(ctx, ws, objKey)
	if err != nil {
		err = world.RefuseDecodeError(err)
		return !world.IsOpRefusedError(err), err
	}
	var currentRev uint64
	if exists {
		currentRev = existing.GetDraftRevision()
	}
	if currentRev != o.GetExpectedRevision() {
		return false, world.NewOpRefusedError(errors.Wrapf(
			ErrRevisionConflict,
			"object %s expected revision %d, actual %d",
			objKey,
			o.GetExpectedRevision(),
			currentRev,
		))
	}

	// Write the workspace snapshot with sorted fragments, drafts, and canonical base_revision_digest.
	next := o.GetWorkspace().CloneVT()
	next.OverrideFragments = sortedOverrideFragments(next.GetOverrideFragments())
	if len(next.GetSystemSources().GetPreservedDrafts()) > 0 {
		next.SystemSources.PreservedDrafts = sortedPreservedDrafts(next.SystemSources.GetPreservedDrafts())
	}
	next.BaseRevisionDigest = next.CanonicalDigest()
	_, _, err = world.AccessWorldObject(
		ctx,
		ws,
		objKey,
		true,
		func(bcs *block.Cursor) error {
			bcs.SetBlock(next, true)
			return nil
		},
	)
	if err != nil {
		return false, err
	}

	// Mark the object with the os/workspace type ID.
	if err := world_types.SetObjectType(ctx, ws, objKey, SkiffOSWorkspaceTypeID); err != nil {
		return false, err
	}
	return false, nil
}

// ReadWorkspace reads and decodes the SkiffOSWorkspace stored at objectKey.
// It returns (nil, false, nil) when the object does not exist.
func ReadWorkspace(
	ctx context.Context,
	ws world.WorldState,
	objectKey string,
) (*SkiffOSWorkspace, bool, error) {
	// Look up the World object and release its handle before returning.
	objState, exists, err := ws.GetObject(ctx, objectKey)
	defer world.ReleaseObjectState(objState)
	if err != nil {
		return nil, false, err
	}
	if !exists || objState == nil {
		return nil, false, nil
	}

	// Decode the root block into SkiffOSWorkspace.
	var decoded *SkiffOSWorkspace
	_, _, err = world.AccessObjectState(ctx, objState, false, func(bcs *block.Cursor) error {
		// Unmarshal the workspace root block and verify its type.
		blk, uerr := bcs.Unmarshal(ctx, func() block.Block { return new(SkiffOSWorkspace) })
		if uerr != nil {
			return uerr
		}
		if blk == nil {
			return nil
		}
		typed, ok := blk.(*SkiffOSWorkspace)
		if !ok {
			return errors.New("workspace: unexpected root block type")
		}
		decoded = typed
		return nil
	})
	if err != nil {
		return nil, false, err
	}
	if decoded == nil {
		return nil, false, nil
	}
	return decoded, true, nil
}

// validateWorkspaceObjectKey checks that key is non-empty, normalized, and
// free of path traversal segments or control characters.
func validateWorkspaceObjectKey(key string) error {
	// Reject empty keys, leading/trailing whitespace, or leading slashes.
	if key == "" {
		return world.ErrEmptyObjectKey
	}
	if strings.TrimSpace(key) != key || strings.HasPrefix(key, "/") || strings.HasSuffix(key, "/") {
		return errors.Wrapf(ErrInvalidObjectKey, "key %q must not have leading/trailing spaces or slashes", key)
	}
	for i := range len(key) {
		if key[i] < 0x20 || key[i] == 0x7f || key[i] == '\\' {
			return errors.Wrapf(ErrInvalidObjectKey, "key %q contains invalid control or backslash character", key)
		}
	}

	// Reject dot or parent traversal segments.
	clean := path.Clean(key)
	if clean != key || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
		return errors.Wrapf(ErrInvalidObjectKey, "key %q is not a clean object key", key)
	}
	return nil
}

// _ is a type assertion.
var _ world.Operation = (*SaveWorkspaceOp)(nil)
