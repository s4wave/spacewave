package os_build

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
)

// ChildSpace owns one isolated build World and enforces ChildSpacePolicy at
// every cross-Space boundary.
type ChildSpace struct {
	// Policy holds the explicit least-privilege grants for this child Space.
	Policy *ChildSpacePolicy
	// Engine commits World operations inside the isolated child Space.
	Engine world.Engine
	// WorldState reads and watches the isolated child Space World.
	WorldState world.WorldState
	// Sender is the authenticated peer ID submitting child Space operations.
	Sender peer.ID
}

// NewChildSpace constructs an isolated child Space boundary after validating
// its required handles and policy.
func NewChildSpace(
	policy *ChildSpacePolicy,
	engine world.Engine,
	ws world.WorldState,
	sender peer.ID,
) (*ChildSpace, error) {
	if policy == nil || strings.TrimSpace(policy.ChildSpaceID) == "" {
		return nil, errors.Wrap(ErrGrantRequired, "child space policy with child space ID is required")
	}
	if engine == nil || ws == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "child space engine and world state are required")
	}
	return &ChildSpace{
		Policy:     policy,
		Engine:     engine,
		WorldState: ws,
		Sender:     sender,
	}, nil
}

// MaterializePinnedInputs copies only explicitly granted immutable UnixFS input
// trees from parentWS into the isolated child Space under os-build/input/<name>.
func (c *ChildSpace) MaterializePinnedInputs(
	ctx context.Context,
	parentWS world.WorldState,
	inputs []PinnedInput,
	ts time.Time,
) (map[string]*block.BlockRef, error) {
	// Validate inputs and authorize every source key before touching storage.
	if parentWS == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "parent world state is nil")
	}
	for _, in := range inputs {
		if err := c.Policy.AuthorizeRead(in.SourceKey); err != nil {
			return nil, err
		}
	}

	// Copy each granted UnixFS tree across Spaces without exposing parent writes.
	materialized := make(map[string]*block.BlockRef, len(inputs))
	for _, in := range inputs {
		childKey := "os-build/input/" + in.Name
		rootRef, err := resolveParentTreeRef(ctx, parentWS, in)
		if err != nil {
			return nil, errors.Wrapf(err, "resolve parent input %q (%s)", in.Name, in.SourceKey)
		}
		childRef, err := copyUnixFSTreeBetweenWorlds(ctx, parentWS, rootRef, c.Engine, childKey, ts, symlinkPolicyForPinnedInput(in.Name))
		if err != nil {
			return nil, errors.Wrapf(err, "materialize input %q into child space", in.Name)
		}
		materialized[in.Name] = childRef
	}
	return materialized, nil
}

// PromoteVerifiedOutputs copies one verified immutable output tree from the
// child Space into parentEngine under parentObjectKey. Refuses promotion unless
// snapshot reached PhaseSucceeded with verified readable outputs and an
// explicit parent promote grant.
func (c *ChildSpace) PromoteVerifiedOutputs(
	ctx context.Context,
	parentEngine world.Engine,
	snapshot *RunSnapshot,
	artifactName string,
	parentObjectKey string,
	ts time.Time,
) (*block.BlockRef, error) {
	// Enforce terminal truth and explicit parent promotion grant before copying.
	if parentEngine == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "parent engine is nil")
	}
	if snapshot == nil || snapshot.Phase != PhaseSucceeded || !snapshot.OutputsVerified {
		return nil, errors.Wrap(ErrBuildFailed, "cannot promote outputs before verified terminal success")
	}
	if err := c.Policy.AuthorizePromote(parentObjectKey); err != nil {
		return nil, err
	}

	// Locate the verified output BlockRef deterministically, preferring the handoff
	// step for role:* artifacts and PrimaryOutputStep for board outputs.
	childRef := selectVerifiedOutputRef(snapshot, artifactName)
	if childRef == nil {
		return nil, errors.Wrapf(ErrOutputIncomplete, "verified output %q not found in run %s", artifactName, snapshot.RunID)
	}
	return copyUnixFSTreeBetweenWorlds(ctx, c.WorldState, childRef, parentEngine, parentObjectKey, ts, symlinkPolicyForArtifact(artifactName))
}

// selectVerifiedOutputRef chooses the authoritative non-empty OutputRef for
// artifactName in deterministic priority order instead of Go map iteration order.
func selectVerifiedOutputRef(snapshot *RunSnapshot, artifactName string) *block.BlockRef {
	// Return nil when no tasks are present on snapshot.
	if snapshot == nil || len(snapshot.Tasks) == 0 {
		return nil
	}

	// Prefer the verified sources-handoff task for role:* artifacts.
	if strings.HasPrefix(artifactName, "role:") {
		if ref := lookupTaskOutputRef(snapshot, "sources-handoff", artifactName); !ref.GetEmpty() {
			return ref
		}
	}

	// Prefer the frozen plan's PrimaryOutputStep, then assemble and sources-handoff.
	for _, preferred := range []string{snapshot.PrimaryOutputStep, "assemble", "sources-handoff"} {
		if ref := lookupTaskOutputRef(snapshot, preferred, artifactName); !ref.GetEmpty() {
			return ref
		}
	}

	// Fall back to remaining task names in deterministic sorted order.
	names := make([]string, 0, len(snapshot.Tasks))
	for name := range snapshot.Tasks {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if ref := lookupTaskOutputRef(snapshot, name, artifactName); !ref.GetEmpty() {
			return ref
		}
	}
	return nil
}

