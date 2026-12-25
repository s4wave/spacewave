package resource_unixfs

import (
	"context"
	"io"
	"io/fs"
	"slices"
	"strings"
	"time"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
)

type uploadTreeFile struct {
	strm      s4wave_unixfs.SRPCFSHandleResourceService_UploadTreeStream
	state     *uploadTreeState
	name      string
	remaining int64
	buf       []byte
}

type uploadTreeState struct {
	b    *unixfs_world.BatchFSWriter
	dirs map[string]struct{}
	resp s4wave_unixfs.HandleUploadTreeWritten
	// ordered is set when any message asked for an ordered commit.
	ordered bool
}

// UploadTree uploads a directory tree relative to this handle.
// A World root publishes the tree in one commit. A detached root publishes
// each complete file separately. A cancelled batch keeps files and directories
// already published.
func (r *FSHandleResource) UploadTree(
	strm s4wave_unixfs.SRPCFSHandleResourceService_UploadTreeStream,
) (_ *s4wave_unixfs.HandleUploadTreeResponse, rerr error) {
	// Check the resource's access before reading entries from the client.
	ctx := strm.Context()
	if r.readOnly {
		return nil, unixfs_errors.ErrReadOnly
	}
	if r.ws == nil || r.objKey == "" {
		return r.uploadDetachedTree(strm)
	}

	// Require a directory handle.
	if err := r.requireDirectory(ctx); err != nil {
		return nil, err
	}

	// Start the batch and record an abort when it does not commit.
	state := &uploadTreeState{
		b:    unixfs_world.NewBatchFSWriter(r.ws, r.objKey, r.fsType, ""),
		dirs: make(map[string]struct{}),
	}
	committed := false
	defer func() {
		if !committed {
			recordUploadMetric(ctx, UploadMetric{Stage: "abort-cleanup"})
		}
	}()
	defer state.b.Release()

	// Ingest the stream into the batch.
	for {
		msg, err := strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if err := r.handleUploadTreeMessage(ctx, strm, state, msg); err != nil {
			return nil, err
		}
	}

	// Blob ingestion can overlap, but the commit, handle wait, and change
	// broadcast run under writeMtx so this root republication serializes against
	// every other writer on this resource tree. The handle barrier additionally
	// keeps reads on the prior generation from overlapping publication. Commit
	// re-reads the current root and merges onto it, and publishes only onto the
	// revision it read, so a change committed first through this or another
	// resource is preserved instead of lost.
	releaseTree, err := r.lockTree(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseTree()
	if err := r.publishBatchLocked(ctx, state.b, state.ordered); err != nil {
		var conflict *unixfs_world.FileConflictError
		if errors.As(err, &conflict) {
			return r.uploadTreeConflict(conflict)
		}
		return nil, err
	}
	committed = true

	// Report the versions the commit gave the files that asked for them. An
	// error here follows a commit the watchers already saw.
	versions, err := state.b.Versions(ctx)
	if err != nil {
		return nil, err
	}
	for _, v := range versions {
		version, err := v.Version.MarshalKey()
		if err != nil {
			return nil, err
		}
		state.resp.Versions = append(state.resp.Versions, &s4wave_unixfs.HandleUploadTreeFileVersion{
			Path:    strings.Join(v.Path[len(r.path):], "/"),
			Version: version,
		})
	}
	return &s4wave_unixfs.HandleUploadTreeResponse{
		Result: &s4wave_unixfs.HandleUploadTreeResponse_Written{Written: &state.resp},
	}, nil
}

// lockTree takes the write and read barriers of the resource tree, in that
// order. It returns context.Canceled if the call ends first.
func (r *FSHandleResource) lockTree(ctx context.Context) (func(), error) {
	// Take the write barrier first, as every holder of both does.
	releaseWrite, err := r.writeMtx.Lock(ctx)
	if err != nil {
		return nil, err
	}

	// Wait for the reads in progress to finish.
	releaseHandles, err := r.handleMtx.Lock(ctx, true)
	if err != nil {
		releaseWrite()
		return nil, err
	}
	return func() {
		releaseHandles()
		releaseWrite()
	}, nil
}

// publishBatchLocked commits b onto the current root, moves every handle in the
// resource tree to the root storage holds and notifies watchers. The caller
// holds the barriers lockTree takes.
func (r *FSHandleResource) publishBatchLocked(ctx context.Context, b *unixfs_world.BatchFSWriter, ordered bool) error {
	// Commit buffered file writes first, so no buffered write lands on the
	// root between the read and the publish below. WriteAt holds writeMtx,
	// so no writer buffers more writes.
	if err := r.handle.Sync(ctx); err != nil {
		return err
	}

	// Commit the batch onto the current root.
	recordUploadMetric(ctx, UploadMetric{Stage: "commit-start"})
	commitCtx := ctx
	if ordered {
		commitCtx = world.WithOrderedCommit(ctx)
	}
	commitErr := b.Commit(commitCtx)
	if commitErr == nil {
		recordUploadMetric(ctx, UploadMetric{Stage: "commit-complete"})
	}

	// Move every handle in the resource tree to the root storage holds,
	// whether the commit published it, refused onto another writer's, or
	// failed, so a read after any answer sees what storage holds.
	recordUploadMetric(ctx, UploadMetric{Stage: "reload-start"})
	if err := r.awaitStorageLocked(ctx); err != nil {
		return err
	}
	recordUploadMetric(ctx, UploadMetric{Stage: "reload-complete"})
	if commitErr != nil {
		return commitErr
	}

	// Notify watchers of the new root.
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) { broadcast() })
	recordUploadMetric(ctx, UploadMetric{Stage: "broadcast"})
	return nil
}

