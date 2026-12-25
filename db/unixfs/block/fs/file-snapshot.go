package unixfs_block_fs

import (
	"context"
	"io"

	"github.com/s4wave/spacewave/db/block/file"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// fileSnapshot reads one file node through a block transaction of its own.
type fileSnapshot struct {
	*file.Handle
	// fs owns the block store the handle reads.
	fs *FS
	// cancel ends the reads and detaches the snapshot from fs.
	cancel func()
}

// OpenFileSnapshot opens the content of the file node these ops read. The
// node's blocks are immutable, so a new root for the filesystem does not change
// them.
func (f *FSCursorOps) OpenFileSnapshot(ctx context.Context) (io.ReadSeekCloser, error) {
	// Require a live file cursor before opening its content.
	if f.CheckReleased() {
		return nil, unixfs_errors.ErrReleased
	}
	if !f.GetIsFile() {
		return nil, unixfs_errors.ErrNotFile
	}

	// Build a transaction at the node's reference under fs.rmtx.
	ffs := f.cursor.fs
	rel, err := ffs.rmtx.Lock(ctx, true)
	if err != nil {
		return nil, err
	}
	if ffs.CheckReleased() {
		rel()
		return nil, unixfs_errors.ErrReleased
	}
	_, bcs := ffs.bls.BuildTransactionAtRef(nil, f.GetNodeRef())
	rel()

	// End the snapshot's reads with the caller or the filesystem.
	readCtx, readCancel := context.WithCancel(ctx)
	detach := context.AfterFunc(ffs.ctx, readCancel)
	snap := &fileSnapshot{fs: ffs, cancel: func() {
		detach()
		readCancel()
	}}

	// Read the node without fs.rmtx and open its content.
	ftree, err := unixfs_block.NewFSTree(readCtx, bcs, f.GetNodeType())
	if err == nil {
		snap.Handle, err = ftree.BuildFileHandle(readCtx)
	}
	if err != nil {
		snap.cancel()
		return nil, snap.readError(err)
	}
	return snap, nil
}

// Read reads the next bytes of the snapshot.
func (s *fileSnapshot) Read(p []byte) (int, error) {
	n, err := s.Handle.Read(p)
	return n, s.readError(err)
}

// Close ends the snapshot's reads.
func (s *fileSnapshot) Close() error {
	s.cancel()
	return s.Handle.Close()
}

// readError reports a read that failed because the filesystem was released.
func (s *fileSnapshot) readError(err error) error {
	if err != nil && err != io.EOF && s.fs.CheckReleased() {
		return unixfs_errors.ErrReleased
	}
	return err
}

// _ is a type assertion
var _ unixfs.FileSnapshotter = (*FSCursorOps)(nil)
