package unixfs_world

import (
	"context"
	"io"
	"io/fs"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/block/blob"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// FsMknodWithContent creates a file with content atomically.
// Phase 1: pre-builds the blob through a stage on ws.
// Phase 2: creates the file entry and writes the blob in a single commit.
// The stage holds the blob until the op adopts it. An empty file builds no
// blob: its op carries an empty content reference.
func FsMknodWithContent(
	ctx context.Context,
	ws world.WorldState,
	obj world.ObjectState,
	sender peer.ID,
	fsType FSType,
	path []string,
	nodeType unixfs.FSCursorNodeType,
	dataLen int64,
	rdr io.Reader,
	permissions fs.FileMode,
	ts time.Time,
) (rev uint64, sysErr bool, err error) {
	// An empty file needs no blob, so it skips straight to the op.
	fpath := unixfs_block.NewFSPath(path, false)
	tType := unixfs_block.FSCursorNodeTypeToNodeType(nodeType)
	if dataLen == 0 {
		wOp := NewFsMknodWithContentOp("", fsType, fpath, tType, permissions, ts, nil)
		return obj.ApplyObjectOp(ctx, wOp, sender)
	}

	// Phase 1: build the blob through a stage held until the op adopts it.
	stage, err := ws.StageWorldState(ctx)
	if err != nil {
		return 0, true, err
	}
	defer stage.Release()
	blbObjRef, err := world.AccessObject(
		ctx,
		stage.AccessWorldState,
		nil,
		func(bcs *block.Cursor) error {
			bcs.SetRefAtCursor(nil, true)
			_, err := blob.BuildBlob(ctx, dataLen, rdr, bcs, nil)
			return err
		},
	)
	if err != nil {
		return 0, true, err
	}

	// Phase 2: create file entry + write blob content in a single commit.
	wOp := NewFsMknodWithContentOp("", fsType, fpath, tType, permissions, ts, blbObjRef.GetRootRef())
	return obj.ApplyObjectOp(ctx, wOp, sender)
}

// NewFsMknodWithContentOp constructs a new FsMknodWithContentOp block.
func NewFsMknodWithContentOp(
	objKey string,
	fsType FSType,
	path *unixfs_block.FSPath,
	nodeType unixfs_block.NodeType,
	permissions fs.FileMode,
	ts time.Time,
	blbRef *block.BlockRef,
) *FsMknodWithContentOp {
	return &FsMknodWithContentOp{
		ObjectKey:   objKey,
		FsType:      fsType,
		Path:        path,
		NodeType:    nodeType,
		Timestamp:   unixfs_block.ToTimestamp(ts, true),
		Permissions: uint32(permissions.Perm()),
		BlobRef:     blbRef,
	}
}

// Validate checks the op cursorily.
func (o *FsMknodWithContentOp) Validate() error {
	// Validate the file path, timestamp, filesystem type, and content
	// reference, which is empty for an empty file.
	if err := o.GetPath().Validate(false, false); err != nil {
		return err
	}
	if err := o.GetNodeType().Validate(false); err != nil {
		return err
	}
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}
	if err := o.GetFsType().Validate(true); err != nil {
		return err
	}
	if err := o.GetBlobRef().Validate(true); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *FsMknodWithContentOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	obj, err := world.MustGetObject(ctx, worldHandle, o.GetObjectKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return false, world.RefuseObjectNotFound(err)
	}
	return o.ApplyWorldObjectOp(ctx, le, obj, sender)
}

// ApplyWorldObjectOp applies the operation to a world object handle.
func (o *FsMknodWithContentOp) ApplyWorldObjectOp(
	ctx context.Context,
	le *logrus.Entry,
	objectHandle world.ObjectState,
	sender peer.ID,
) (sysErr bool, err error) {
	if err := o.Validate(); err != nil {
		return false, world.NewOpRefusedError(err)
	}

	_, _, err = world.AccessObjectState(ctx, objectHandle, true, func(bcs *block.Cursor) error {
		switch o.GetFsType() {
		case FSType_FSType_FS_NODE:
			ftree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_UNKNOWN)
			if err != nil {
				return err
			}

			return ftree.MknodWithContent(
				ctx,
				o.GetPath().GetNodes(),
				o.GetNodeType(),
				fs.FileMode(o.GetPermissions()),
				o.GetTimestamp(),
				o.GetBlobRef(),
			)
		case FSType_FSType_FS_OBJECT:
			return world.NewOpRefusedError(ErrFSObjectUnsupported)
		case FSType_FSType_FS_HOST_VOLUME:
			return world.NewOpRefusedError(unixfs_block.ErrCannotModifyHostVolume)
		default:
			return world.NewOpRefusedError(errors.Wrap(ErrInvalidFSType, o.GetFsType().String()))
		}
	})
	return false, fsRefusal(err)
}

// GetPayloadRefs returns the file content blob, or none for an empty file.
func (o *FsMknodWithContentOp) GetPayloadRefs() []*block.BlockRef {
	if o.GetBlobRef().GetEmpty() {
		return nil
	}
	return []*block.BlockRef{o.GetBlobRef()}
}

// PayloadRefsVersion identifies what GetPayloadRefs returns.
func (o *FsMknodWithContentOp) PayloadRefsVersion() uint32 {
	return 1
}

// _ is a type assertion
var _ world.PayloadOperation = (*FsMknodWithContentOp)(nil)