// lookupTaskOutputRef returns the non-empty OutputRef named artifactName on stepName.
func lookupTaskOutputRef(snapshot *RunSnapshot, stepName, artifactName string) *block.BlockRef {
	// Return nil when stepName is empty or lacks a non-empty artifactName output.
	if stepName == "" {
		return nil
	}
	tsSnap := snapshot.Tasks[stepName]
	if tsSnap == nil {
		return nil
	}
	if ref, ok := tsSnap.OutputRefs[artifactName]; ok && !ref.GetEmpty() {
		return ref
	}
	return nil
}

// resolveParentTreeRef returns the pinned RootRef on in or looks up in.SourceKey
// in parentWS when RootRef is omitted.
func resolveParentTreeRef(ctx context.Context, parentWS world.WorldState, in PinnedInput) (*block.BlockRef, error) {
	// Use the explicit pinned RootRef when provided by the BuildSpec.
	if in.RootRef != nil && !in.RootRef.GetEmpty() {
		return in.RootRef, nil
	}

	// Otherwise resolve in.SourceKey from parentWS and validate its root reference.
	obj, err := world.MustGetObject(ctx, parentWS, in.SourceKey)
	if err != nil {
		return nil, err
	}
	defer world.ReleaseObjectState(obj)
	objRef, _, err := obj.GetRootRef(ctx)
	if err != nil {
		return nil, err
	}
	ref := objRef.GetRootRef()
	if ref == nil || ref.GetEmpty() {
		return nil, errors.Wrapf(ErrOutputUnreadable, "parent object %q has empty root ref", in.SourceKey)
	}
	return ref, nil
}

// CopyUnixFSTreeBetweenWorlds streams a verified UnixFS directory tree from
// srcWS at srcRoot into dstEngine under dstKey using strict relative symlink
// validation so isolated Spaces can share verified immutable trees safely.
func CopyUnixFSTreeBetweenWorlds(
	ctx context.Context,
	srcWS world.WorldState,
	srcRoot *block.BlockRef,
	dstEngine world.Engine,
	dstKey string,
	ts time.Time,
) (*block.BlockRef, error) {
	return copyUnixFSTreeBetweenWorlds(ctx, srcWS, srcRoot, dstEngine, dstKey, ts, symlinkPolicyStrictRelative)
}

// CopyBlockOutputBetweenWorlds copies a scalar output block (such as pkg.log
// or manifest.json) from srcWS at srcRef into dstEngine and returns the stored
// BlockRef in dstEngine.
func CopyBlockOutputBetweenWorlds(
	ctx context.Context,
	srcWS world.WorldState,
	srcRef *block.BlockRef,
	dstEngine world.Engine,
) (*block.BlockRef, error) {
	// Read raw block bytes from srcWS before opening a write access on dstEngine.
	data, err := ReadBlockOutput(ctx, srcWS, srcRef)
	if err != nil {
		return nil, err
	}
	if dstEngine == nil {
		return nil, errors.Wrap(ErrInvalidSpec, "destination world engine is required")
	}

	// Store the raw bytes in dstEngine's block store and return its BlockRef.
	var dstRef *block.BlockRef
	err = world.ExecTransaction(ctx, dstEngine, true, func(ctx context.Context, ws world.WorldState) error {
		return ws.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			ref, _, putErr := cs.PutBlock(ctx, data, nil)
			if putErr != nil {
				return putErr
			}
			dstRef = ref
			return nil
		})
	})
	if err != nil {
		return nil, errors.Wrap(err, "store copied scalar output block")
	}
	return dstRef, nil
}

// copyUnixFSTreeBetweenWorlds streams a UnixFS directory tree from srcWS at
// srcRoot into dstEngine under dstKey so isolated Spaces with distinct
// encryption transforms can exchange immutable trees safely.
func copyUnixFSTreeBetweenWorlds(
	ctx context.Context,
	srcWS world.WorldState,
	srcRoot *block.BlockRef,
	dstEngine world.Engine,
	dstKey string,
	ts time.Time,
	policy symlinkPolicy,
) (*block.BlockRef, error) {
	// Open a read-only UnixFS cursor on the source tree and stream it into dstEngine.
	var dstRoot *block.BlockRef
	err := srcWS.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
		// Open the read-only UnixFS handle for srcRoot.
		srcCs := cs.Clone()
		srcCs.SetRootRef(srcRoot)
		srcFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, srcCs, nil)
		defer srcFS.Release()
		handle, err := unixfs.NewFSHandle(srcFS)
		if err != nil {
			return err
		}
		defer handle.Release()

		// Stream the source UnixFS tree into dstEngine under the requested symlink policy.
		var copyErr error
		dstRoot, copyErr = storeUnixFSHandleAsWorldObjectWithPolicy(ctx, dstEngine, dstKey, handle, ts, policy)
		return copyErr
	})
	if err != nil {
		return nil, err
	}
	return dstRoot, nil
}
