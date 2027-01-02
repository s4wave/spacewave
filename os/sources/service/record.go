package os_sources_service

import (
	"context"
	"io/fs"
	"math"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/bucket"
	bucket_lookup "github.com/s4wave/spacewave/db/bucket/lookup"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_block_fs "github.com/s4wave/spacewave/db/unixfs/block/fs"
	"github.com/s4wave/spacewave/db/world"
	world_types "github.com/s4wave/spacewave/db/world/types"
)

// handoffRecordKey builds the disposable child Space World object key storing HandoffRecord.
func handoffRecordKey(handoffID string) string {
	return "os/sources/handoff/" + strings.TrimSpace(handoffID)
}

// storeHandoffRecord writes rec strictly inside the disposable child Space World.
func storeHandoffRecord(ctx context.Context, childEngine world.Engine, rec *HandoffRecord) error {
	// Validate handoff ID and persist the HandoffRecord block + TypeID in one transaction.
	if childEngine == nil || rec == nil || strings.TrimSpace(rec.GetSnapshot().GetHandoffId()) == "" {
		return errors.Wrap(ErrHandoffNotFound, "handoff record requires child engine and handoff_id")
	}
	objKey := handoffRecordKey(rec.GetSnapshot().GetHandoffId())
	cloned := rec.CloneVT()
	return world.ExecTransaction(ctx, childEngine, true, func(ctx context.Context, ws world.WorldState) error {
		_, _, err := world.AccessWorldObject(ctx, ws, objKey, true, func(bcs *block.Cursor) error {
			bcs.SetBlock(cloned, true)
			return nil
		})
		if err != nil {
			return err
		}
		return world_types.SetObjectType(ctx, ws, objKey, HandoffRecordTypeID)
	})
}

// readHandoffRecord loads HandoffRecord for handoffID from childWS.
func readHandoffRecord(ctx context.Context, childWS world.WorldState, handoffID string) (*HandoffRecord, error) {
	// Look up the HandoffRecord object and release its handle before returning.
	if childWS == nil || strings.TrimSpace(handoffID) == "" {
		return nil, errors.Wrap(ErrHandoffNotFound, "child world and handoff_id are required")
	}
	objKey := handoffRecordKey(handoffID)
	obj, exists, err := childWS.GetObject(ctx, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return nil, errors.Wrapf(err, "lookup handoff record %q", objKey)
	}
	if !exists || obj == nil {
		return nil, errors.Wrapf(ErrHandoffNotFound, "handoff %q not found in child space", handoffID)
	}

	// Unmarshal the persisted HandoffRecord root block.
	var decoded *HandoffRecord
	_, _, err = world.AccessObjectState(ctx, obj, false, func(bcs *block.Cursor) error {
		// Unmarshal the HandoffRecord root block and verify its concrete type.
		blk, uerr := bcs.Unmarshal(ctx, func() block.Block { return new(HandoffRecord) })
		if uerr != nil {
			return uerr
		}
		typed, ok := blk.(*HandoffRecord)
		if !ok || typed == nil {
			return errors.Wrap(ErrHandoffNotFound, "unexpected handoff record block type")
		}
		decoded = typed
		return nil
	})
	if err != nil {
		return nil, err
	}
	return decoded, nil
}

// promoteRoleTreeToParent streams a verified immutable UnixFS role tree
// (preserving regular files, directories, symlinks, and POSIX permissions) from
// childWS into targetKey in parentEngine across distinct Space encryption transforms.
func promoteRoleTreeToParent(
	ctx context.Context,
	childWS world.WorldState,
	childUnixFSObjectKey string,
	childUnixFSRootRef string,
	parentEngine world.Engine,
	targetKey string,
	ts time.Time,
) (*block.BlockRef, error) {
	// Resolve the transform-complete ObjectRef from childWS and verify its immutable pin.
	srcObjRef, fallbackRef, err := resolveVerifiedChildRoleObjectRef(ctx, childWS, childUnixFSObjectKey, childUnixFSRootRef)
	if err != nil {
		return nil, err
	}

	// Open a read-only UnixFS handle over srcObjRef (preserving TransformConf + TransformId).
	var promotedRef *block.BlockRef
	err = childWS.AccessWorldState(ctx, srcObjRef, func(srcCS *bucket_lookup.Cursor) error {
		// Build the read-only source UnixFS handle without re-resolving any mutable key.
		treeCS := srcCS.Clone()
		if srcObjRef == nil {
			treeCS.SetRootRef(fallbackRef)
		}
		srcFS := unixfs_block_fs.NewFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, treeCS, nil)
		defer srcFS.Release()
		srcHandle, herr := unixfs.NewFSHandle(srcFS)
		if herr != nil {
			return herr
		}
		defer srcHandle.Release()

		// Copy the entire tree into staged parent storage, which needs no World
		// writer and keeps the blocks until targetKey refers to them.
		stage, serr := parentEngine.StageWorldState(ctx)
		if serr != nil {
			return serr
		}
		defer stage.Release()
		if aerr := stage.AccessWorldState(ctx, nil, func(cs *bucket_lookup.Cursor) error {
			var werr error
			promotedRef, werr = buildPromotedUnixFSTree(ctx, cs, srcHandle, ts)
			return werr
		}); aerr != nil {
			return aerr
		}

		// Anchor promotedRef at targetKey and mark its UnixFS node TypeID.
		return world.ExecTransaction(ctx, parentEngine, true, func(ctx context.Context, pws world.WorldState) error {
			if err := anchorPromotedUnixFSObject(ctx, pws, targetKey, promotedRef); err != nil {
				return err
			}
			return world_types.SetObjectType(ctx, pws, targetKey, unixfs_block.FSNodeTypeID)
		})
	})
	if err != nil {
		return nil, errors.Wrapf(err, "promote %q to parent key %q", childUnixFSRootRef, targetKey)
	}
	return promotedRef, nil
}

