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

// FsRemove deletes inodes at paths.
func FsRemove(
	ctx context.Context,
	obj world.ObjectState,
	sender peer.ID,
	fsType FSType,
	paths [][]string,
	ts time.Time,
) (rev uint64, sysErr bool, err error) {
	bpaths := unixfs_block.StringSlicesToPaths(paths)
	wOp := NewFsRemoveOp("", fsType, bpaths, ts)
	return obj.ApplyObjectOp(ctx, wOp, sender)
}

// NewFsRemoveOp constructs a new FsRemoveOp block.
// repoRef and worktreeArgs can be empty.
func NewFsRemoveOp(
	objKey string,
	fsType FSType,
	paths []*unixfs_block.FSPath,
	ts time.Time,
) *FsRemoveOp {
	return &FsRemoveOp{
		ObjectKey: objKey,
		FsType:    fsType,
		Paths:     paths,
		Timestamp: unixfs_block.ToTimestamp(ts, true),
	}
}

// Validate checks the op cursorily.
func (o *FsRemoveOp) Validate() error {
	if err := o.GetTimestamp().Validate(false); err != nil {
		return err
	}
	if err := unixfs_block.ValidateRemove(o.GetPaths()); err != nil {
		return err
	}
	if err := o.GetFsType().Validate(true); err != nil {
		return err
	}
	return nil
}

// ApplyWorldOp applies the operation as a world operation.
func (o *FsRemoveOp) ApplyWorldOp(
	ctx context.Context,
	le *logrus.Entry,
	worldHandle world.WorldState,
	sender peer.ID,
) (sysErr bool, err error) {
	// get the fs object
	obj, err := world.MustGetObject(ctx, worldHandle, o.GetObjectKey())
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return false, world.RefuseObjectNotFound(err)
	}

	return o.ApplyWorldObjectOp(ctx, le, obj, sender)
}

// ApplyWorldObjectOp applies the operation to a world object handle.
func (o *FsRemoveOp) ApplyWorldObjectOp(
	ctx context.Context,
	le *logrus.Entry,
	objectHandle world.ObjectState,
	sender peer.ID,
) (sysErr bool, err error) {
	// validate
	err = unixfs_block.ValidateRemove(o.GetPaths())
	if err != nil {
		return false, world.NewOpRefusedError(err)
	}

	_, _, err = world.AccessObjectState(ctx, objectHandle, true, func(bcs *block.Cursor) error {
		switch o.GetFsType() {
		case FSType_FSType_FS_NODE:
			ftree, err := unixfs_block.NewFSTree(ctx, bcs, unixfs_block.NodeType_NodeType_UNKNOWN)
			if err != nil {
				return err
			}
			wr := unixfs_block.NewFSWriter(ftree)
			paths := unixfs_block.PathsToStringSlices(o.GetPaths()...)
			return wr.Remove(ctx, paths, o.GetTimestamp().AsTime())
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

// _ is a type assertion
var _ world.Operation = (*FsRemoveOp)(nil)