// uploadTreeConflict answers an UploadTree whose commit found a file other than
// the one a file start expected, reporting the path relative to this handle.
func (r *FSHandleResource) uploadTreeConflict(conflict *unixfs_world.FileConflictError) (*s4wave_unixfs.HandleUploadTreeResponse, error) {
	var version []byte
	if conflict.Version != nil {
		var err error
		if version, err = conflict.Version.MarshalKey(); err != nil {
			return nil, err
		}
	}
	return newUploadTreeConflict(strings.Join(conflict.Path[len(r.path):], "/"), version), nil
}

// newUploadTreeConflict answers a stale upload with the path and current version.
func newUploadTreeConflict(path string, version []byte) *s4wave_unixfs.HandleUploadTreeResponse {
	return &s4wave_unixfs.HandleUploadTreeResponse{
		Result: &s4wave_unixfs.HandleUploadTreeResponse_Conflict{
			Conflict: &s4wave_unixfs.HandleUploadTreeConflict{Path: path, Version: version},
		},
	}
}

// expectUploadTreeFile records what a file start requires its path to hold
// when the batch commits: the version the file start specifies, nothing when
// the file start specifies neither a version nor overwrite, and anything when
// the file start asks to overwrite.
func expectUploadTreeFile(
	b *unixfs_world.BatchFSWriter,
	parentPath []string,
	name string,
	start *s4wave_unixfs.HandleUploadTreeFileStart,
) error {
	switch expect := start.GetExpect().(type) {
	case *s4wave_unixfs.HandleUploadTreeFileStart_Overwrite:
		if !expect.Overwrite {
			return errors.New("file overwrite must be true when set")
		}
		return nil
	case *s4wave_unixfs.HandleUploadTreeFileStart_Version:
		version := &block.BlockRef{}
		if err := version.UnmarshalVT(expect.Version); err != nil {
			return errors.Wrap(err, "file version")
		}
		if err := version.Validate(false); err != nil {
			return errors.Wrap(err, "file version")
		}
		return b.ExpectFile(parentPath, name, version)
	default:
		return b.ExpectMissing(parentPath, name)
	}
}

// handleUploadTreeMessage handles one UploadTree stream message.
func (r *FSHandleResource) handleUploadTreeMessage(
	ctx context.Context,
	strm s4wave_unixfs.SRPCFSHandleResourceService_UploadTreeStream,
	state *uploadTreeState,
	msg *s4wave_unixfs.HandleUploadTreeRequest,
) error {
	state.ordered = state.ordered || msg.GetOrderedCommit()
	if dir := msg.GetDirectory(); dir != nil {
		recordUploadMetric(ctx, UploadMetric{Stage: "receive-directory"})
		parts, err := parseUploadTreePath(dir.GetPath())
		if err != nil {
			return err
		}
		if len(parts) == 0 {
			return errors.New("directory path is required")
		}
		if err := r.ensureUploadTreeParents(ctx, state, parts[:len(parts)-1]); err != nil {
			return err
		}
		if dir.GetExpectMissing() {
			parentPath := slices.Concat(r.path, parts[:len(parts)-1])
			if err := state.b.ExpectMissing(parentPath, parts[len(parts)-1]); err != nil {
				return err
			}
		}
		if err := r.addUploadTreeDir(
			ctx,
			state,
			slices.Concat(r.path, parts),
			fs.FileMode(dir.GetMode()),
		); err != nil {
			return err
		}
		state.resp.DirectoriesWritten++
		return nil
	}

	if fileStart := msg.GetFileStart(); fileStart != nil {
		recordUploadMetric(ctx, UploadMetric{Stage: "receive-file-start"})
		parts, err := parseUploadTreePath(fileStart.GetPath())
		if err != nil {
			return err
		}
		if len(parts) == 0 {
			return errors.New("file path is required")
		}
		if fileStart.GetTotalSize() < 0 {
			return errors.New("file total_size must be non-negative")
		}

		parentPath := slices.Concat(r.path, parts[:len(parts)-1])
		if err := r.ensureUploadTreeParents(ctx, state, parts[:len(parts)-1]); err != nil {
			return err
		}
		if err := expectUploadTreeFile(state.b, parentPath, parts[len(parts)-1], fileStart); err != nil {
			return err
		}
		rdr := &uploadTreeFile{
			strm:      strm,
			state:     state,
			name:      parts[len(parts)-1],
			remaining: fileStart.GetTotalSize(),
		}
		if err := state.b.AddFile(
			ctx,
			parentPath,
			parts[len(parts)-1],
			unixfs.NewFSCursorNodeType_File(),
			fileStart.GetTotalSize(),
			rdr,
			fs.FileMode(fileStart.GetMode()),
			time.Now(),
		); err != nil {
			return err
		}
		if rdr.remaining != 0 {
			return errors.Errorf(
				"tree upload file %q wrote %d bytes, expected %d",
				rdr.name,
				fileStart.GetTotalSize()-rdr.remaining,
				fileStart.GetTotalSize(),
			)
		}
		if fileStart.GetWantVersion() {
			if err := state.b.WantVersion(parentPath, parts[len(parts)-1]); err != nil {
				return err
			}
		}
		state.resp.FilesWritten++
		return nil
	}

	return errors.New("tree upload data received before file_start")
}