// resolveVerifiedChildRoleObjectRef resolves the transform-complete ObjectRef
// for a staged role from childWS via childUnixFSObjectKey (preserving both
// inline TransformConf and BlockRef.TransformId on encrypted child Spaces)
// and verifies its root identity matches childUnixFSRootRef fail-closed.
func resolveVerifiedChildRoleObjectRef(
	ctx context.Context,
	childWS world.WorldState,
	childUnixFSObjectKey string,
	childUnixFSRootRef string,
) (*bucket.ObjectRef, *block.BlockRef, error) {
	// Parse the verified content-addressed identity pin first.
	expectedRef, err := block.UnmarshalBlockRefB58(strings.TrimSpace(childUnixFSRootRef))
	if err != nil || expectedRef == nil || expectedRef.GetEmpty() {
		return nil, nil, errors.Wrapf(ErrPromoteDenied, "invalid staged role UnixFS root ref %q: %v", childUnixFSRootRef, err)
	}
	cleanObjKey := strings.TrimSpace(childUnixFSObjectKey)
	if cleanObjKey == "" {
		return nil, expectedRef, nil
	}

	// Resolve the anchored child Space World object to preserve its encryption transform.
	obj, exists, gerr := childWS.GetObject(ctx, cleanObjKey)
	defer world.ReleaseObjectState(obj)
	if gerr != nil {
		return nil, nil, errors.Wrapf(ErrPromoteDenied, "lookup staged role object %q in child Space: %v", cleanObjKey, gerr)
	}
	if !exists || obj == nil {
		return nil, nil, errors.Wrapf(ErrPromoteDenied, "staged role object %q is missing in child Space", cleanObjKey)
	}
	objRef, _, rerr := obj.GetRootRef(ctx)
	if rerr != nil || objRef == nil || objRef.GetRootRef().GetEmpty() {
		return nil, nil, errors.Wrapf(ErrPromoteDenied, "read root ref for staged role object %q: %v", cleanObjKey, rerr)
	}

	// Verify the anchored child object root still matches the verified pin.
	resolvedObj := objRef.Clone()
	if resolvedObj.GetRootRef().MarshalString() != expectedRef.MarshalString() {
		return nil, nil, errors.Wrapf(
			ErrPromoteDenied,
			"staged role object %q root %q drifted from verified pin %q",
			cleanObjKey,
			resolvedObj.GetRootRef().MarshalString(),
			expectedRef.MarshalString(),
		)
	}
	return resolvedObj, resolvedObj.GetRootRef().CloneVT(), nil
}

// buildPromotedUnixFSTree writes a new immutable UnixFS directory tree in cs
// populated by streaming entries from srcHandle.
func buildPromotedUnixFSTree(
	ctx context.Context,
	cs *bucket_lookup.Cursor,
	srcHandle *unixfs.FSHandle,
	ts time.Time,
) (*block.BlockRef, error) {
	// Initialize an empty root directory block in parent storage.
	btx, bcs := cs.BuildTransaction(nil)
	bcs.SetBlock(unixfs_block.NewFSNode(unixfs_block.NodeType_NodeType_DIRECTORY, 0, nil), true)
	if _, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_DIRECTORY); err != nil {
		return nil, err
	}
	emptyRoot, _, err := btx.Write(ctx, true)
	if err != nil {
		return nil, err
	}

	// Open a writable UnixFS handle over emptyRoot and release handles on exit.
	tree := cs.Clone()
	tree.SetRootRef(emptyRoot)
	wfs := unixfs_block_fs.NewWritableFS(ctx, unixfs_block.NodeType_NodeType_DIRECTORY, tree)
	defer wfs.Release()
	dstHandle, err := unixfs.NewFSHandle(wfs)
	if err != nil {
		return nil, err
	}
	defer dstHandle.Release()

	// Stream all entries from srcHandle, flush dstHandle, and return the new root ref.
	if err := copyUnixFSHandleTree(ctx, srcHandle, dstHandle, ts); err != nil {
		return nil, err
	}
	if err := dstHandle.Sync(ctx); err != nil {
		return nil, err
	}
	return tree.GetRef().GetRootRef().CloneVT(), nil
}

