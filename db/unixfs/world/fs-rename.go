package unixfs_world

import (
	"context"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	"github.com/s4wave/spacewave/db/world"
	"github.com/s4wave/spacewave/net/peer"
	"github.com/sirupsen/logrus"
)

// FsRename renames an inode from one location to another.
// see the FsRename object for details on which fields can be empty.
// NOTE: FsRename uses a World Op to enable efficient cross-fs renames.
func FsRename(
	ctx context.Context,
	ws world.WorldState,
	sender peer.ID,
	objKey string, fsType FSType,
	srcPath, destPath []string,
	ts time.Time,
) (rev uint64, sysErr bool, err error) {
	// perform the fs rename operation
	bpaths := unixfs_block.StringSlicesToPaths([][]string{srcPath, destPath})
	wOp := NewFsRenameOp(objKey, fsType, bpaths[0], bpaths[1], ts)

	// NOTE: FsRename must return the object rev, not the world rev here.
	_, sysErr, err = ws.ApplyWorldOp(ctx, wOp, sender)
	if err != nil {
		return 0, sysErr, err
	}
	obj, err := world.MustGetObject(ctx, ws, objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return 0, false, err
	}
	_, rev, err = obj.GetRootRef(ctx)
	if err != nil {
		return 0, false, err
	}
	return rev, false, nil
}

// NewFsRenameOp constructs a new FsRenameOp block.
func NewFsRenameOp(
	objKey string,
	fsType FSType,
	srcPath, destPath *unixfs_block.FSPath,
	ts time.Time,
) *FsRenameOp {
	return &FsRenameOp{
		ObjectKey: objKey,
		FsType:    fsType,
		SrcPath:   srcPath,
		DestPath:  destPath,
		Timestamp: unixfs_block.ToTimestamp(ts, true),
	}
}

// Validate checks the op cursorily.
func (o *FsRenameOp) Validate() error {
	// Validate the rename timestamp, paths, object key, and filesystem type.
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}
	if err := unixfs_block.ValidateRename(o.GetSrcPath(), o.GetDestPath()); err != nil {
		return err
	}
	if o.GetObjectKey() == "" {
		return world.ErrEmptyObjectKey
	}
	if err := o.GetFsType().Validate(true); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *FsRenameOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// get the src fs object
	fsObj, err := world.MustGetObject(ctx, worldHandle, o.GetObjectKey())
	defer world.ReleaseObjectState(fsObj)
	if err != nil {
		return false, world.RefuseObjectNotFound(err)
	}

	// TODO: check mountpoints to ensure the rename is within one fs,
	// rather than a cross-fs copy.
	return o.ApplyWorldObjectOp(ctx, le, fsObj, sender)
}

// ApplyWorldObjectOp applies the operation to a world object handle.
func (o *FsRenameOp) ApplyWorldObjectOp(
	ctx context.Context,
	le *logrus.Entry,
	objectHandle world.ObjectState,
	sender peer.ID,
) (sysErr bool, err error) {
	// validate
	err = unixfs_block.ValidateRename(o.GetSrcPath(), o.GetDestPath())
	if err != nil {
		return false, world.NewOpRefusedError(err)
	}

	// Rename the inode through the World object filesystem transaction.
	ts := o.GetTimestamp().AsTime()
	_, _, err = world.AccessObjectState(ctx, objectHandle, true, func(bcs *block.Cursor) error {
		srcFsType := o.GetFsType()
		switch srcFsType {
		case FSType_FSType_FS_NODE:
			ftree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_UNKNOWN)
			if err != nil {
				return err
			}
			wr := unixfs_block.NewFSWriter(ftree)
			paths := unixfs_block.PathsToStringSlices(o.GetSrcPath(), o.GetDestPath())
			return wr.Rename(ctx, paths[0], paths[1], ts)
		case FSType_FSType_FS_OBJECT:
			return world.NewOpRefusedError(ErrFSObjectUnsupported)
		case FSType_FSType_FS_HOST_VOLUME:
			return world.NewOpRefusedError(unixfs_block.ErrCannotModifyHostVolume)
		default:
			return world.NewOpRefusedError(errors.Wrap(ErrInvalidFSType, srcFsType.String()))
		}
	})
	return false, fsRefusal(err)
}