// ensureUploadTreeParents creates any missing parent directories for relParts.
func (r *FSHandleResource) ensureUploadTreeParents(
	ctx context.Context,
	state *uploadTreeState,
	relParts []string,
) error {
	if len(relParts) == 0 {
		return nil
	}
	fullPath := slices.Concat(r.path, relParts)
	for i := range fullPath {
		if len(fullPath[:i+1]) <= len(r.path) {
			continue
		}
		if err := r.addUploadTreeDir(ctx, state, fullPath[:i+1], 0o755); err != nil {
			return err
		}
	}
	return nil
}

// addUploadTreeDir records one directory if it has not already been added.
func (r *FSHandleResource) addUploadTreeDir(
	ctx context.Context,
	state *uploadTreeState,
	fullPath []string,
	mode fs.FileMode,
) error {
	key := strings.Join(fullPath, "\x00")
	if _, ok := state.dirs[key]; ok {
		return nil
	}
	state.dirs[key] = struct{}{}
	return state.b.AddDir(
		ctx,
		fullPath[:len(fullPath)-1],
		fullPath[len(fullPath)-1],
		mode,
		time.Now(),
	)
}

// parseUploadTreePath validates a slash-separated relative upload path.
func parseUploadTreePath(path string) ([]string, error) {
	// Require a nonempty relative path for the uploaded entry.
	if path == "" {
		return nil, errors.New("empty upload path")
	}
	if strings.HasPrefix(path, "/") {
		return nil, errors.New("upload path must be relative")
	}

	// Normalize the upload path components and reject parent traversal.
	parts := strings.Split(path, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			return nil, errors.New("upload path cannot contain ..")
		}
		out = append(out, part)
	}

	// Require an entry name after normalizing the upload path.
	if len(out) == 0 {
		return nil, errors.New("empty upload path")
	}
	return out, nil
}

// Read reads the current file's bytes from the upload stream, returning
// io.EOF at the end of the file's data frames.
func (f *uploadTreeFile) Read(p []byte) (int, error) {
	// Return immediately when the caller has no room for upload bytes.
	if len(p) == 0 {
		return 0, nil
	}

	// Drain the buffered remainder of the previous upload frame.
	if len(f.buf) != 0 {
		n := copy(p, f.buf)
		f.buf = f.buf[n:]
		return n, nil
	}

	// Stop reading when the declared file size has been consumed.
	if f.remaining == 0 {
		return 0, io.EOF
	}

	// Receive the next upload frame and require the stream to remain open.
	msg, err := f.strm.Recv()
	if err == io.EOF {
		return 0, errors.Errorf(
			"tree upload file %q ended with %d bytes remaining",
			f.name,
			f.remaining,
		)
	}
	if err != nil {
		return 0, err
	}

	// Validate the upload data frame and retain its ordered commit request.
	f.state.ordered = f.state.ordered || msg.GetOrderedCommit()
	data := msg.GetData()
	if len(data) == 0 {
		return 0, errors.Errorf("tree upload file %q expected data before declared size", f.name)
	}
	if err := validateUploadDataFrame(data); err != nil {
		return 0, err
	}

	// Record the received bytes and enforce the declared file size.
	recordUploadMetric(f.strm.Context(), UploadMetric{
		Stage: "receive-data",
		Bytes: len(data),
	})
	if int64(len(data)) > f.remaining {
		return 0, errors.Errorf("tree upload data exceeds declared size for %q", f.name)
	}

	// Deliver the upload bytes and retain any remainder for the next read.
	f.state.resp.BytesWritten += int64(len(data))
	f.remaining -= int64(len(data))
	n := copy(p, data)
	if n < len(data) {
		f.buf = data[n:]
	}
	return n, nil
}