// anchorPromotedUnixFSObject creates or replaces targetKey with rootRef in pws.
func anchorPromotedUnixFSObject(
	ctx context.Context,
	pws world.WorldState,
	targetKey string,
	rootRef *block.BlockRef,
) error {
	// Check whether targetKey already exists and update or create its root reference.
	existing, exists, err := pws.GetObject(ctx, targetKey)
	world.ReleaseObjectState(existing)
	if err != nil {
		return err
	}
	if !exists {
		obj, _, cerr := world.CreateWorldObject(ctx, pws, targetKey, func(bcs *block.Cursor) error {
			bcs.SetRefAtCursor(rootRef.CloneVT(), true)
			return nil
		})
		world.ReleaseObjectState(obj)
		return cerr
	}
	_, _, err = world.AccessWorldObject(ctx, pws, targetKey, true, func(bcs *block.Cursor) error {
		bcs.SetRefAtCursor(rootRef.CloneVT(), true)
		return nil
	})
	return err
}

// copyUnixFSHandleTree recursively streams directories, symlinks, and regular
// files from src into dst preserving POSIX modes without full-file buffering.
func copyUnixFSHandleTree(
	ctx context.Context,
	src *unixfs.FSHandle,
	dst *unixfs.FSHandle,
	ts time.Time,
) error {
	// Enumerate direct children of src and dispatch by UnixFS node type.
	var names []string
	if err := src.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		name := ent.GetName()
		if name != "" && name != "." && name != ".." {
			names = append(names, name)
		}
		return nil
	}); err != nil {
		return err
	}
	for _, name := range names {
		if err := copyUnixFSEntry(ctx, src, dst, name, ts); err != nil {
			return err
		}
	}
	return nil
}

// copyUnixFSEntry copies one named child directory, symlink, or regular file
// from srcDir into dstDir.
func copyUnixFSEntry(
	ctx context.Context,
	srcDir *unixfs.FSHandle,
	dstDir *unixfs.FSHandle,
	name string,
	ts time.Time,
) error {
	// Look up the child handle in srcDir and release it before returning.
	child, err := srcDir.Lookup(ctx, name)
	if err != nil {
		return err
	}
	defer child.Release()
	nodeType, err := child.GetNodeType(ctx)
	if err != nil {
		return err
	}

	// Copy directories, symlinks, and regular files preserving modes and streaming bytes.
	mode := unixfs.NodeTypeToMode(nodeType, 0)
	switch {
	case mode.IsDir():
		perm, perr := child.GetPermissions(ctx)
		if perr != nil || perm == 0 {
			perm = fs.FileMode(0o755)
		}
		dstChild, merr := dstDir.MkdirLookup(ctx, name, perm, ts)
		if merr != nil {
			return merr
		}
		defer dstChild.Release()
		return copyUnixFSHandleTree(ctx, child, dstChild, ts)
	case mode&fs.ModeSymlink != 0:
		targetParts, isAbs, rerr := child.Readlink(ctx, "")
		if rerr != nil {
			return rerr
		}
		return dstDir.Symlink(ctx, false, name, targetParts, isAbs, ts)
	default:
		perm, perr := child.GetPermissions(ctx)
		if perr != nil || perm == 0 {
			perm = fs.FileMode(0o644)
		}
		size, serr := child.GetSize(ctx)
		if serr != nil {
			return serr
		}
		if size > math.MaxInt64 {
			return errors.Errorf("staged file %q size %d exceeds int64 range", name, size)
		}
		fileSize := int64(size)
		rdr := &fsHandleReader{ctx: ctx, handle: child, size: fileSize}
		return dstDir.MknodWithContent(ctx, name, unixfs.NewFSCursorNodeType_File(), fileSize, rdr, perm, ts)
	}
}

// _ is a type assertion.
var _ block.Block = (*HandoffRecord)(nil)
