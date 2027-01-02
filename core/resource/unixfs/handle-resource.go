package resource_unixfs

import (
	"context"
	"io"
	"io/fs"
	"math"
	"slices"
	"time"

	"github.com/aperturerobotics/starpc/srpc"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/aperturerobotics/util/csync"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/block"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
	unixfs_rpc_client "github.com/s4wave/spacewave/db/unixfs/rpc/client"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	resource_server "github.com/s4wave/spacewave/resource/server"
	flowgraph_eventsource "github.com/s4wave/spacewave/sdk/flowgraph/eventsource"
	s4wave_unixfs "github.com/s4wave/spacewave/sdk/unixfs"
	"github.com/sirupsen/logrus"
)

const (
	fsHandleMaxReadSize     = 64 * 1024
	uploadDataFrameMaxBytes = 64 * 1024
)

func validateUploadDataFrame(data []byte) error {
	if len(data) > uploadDataFrameMaxBytes {
		return errors.Errorf("unixfs upload data frame exceeds max size %d", uploadDataFrameMaxBytes)
	}
	return nil
}

// FSHandleResource implements FSHandleResourceService for a single FSHandle.
// Each instance wraps exactly one hydra/unixfs.FSHandle with 1:1 mapping.
type FSHandleResource struct {
	// readOnly restricts writes on a detached handle and all handles it opens.
	readOnly bool
	// le is the logger entry for object-backed handle construction.
	// May be nil only when no object path is bound.
	le     *logrus.Entry
	handle *unixfs.FSHandle
	mux    srpc.Mux
	bcast  *broadcast.Broadcast
	// writeMtx serializes every root republication for this resource tree.
	// world.AccessObjectState is a non-atomic read-merge-publish, so two
	// concurrent writers on one world object are a lost update: the second
	// publisher overwrites the first with a stale snapshot. Every mutating path
	// (per-op writes and batch tree uploads) and the reloadHandle swap take this
	// one lock across their full read-merge-publish, so whichever runs second
	// merges onto the other's committed root. Shared across child resources so
	// an edit on a child and an upload on its parent serialize together. No
	// holder waits for the client, and a waiter leaves when its call ends.
	writeMtx *csync.Mutex
	// handleMtx fences read RPCs across batch root publication. Readers
	// hold RLock for the complete handle operation. UploadTree holds Lock
	// from before Commit until the cursor shows what storage holds. Shared
	// across child resources because one commit moves every handle in the
	// resource tree.
	handleMtx *csync.RWMutex
	// cursor is the World cursor every handle in the resource tree reads
	// through. The cursor follows the World object by its watch. A writer
	// that publishes outside the cursor waits for the cursor to reach the
	// published revision. Nil for a handle with no backing World object.
	cursor *unixfs_world.FSCursor
	ws     world.WorldState
	objKey string
	fsType unixfs_world.FSType
	path   []string
}

// NewFSHandleResource creates a new FSHandleResource.
//
// The handle-only form never constructs an object-backed cursor, so no logger
// entry is needed.
func NewFSHandleResource(handle *unixfs.FSHandle) *FSHandleResource {
	return newFSHandleResource(nil, handle, nil, nil, nil, nil, nil, "", 0, nil, false)
}

// NewReadOnlyFSHandleResource exposes a detached handle without mutation methods.
func NewReadOnlyFSHandleResource(handle *unixfs.FSHandle) *FSHandleResource {
	return newFSHandleResource(nil, handle, nil, nil, nil, nil, nil, "", 0, nil, true)
}

// NewFSHandleObjectResource creates a new FSHandleResource bound to a world
// object path so batch tree uploads can target the same filesystem subtree.
// handle reads through cursor, a watching cursor on objKey in ws. The
// caller keeps cursor until the resource is released.
func NewFSHandleObjectResource(
	le *logrus.Entry,
	handle *unixfs.FSHandle,
	cursor *unixfs_world.FSCursor,
	bcast *broadcast.Broadcast,
	ws world.WorldState,
	objKey string,
	fsType unixfs_world.FSType,
	path []string,
) *FSHandleResource {
	return newFSHandleResource(le, handle, bcast, nil, nil, cursor, ws, objKey, fsType, path, false)
}

func newFSHandleResource(
	le *logrus.Entry,
	handle *unixfs.FSHandle,
	bcast *broadcast.Broadcast,
	writeMtx *csync.Mutex,
	handleMtx *csync.RWMutex,
	cursor *unixfs_world.FSCursor,
	ws world.WorldState,
	objKey string,
	fsType unixfs_world.FSType,
	path []string,
	readOnly bool,
) *FSHandleResource {
	// Initialize the notifications and publication barriers shared by child resources.
	if bcast == nil {
		bcast = &broadcast.Broadcast{}
	}
	if writeMtx == nil {
		writeMtx = &csync.Mutex{}
	}
	if handleMtx == nil {
		handleMtx = &csync.RWMutex{}
	}

	// Bind the filesystem handle and World path to the resource service.
	r := &FSHandleResource{
		le:        le,
		readOnly:  readOnly,
		handle:    handle,
		bcast:     bcast,
		writeMtx:  writeMtx,
		handleMtx: handleMtx,
		cursor:    cursor,
		ws:        ws,
		objKey:    objKey,
		fsType:    fsType,
		path:      slices.Clone(path),
	}
	r.mux = resource_server.NewResourceMux(func(mux srpc.Mux) error {
		if err := s4wave_unixfs.SRPCRegisterFSHandleResourceService(mux, r); err != nil {
			return err
		}
		return flowgraph_eventsource.SRPCRegisterEventSourceService(mux, r)
	})
	return r
}

// GetMux returns the srpc mux for this resource.
func (r *FSHandleResource) GetMux() srpc.Mux {
	return r.mux
}

// GetHandle returns the underlying FSHandle.
func (r *FSHandleResource) GetHandle() *unixfs.FSHandle {
	return r.handle
}

// registerChildResource registers a child FSHandle as a new resource.
func (r *FSHandleResource) registerChildResource(
	ctx context.Context,
	childHandle *unixfs.FSHandle,
	childPath []string,
) (uint32, error) {
	// Resolve the resource client that will retain the child handle.
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		childHandle.Release()
		return 0, err
	}

	// Register the child service with the shared filesystem barriers.
	childResource := r.newChildResource(childHandle, childPath)
	resourceID, err := client.AddResourceValue(childResource.GetMux(), childResource, func() {
		childHandle.Release()
	})
	if err != nil {
		childHandle.Release()
		return 0, err
	}

	return resourceID, nil
}

// newChildResource returns the resource of childHandle at childPath, which
// shares r's filesystem barriers, cursor and World.
func (r *FSHandleResource) newChildResource(childHandle *unixfs.FSHandle, childPath []string) *FSHandleResource {
	return newFSHandleResource(
		r.le,
		childHandle,
		r.bcast,
		r.writeMtx,
		r.handleMtx,
		r.cursor,
		r.ws,
		r.objKey,
		r.fsType,
		childPath,
		r.readOnly,
	)
}

// joinHandlePath joins relPath onto the current handle path.
func (r *FSHandleResource) joinHandlePath(relPath string) []string {
	// Preserve the current handle path for a lookup of the current directory.
	if relPath == "" || relPath == "." {
		return slices.Clone(r.path)
	}

	// Resolve relative path components against the current handle path.
	next := slices.Clone(r.path)
	parts, _ := unixfs.SplitPath(relPath)
	for _, part := range parts {
		if part == "" || part == "." {
			continue
		}
		if part == ".." {
			if len(next) != 0 {
				next = next[:len(next)-1]
			}
			continue
		}
		next = append(next, part)
	}
	return next
}

// mutate serializes a filesystem mutation and its change broadcast against
// every other writer (per-op writes and batch tree uploads) and against the
// reloadHandle swap for this world object. It holds writeMtx across the whole
// mutation so the read-merge-publish in world.AccessObjectState cannot
// interleave with another writer and lose an update. fn mutates the world and
// must not wait for the client. A call that ends while it waits for writeMtx
// returns context.Canceled without running fn.
func (r *FSHandleResource) mutate(ctx context.Context, fn func() error) error {
	// Enforce the access requested for this detached handle.
	if r.readOnly {
		return unixfs_errors.ErrReadOnly
	}

	// Hold the resource tree write barrier across the filesystem mutation.
	release, err := r.writeMtx.Lock(ctx)
	if err != nil {
		return err
	}
	defer release()
	if err := fn(); err != nil {
		return err
	}

	// Notify directory watchers after the filesystem mutation succeeds.
	r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) { broadcast() })
	return nil
}

// borrowHandle returns an independent clone while retaining the resource-tree
// read barrier. The caller invokes the returned release function after the
// complete handle operation so UploadTree cannot publish a new root while the
// borrowed handle reads the old one.
func (r *FSHandleResource) borrowHandle(
	ctx context.Context,
) (*unixfs.FSHandle, func(), error) {
	// Wait for the barrier no longer than the call lasts.
	releaseBarrier, err := r.handleMtx.Lock(ctx, false)
	if err != nil {
		return nil, nil, err
	}

	// Clone the handle and pair its release with the barrier's.
	handle, err := r.handle.Clone(ctx)
	if err != nil {
		releaseBarrier()
		return nil, nil, err
	}
	return handle, func() {
		handle.Release()
		releaseBarrier()
	}, nil
}

// awaitStorage waits until the resource tree's cursor shows the root storage
// holds now, so every handle in the tree, this one and each child a lookup
// registered, reads at least that root. A writer holds writeMtx and handleMtx
// across it, so no writer through this tree moves the root meanwhile and no
// read sees the old one. A watch holds neither.
func (r *FSHandleResource) awaitStorage(ctx context.Context) error {
	// Skip detached handles, and read-only trees, which publish nothing and
	// may read through a cursor that does not watch.
	if r.cursor == nil || r.ws == nil || r.objKey == "" || r.ws.GetReadOnly() {
		return nil
	}

	// Read the revision storage holds for the filesystem object.
	obj, exists, err := r.ws.GetObject(ctx, r.objKey)
	defer world.ReleaseObjectState(obj)
	if err != nil || !exists {
		return err
	}
	_, rev, err := obj.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// Open the cursor's filesystem, which starts its watch, when nothing has
	// read through the tree yet. Then wait for the watch to apply the revision.
	// A released cursor reports itself released to every handle on it.
	_, err = r.cursor.GetProxyCursor(ctx)
	if err == nil {
		err = r.cursor.WaitObjectRev(ctx, rev)
	}
	if errors.Is(err, unixfs_errors.ErrReleased) {
		return nil
	}
	return err
}

// newObjectFSHandle opens a handle at the resource path on a new World cursor.
func (r *FSHandleResource) newObjectFSHandle(ctx context.Context) (*unixfs.FSHandle, *unixfs_world.FSCursor, error) {
	// Require the World object that backs the filesystem handle.
	if r.ws == nil || r.objKey == "" {
		return nil, nil, errors.New("object-backed filesystem handle unavailable")
	}

	// Open a filesystem cursor with the World state access mode.
	var fsCursor *unixfs_world.FSCursor
	if r.ws.GetReadOnly() {
		fsCursor = unixfs_world.NewFSCursor(r.le, r.ws, r.objKey, r.fsType, nil, true)
	} else {
		// note: NewFSCursorWithWriter returns (cursor, writer) and
		// cannot fail. The cursor retains the writer internally, so the
		// second return value carries nothing new here.
		fsCursor, _ = unixfs_world.NewFSCursorWithWriter(ctx, r.le, r.ws, r.objKey, r.fsType, "")
	}

	// Position the replacement handle at the resource path.
	var nextHandle *unixfs.FSHandle
	var err error
	if len(r.path) == 0 {
		nextHandle, err = unixfs.NewFSHandle(fsCursor)
	} else {
		nextHandle, err = unixfs.NewFSHandleWithPrefix(ctx, fsCursor, r.path, false, time.Now())
	}
	if err != nil {
		fsCursor.Release()
		return nil, nil, err
	}
	return nextHandle, fsCursor, nil
}

// borrowDestParentHandle resolves and borrows a destination parent resource.
func borrowDestParentHandle(
	ctx context.Context,
	destParentResourceID uint32,
) (*unixfs.FSHandle, func(), error) {
	// Resolve the client containing the destination parent resource.
	client, err := resource_server.MustGetResourceClientContext(ctx)
	if err != nil {
		return nil, nil, err
	}

	// Retrieve the registered destination parent resource.
	value, err := client.GetResourceValue(destParentResourceID)
	if err != nil {
		return nil, nil, err
	}

	// Require a filesystem handle service for the destination parent.
	destParentResource, ok := value.(*FSHandleResource)
	if !ok {
		return nil, nil, errors.New("destination parent is not a unixfs handle resource")
	}

	return destParentResource.borrowHandle(ctx)
}

// getFileInfo gets FileInfo from a handle.
func getFileInfo(ctx context.Context, handle *unixfs.FSHandle) (*s4wave_unixfs.FileInfo, error) {
	info, err := handle.GetFileInfo(ctx)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.FileInfo{
		Name:    info.Name(),
		Size:    info.Size(),
		Mode:    uint32(info.Mode()),
		ModTime: info.ModTime().Unix(),
		IsDir:   info.IsDir(),
	}, nil
}

// Lookup looks up a child by name and returns a new handle resource.
func (r *FSHandleResource) Lookup(ctx context.Context, req *s4wave_unixfs.HandleLookupRequest) (*s4wave_unixfs.HandleLookupResponse, error) {
	// Borrow the parent handle for the requested child lookup.
	name := req.GetName()
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Open the requested child handle for resource registration.
	childHandle, err := handle.Lookup(ctx, name)
	if err != nil {
		return nil, err
	}

	// Get file info for the child
	info, err := getFileInfo(ctx, childHandle)
	if err != nil {
		childHandle.Release()
		return nil, err
	}

	// Register the child handle as a resource
	resourceID, err := r.registerChildResource(
		ctx,
		childHandle,
		r.joinHandlePath(name),
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleLookupResponse{
		ResourceId: resourceID,
		Info:       info,
	}, nil
}

// LookupPath looks up a path and returns a new handle resource.
func (r *FSHandleResource) LookupPath(ctx context.Context, req *s4wave_unixfs.HandleLookupPathRequest) (*s4wave_unixfs.HandleLookupPathResponse, error) {
	// Borrow the starting handle for the requested filesystem path lookup.
	path := req.GetPath()
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Traverse the requested path and release any partial handle on failure.
	childHandle, traversedPath, err := handle.LookupPath(ctx, path)
	if err != nil {
		if childHandle != nil {
			childHandle.Release()
		}
		return nil, err
	}

	// Get file info
	info, err := getFileInfo(ctx, childHandle)
	if err != nil {
		childHandle.Release()
		return nil, err
	}

	// Register the child handle as a resource
	resourceID, err := r.registerChildResource(
		ctx,
		childHandle,
		r.joinHandlePath(path),
	)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleLookupPathResponse{
		ResourceId:    resourceID,
		TraversedPath: traversedPath,
		Info:          info,
	}, nil
}

// ReadAt reads bytes at the given offset.
func (r *FSHandleResource) ReadAt(ctx context.Context, req *s4wave_unixfs.HandleReadAtRequest) (*s4wave_unixfs.HandleReadAtResponse, error) {
	// Require a nonnegative file offset before computing bounded read length.
	offset := req.GetOffset()
	length := req.GetLength()
	if offset < 0 {
		return nil, errors.Errorf("negative read offset: %d", offset)
	}

	// Borrow the file handle for the requested bounded read range.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// length<=0 requests the remaining file from offset, but only when that
	// fits in one bounded resource response. Larger reads use ReadStream.
	if length <= 0 {
		size, err := handle.GetSize(ctx)
		if err != nil {
			return nil, err
		}
		if size > math.MaxInt64 {
			return nil, errors.Errorf("handle size exceeds int64 range: %d", size)
		}
		length = int64(size) - offset //nolint:gosec // the preceding MaxInt64 check protects the signed range calculation.
		if length <= 0 {
			return &s4wave_unixfs.HandleReadAtResponse{
				Eof: true,
			}, nil
		}
		if length > fsHandleMaxReadSize {
			return nil, errors.Errorf(
				"unixfs ReadAt length=0 would exceed max response size %d; use ReadStream",
				fsHandleMaxReadSize,
			)
		}
	}

	// Bound resource read responses to the same chunk scale used by UploadTree.
	// TinyGo browser workers can stall or trap when a single SRPC response tries
	// to carry multi-hundred-KiB UnixFS payloads through the wasm bridge.
	if length > fsHandleMaxReadSize {
		length = fsHandleMaxReadSize
	}

	// Read the bounded file range into the response buffer.
	data := make([]byte, length)
	bytesRead, err := handle.ReadAt(ctx, offset, data)

	// Handle io.EOF specially: ReadAt may return both data AND io.EOF
	// when reaching the end of file. This result is valid Go io.ReaderAt
	// semantics.
	eof := false
	if err != nil {
		if err == io.EOF {
			eof = true
		} else {
			return nil, err
		}
	}

	return &s4wave_unixfs.HandleReadAtResponse{
		Data:      data[:bytesRead],
		BytesRead: bytesRead,
		Eof:       eof,
	}, nil
}

// ReadStream streams a byte range in file order. The reads run in order on
// one handle, so the file's chunk read-ahead overlaps block fetches with the
// stream instead of each call seeking into the file afresh.
func (r *FSHandleResource) ReadStream(
	req *s4wave_unixfs.HandleReadStreamRequest,
	strm s4wave_unixfs.SRPCFSHandleResourceService_ReadStreamStream,
) error {
	// Require a nonnegative file offset for the streamed range.
	ctx := strm.Context()
	offset, length := req.GetOffset(), req.GetLength()
	if offset < 0 {
		return errors.Errorf("negative read offset: %d", offset)
	}

	// Open the file, then stream it without the read barrier. The client sets
	// the pace of the stream, and may stop reading it.
	readFrame, closeFile, err := r.openFrames(ctx, offset)
	if err != nil {
		return err
	}
	defer closeFile()

	// A length <= 0 reads to the end of the file. Send encodes each frame
	// before returning, so one buffer serves every frame.
	// The first frame is sent even when empty, to carry the version.
	bounded := length > 0
	buf := make([]byte, fsHandleMaxReadSize)
	for first := true; first || !bounded || length > 0; first = false {
		// Read the next frame of the requested range.
		frame := buf
		if bounded && length < int64(len(frame)) {
			frame = frame[:length]
		}
		n, version, readErr := readFrame(frame)
		if readErr != nil && readErr != io.EOF {
			return readErr
		}

		// Send the frame, and the version with the first one.
		if n > 0 || first {
			if !first {
				version = nil
			}
			if err := strm.Send(&s4wave_unixfs.HandleReadStreamResponse{Data: frame[:n], Version: version}); err != nil {
				return err
			}
			length -= n
		}
		if readErr == io.EOF || n == 0 {
			return nil
		}
	}
	return nil
}

// readFrameFunc fills frame with the next bytes of a file. It returns the
// number of bytes, the file's opaque version if known, and io.EOF at the end.
type readFrameFunc func(frame []byte) (n int64, version []byte, err error)

// openFrames opens the file at offset for a sequence of frames. It holds the
// read barrier to open the file, not between frames. Every frame comes from the
// content the file held at the call when the filesystem can supply a snapshot.
// Otherwise each frame takes the read barrier and reads the file as it is then.
// The caller invokes the returned release function after the last frame.
func (r *FSHandleResource) openFrames(ctx context.Context, offset int64) (readFrameFunc, func(), error) {
	// Borrow the handle to open the file.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, nil, err
	}
	defer releaseHandle()

	// Open a snapshot and take the version from the same node.
	var snapshot io.ReadSeekCloser
	var version []byte
	err = handle.AccessOps(ctx, func(_ unixfs.FSCursor, ops unixfs.FSCursorOps) error {
		// Refuse a handle that is not a file, as ReadAt does.
		if !ops.GetIsFile() {
			return unixfs_errors.ErrNotFile
		}

		// Leave snapshot nil when the filesystem has none to give.
		snapshotter, ok := ops.(unixfs.FileSnapshotter)
		if !ok {
			return nil
		}
		var err error
		if version, err = nodeVersion(ops); err != nil {
			return err
		}
		snapshot, err = snapshotter.OpenFileSnapshot(ctx)
		return err
	})
	if err != nil {
		return nil, nil, err
	}

	// Read each frame through the barrier without a snapshot.
	if snapshot == nil {
		return func(frame []byte) (int64, []byte, error) {
			// Borrow the handle for this frame alone.
			handle, releaseHandle, err := r.borrowHandle(ctx)
			if err != nil {
				return 0, nil, err
			}
			defer releaseHandle()

			// Read the frame and move past it.
			n, version, err := readAtVersion(ctx, handle, offset, frame)
			offset += n
			return n, version, err
		}, func() {}, nil
	}

	// Position the snapshot. An offset past the end reads as an empty file.
	pos, err := snapshot.Seek(offset, io.SeekStart)
	if err != nil {
		_ = snapshot.Close()
		return nil, nil, err
	}
	pastEnd := pos < offset
	return func(frame []byte) (int64, []byte, error) {
		// Report the end of the file to an offset past it.
		if pastEnd {
			return 0, version, io.EOF
		}

		// Read a full frame, or up to the end of the file.
		n, err := io.ReadFull(snapshot, frame)
		if err == io.ErrUnexpectedEOF {
			err = io.EOF
		}
		return int64(n), version, err
	}, func() { _ = snapshot.Close() }, nil
}

// nodeVersion returns the opaque version of the node ops reads, or nil when the
// filesystem does not expose one.
func nodeVersion(ops unixfs.FSCursorOps) ([]byte, error) {
	refer, ok := ops.(nodeRefer)
	if !ok || refer.GetNodeRef().GetEmpty() {
		return nil, nil
	}
	return refer.GetNodeRef().MarshalKey()
}

// readAtVersion reads a range and its opaque version in one cursor access.
// A backend that cannot supply a version returns nil.
func readAtVersion(ctx context.Context, handle *unixfs.FSHandle, offset int64, data []byte) (n int64, version []byte, err error) {
	err = handle.AccessOps(ctx, func(_ unixfs.FSCursor, ops unixfs.FSCursorOps) error {
		// Refuse a handle that is not a file, as ReadAt does.
		if !ops.GetIsFile() {
			return unixfs_errors.ErrNotFile
		}

		// The remote cursor reads the version with the range on the Device.
		if reader, ok := ops.(unixfs.VersionedFileReader); ok {
			var rerr error
			n, version, rerr = reader.ReadAtVersion(ctx, offset, data)
			return rerr
		}

		// Take the Space version from the node this access reads.
		var rerr error
		if version, rerr = nodeVersion(ops); rerr != nil {
			return rerr
		}

		// Read the data from the same node.
		n, rerr = ops.ReadAt(ctx, offset, data)
		return rerr
	})
	return n, version, err
}

// WriteAt writes bytes at the given offset.
func (r *FSHandleResource) WriteAt(ctx context.Context, req *s4wave_unixfs.HandleWriteAtRequest) (*s4wave_unixfs.HandleWriteAtResponse, error) {
	offset := req.GetOffset()
	data := req.GetData()

	if err := r.mutate(ctx, func() error {
		return r.handle.WriteAt(ctx, offset, data, time.Now())
	}); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleWriteAtResponse{
		BytesWritten: int64(len(data)),
	}, nil
}

// Sync commits buffered writes in the filesystem tree and returns the first
// write that failed to commit.
func (r *FSHandleResource) Sync(ctx context.Context, req *s4wave_unixfs.HandleSyncRequest) (*s4wave_unixfs.HandleSyncResponse, error) {
	if err := r.mutate(ctx, func() error {
		return r.handle.Sync(ctx)
	}); err != nil {
		return nil, err
	}
	return &s4wave_unixfs.HandleSyncResponse{}, nil
}

// Truncate truncates the file to the given size.
func (r *FSHandleResource) Truncate(ctx context.Context, req *s4wave_unixfs.HandleTruncateRequest) (*s4wave_unixfs.HandleTruncateResponse, error) {
	size := req.GetSize()

	if err := r.mutate(ctx, func() error {
		return r.handle.Truncate(ctx, size, time.Now())
	}); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleTruncateResponse{}, nil
}

// GetSize returns the current size of the file.
func (r *FSHandleResource) GetSize(ctx context.Context, req *s4wave_unixfs.HandleGetSizeRequest) (*s4wave_unixfs.HandleGetSizeResponse, error) {
	// Borrow the file handle while the resource tree read barrier is held.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Read the current file size from the borrowed handle.
	size, err := handle.GetSize(ctx)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleGetSizeResponse{
		Size: size,
	}, nil
}

// GetFileInfo returns file metadata for the handle's location.
func (r *FSHandleResource) GetFileInfo(ctx context.Context, req *s4wave_unixfs.HandleGetFileInfoRequest) (*s4wave_unixfs.HandleGetFileInfoResponse, error) {
	// Borrow the filesystem handle while the resource tree read barrier is held.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Read the metadata at the borrowed handle location.
	info, err := getFileInfo(ctx, handle)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleGetFileInfoResponse{
		Info: info,
	}, nil
}

// GetNodeType returns the node type (file, directory, symlink).
func (r *FSHandleResource) GetNodeType(ctx context.Context, req *s4wave_unixfs.HandleGetNodeTypeRequest) (*s4wave_unixfs.HandleGetNodeTypeResponse, error) {
	// Borrow the filesystem handle while the resource tree read barrier is held.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Read the node type at the borrowed handle location.
	nodeType, err := handle.GetNodeType(ctx)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleGetNodeTypeResponse{
		NodeType: &s4wave_unixfs.NodeType{
			IsFile:    nodeType.GetIsFile(),
			IsDir:     nodeType.GetIsDirectory(),
			IsSymlink: nodeType.GetIsSymlink(),
		},
	}, nil
}

// Readdir reads directory entries (streaming for large directories).
func (r *FSHandleResource) Readdir(req *s4wave_unixfs.HandleReaddirRequest, strm s4wave_unixfs.SRPCFSHandleResourceService_ReaddirStream) error {
	// List the directory, then stream it without the read barrier. The client
	// sets the pace of the stream, and may stop reading it.
	ctx := strm.Context()
	entries, err := r.listEntries(ctx, req.GetSkip())
	if err != nil {
		return err
	}

	// Stream directory entries with the info each child's node carries. An
	// entry whose node cannot be read goes without its info.
	for _, listed := range entries {
		// Read the info under a barrier held for this entry alone.
		if !listed.listedInfo {
			handle, releaseHandle, err := r.borrowHandle(ctx)
			if err != nil {
				return err
			}
			_ = readEntryInfo(ctx, handle, listed.DirEntry)
			releaseHandle()
		}

		// Send the entry with the barrier released.
		if err := strm.Send(&s4wave_unixfs.HandleReaddirResponse{Entry: listed.DirEntry}); err != nil {
			return err
		}
	}

	// Send the final message indicating completion
	return strm.Send(&s4wave_unixfs.HandleReaddirResponse{
		Done: true,
	})
}

// listEntries lists the directory under one hold of the read barrier.
func (r *FSHandleResource) listEntries(ctx context.Context, skip uint64) ([]watchDirent, error) {
	// Borrow the directory handle for the listing.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Copy each entry out of the directory node.
	var entries []watchDirent
	err = handle.ReaddirAll(ctx, skip, func(ent unixfs.FSCursorDirent) error {
		entry, listedInfo := dirEntryFromCursor(ent)
		entries = append(entries, watchDirent{DirEntry: entry, listedInfo: listedInfo})
		return nil
	})
	return entries, err
}

// Mknod creates a new file or directory.
func (r *FSHandleResource) Mknod(ctx context.Context, req *s4wave_unixfs.HandleMknodRequest) (*s4wave_unixfs.HandleMknodResponse, error) {
	// Read the requested node names, type, permissions, and existence policy.
	names := req.GetNames()
	nodeType := req.GetNodeType()
	mode := req.GetMode()
	checkExist := req.GetCheckExist()

	// Choose the filesystem node type for the creation request.
	var fsNodeType unixfs.FSCursorNodeType
	switch nodeType {
	case s4wave_unixfs.MknodType_MKNOD_TYPE_FILE:
		fsNodeType = unixfs.NewFSCursorNodeType_File()
	case s4wave_unixfs.MknodType_MKNOD_TYPE_DIR:
		fsNodeType = unixfs.NewFSCursorNodeType_Dir()
	default:
		fsNodeType = unixfs.NewFSCursorNodeType_File()
	}

	// Supply the default permissions for the chosen node type.
	if mode == 0 {
		mode = uint32(unixfs.DefaultPermissions(fsNodeType))
	}

	// Create the requested nodes under the resource tree write barrier.
	if err := r.mutate(ctx, func() error {
		return r.handle.Mknod(ctx, checkExist, names, fsNodeType, fs.FileMode(mode), time.Now())
	}); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleMknodResponse{}, nil
}

// Remove removes files or directories by name.
func (r *FSHandleResource) Remove(ctx context.Context, req *s4wave_unixfs.HandleRemoveRequest) (*s4wave_unixfs.HandleRemoveResponse, error) {
	names := req.GetNames()

	if err := r.mutate(ctx, func() error {
		return r.handle.Remove(ctx, names, time.Now())
	}); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleRemoveResponse{}, nil
}

// MkdirAll creates a directory and all parent directories.
func (r *FSHandleResource) MkdirAll(ctx context.Context, req *s4wave_unixfs.HandleMkdirAllRequest) (*s4wave_unixfs.HandleMkdirAllResponse, error) {
	// Read the directory path and permissions requested for creation.
	pathParts := req.GetPathParts()
	mode := req.GetMode()

	// Supply the directory permissions when the request omits them.
	if mode == 0 {
		mode = 0o755
	}

	// Create the directory path under the resource tree write barrier.
	if err := r.mutate(ctx, func() error {
		return r.handle.MkdirAll(ctx, pathParts, fs.FileMode(mode), time.Now())
	}); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleMkdirAllResponse{}, nil
}

// Rename renames an entry within a directory or moves it to a new location.
// When source_name is set, this handle is the parent directory containing the entry.
// An empty source_name is an error.
func (r *FSHandleResource) Rename(ctx context.Context, req *s4wave_unixfs.HandleRenameRequest) (*s4wave_unixfs.HandleRenameResponse, error) {
	// Read the source and destination locations requested for the rename.
	sourceName := req.GetSourceName()
	destName := req.GetDestName()
	destParentResourceID := req.GetDestParentResourceId()

	// Require a source entry name within this directory handle.
	if sourceName == "" {
		return nil, errors.New("source_name is required for rename")
	}

	// Move the entry under the resource tree write barrier.
	if err := r.mutate(ctx, func() error {
		// Open the source entry handle for the move.
		sourceHandle, err := r.handle.Lookup(ctx, sourceName)
		if err != nil {
			return err
		}
		defer sourceHandle.Release()

		// Borrow the destination parent handle for the move.
		var destParentHandle *unixfs.FSHandle
		var releaseDestParent func()
		if destParentResourceID == 0 {
			destParentHandle, err = r.handle.Clone(ctx)
			if err == nil {
				releaseDestParent = destParentHandle.Release
			}
		} else {
			destParentHandle, releaseDestParent, err = borrowDestParentHandle(ctx, destParentResourceID)
		}
		if err != nil {
			return err
		}
		defer releaseDestParent()

		return sourceHandle.Rename(ctx, destParentHandle, destName, time.Now())
	}); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleRenameResponse{}, nil
}

// UploadFile uploads a file via client-streaming.
func (r *FSHandleResource) UploadFile(strm s4wave_unixfs.SRPCFSHandleResourceService_UploadFileStream) (*s4wave_unixfs.HandleUploadFileResponse, error) {
	// Read and validate the file metadata in the first upload message.
	ctx := strm.Context()
	first, err := strm.Recv()
	if err != nil {
		return nil, err
	}
	name := first.GetName()
	totalSize := first.GetTotalSize()
	mode := first.GetMode()
	if name == "" {
		return nil, errors.New("name is required in first message")
	}
	if totalSize <= 0 {
		return nil, errors.New("total_size must be positive")
	}

	// Refuse the upload before reading content that cannot be written.
	nodeType := unixfs.NewFSCursorNodeType_File()
	if mode == 0 {
		mode = uint32(unixfs.DefaultPermissions(nodeType))
	}
	ingest, publish, release, err := r.openFileUpload(ctx, name, nodeType, totalSize, fs.FileMode(mode))
	if err != nil {
		return nil, err
	}
	defer release()

	// Connect the upload stream to filesystem ingestion through a pipe.
	pr, pw := io.Pipe()

	// Start the file ingestion and retain its completion result. Closing the
	// reader when ingestion returns unblocks a write it will never consume.
	var uploadErr error
	done := make(chan struct{})
	go func() {
		defer close(done)
		uploadErr = ingest(pr)
		pr.CloseWithError(uploadErr)
	}()

	// abort ends the ingestion and returns its error, or err when it succeeded.
	abort := func(err error) error {
		pw.CloseWithError(err)
		<-done
		if uploadErr != nil {
			return uploadErr
		}
		return err
	}

	// Feed each data frame, starting with the first message, to the file
	// ingestion pipe until the client ends the stream.
	var bytesWritten int64
	msg := first
	for {
		if data := msg.GetData(); len(data) > 0 {
			if err := validateUploadDataFrame(data); err != nil {
				return nil, abort(err)
			}
			if int64(len(data)) > totalSize-bytesWritten {
				return nil, abort(errors.New("upload data exceeds total_size"))
			}
			recordUploadMetric(ctx, UploadMetric{Stage: "receive-data", Bytes: len(data)})
			if _, err := pw.Write(data); err != nil {
				return nil, abort(errors.New("upload data exceeds total_size"))
			}
			bytesWritten += int64(len(data))
		}

		// Read the next upload message.
		msg, err = strm.Recv()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, abort(err)
		}
	}

	// Refuse a short upload through the pipe, before ingestion can end cleanly.
	// A detached filesystem publishes the file as part of the ingestion.
	if bytesWritten != totalSize {
		return nil, abort(errors.Errorf("upload ended after %d bytes, expected %d", bytesWritten, totalSize))
	}

	// Finish the ingestion, then publish the complete file.
	pw.Close()
	<-done
	if uploadErr != nil {
		return nil, uploadErr
	}
	if err := publish(); err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleUploadFileResponse{
		BytesWritten: bytesWritten,
	}, nil
}

// openFileUpload starts one new file in the directory of this handle. ingest
// reads the content at the pace of the client and holds no barrier. publish
// makes the file visible and runs after ingest succeeds. release drops an upload
// that was not published, and runs after ingest returns. The upload fails with
// ErrExist when the name is taken.
func (r *FSHandleResource) openFileUpload(
	ctx context.Context,
	name string,
	nodeType unixfs.FSCursorNodeType,
	size int64,
	mode fs.FileMode,
) (ingest func(rdr io.Reader) error, publish func() error, release func(), err error) {
	// Enforce the access requested for this handle.
	if r.readOnly || (r.ws != nil && r.ws.GetReadOnly()) {
		return nil, nil, nil, unixfs_errors.ErrReadOnly
	}
	ts := time.Now()

	// A detached filesystem publishes the file when its content ends, and has no
	// World root for the barriers to protect.
	if r.ws == nil || r.objKey == "" {
		handle, err := r.handle.Clone(ctx)
		if err != nil {
			return nil, nil, nil, err
		}
		return func(rdr io.Reader) error {
				return handle.MknodWithContent(ctx, name, nodeType, size, rdr, mode, ts)
			}, func() error {
				r.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) { broadcast() })
				return nil
			}, handle.Release, nil
	}

	// Refuse a parent that is not a directory before reading the content.
	if err := r.requireDirectory(ctx); err != nil {
		return nil, nil, nil, err
	}

	// A World filesystem stages the content, then publishes one new entry.
	batch := unixfs_world.NewBatchFSWriter(r.ws, r.objKey, r.fsType, "")
	return func(rdr io.Reader) error {
			if err := batch.ExpectMissing(r.path, name); err != nil {
				return err
			}
			return batch.AddFile(ctx, r.path, name, nodeType, size, rdr, mode, ts)
		}, func() error {
			// Publish onto the current root under both barriers.
			releaseTree, err := r.lockTree(ctx)
			if err != nil {
				return err
			}
			defer releaseTree()
			err = r.publishBatchLocked(ctx, batch, false)

			// Report a taken name as a per file create does.
			var conflict *unixfs_world.FileConflictError
			if errors.As(err, &conflict) {
				return unixfs_errors.ErrExist
			}
			return err
		}, batch.Release, nil
}

// requireDirectory returns ErrNotDirectory unless this handle is a directory.
func (r *FSHandleResource) requireDirectory(ctx context.Context) error {
	// Read the type of the node under the read barrier.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return err
	}
	defer releaseHandle()
	nt, err := handle.GetNodeType(ctx)
	if err != nil {
		return err
	}
	if !nt.GetIsDirectory() {
		return unixfs_errors.ErrNotDirectory
	}
	return nil
}

// Readlink reads the target of a symbolic link at this handle.
func (r *FSHandleResource) Readlink(ctx context.Context, req *s4wave_unixfs.HandleReadlinkRequest) (*s4wave_unixfs.HandleReadlinkResponse, error) {
	// Borrow the symbolic link handle while the resource tree read barrier is held.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Read the symbolic link target from the borrowed handle.
	parts, isAbsolute, err := handle.Readlink(ctx, "")
	if err != nil {
		return nil, err
	}
	return &s4wave_unixfs.HandleReadlinkResponse{
		Target: unixfs.JoinLinkTarget(parts, isAbsolute),
	}, nil
}

// Clone creates a copy of this handle pointing to the same location.
func (r *FSHandleResource) Clone(ctx context.Context, req *s4wave_unixfs.HandleCloneRequest) (*s4wave_unixfs.HandleCloneResponse, error) {
	// Borrow the filesystem handle while the resource tree read barrier is held.
	handle, releaseHandle, err := r.borrowHandle(ctx)
	if err != nil {
		return nil, err
	}
	defer releaseHandle()

	// Clone the handle at its current filesystem location.
	clonedHandle, err := handle.Clone(ctx)
	if err != nil {
		return nil, err
	}

	// Register the cloned handle as a child resource.
	resourceID, err := r.registerChildResource(ctx, clonedHandle, r.path)
	if err != nil {
		return nil, err
	}

	return &s4wave_unixfs.HandleCloneResponse{
		ResourceId: resourceID,
	}, nil
}

// dirEntryFromCursor copies the entry and reports whether its listing supplied metadata.
func dirEntryFromCursor(ent unixfs.FSCursorDirent) (*s4wave_unixfs.DirEntry, bool) {
	// Fill the identity carried by every directory listing.
	entry := &s4wave_unixfs.DirEntry{
		Name:      ent.GetName(),
		IsDir:     ent.GetIsDirectory(),
		IsSymlink: ent.GetIsSymlink(),
	}

	// Use server-side listing metadata without opening a cursor for each file.
	remote, ok := ent.(*unixfs_rpc.FSCursorDirent)
	if !ok || remote.GetInfo().SizeVT() == 0 {
		return entry, false
	}
	info := remote.GetInfo()
	if mt := info.GetModTime(); mt != nil {
		entry.Size = info.GetSize()
		entry.Mode = info.GetMode()
		entry.ModTime = mt.AsTime().Unix()
	}
	return entry, true
}

// readEntryInfo sets the size, modification time and mode of entry from the
// child node of handle identified by entry, reading that one node.
func readEntryInfo(ctx context.Context, handle *unixfs.FSHandle, entry *s4wave_unixfs.DirEntry) error {
	// Read the child's node.
	child, err := handle.Lookup(ctx, entry.GetName())
	if err != nil {
		return err
	}
	defer child.Release()
	info, err := child.GetFileInfo(ctx)
	if err != nil {
		return err
	}

	// Copy its info into the entry.
	if info.Size() >= 0 {
		entry.Size = uint64(info.Size()) //nolint:gosec // file-info sizes are non-negative at this boundary.
	}
	entry.ModTime = info.ModTime().Unix()
	entry.Mode = uint32(info.Mode())
	return nil
}

// nodeRefer is implemented by cursor ops and directory entries that expose the
// block reference of their node.
type nodeRefer interface {
	// GetNodeRef returns the block reference of the node, or nil if unknown.
	GetNodeRef() *block.BlockRef
}

// watchDirent is one entry of a watched directory.
type watchDirent struct {
	// DirEntry is the entry's name and type, and, once read, its node info.
	*s4wave_unixfs.DirEntry
	// ref is the block reference of the entry's node, or nil when the directory
	// does not expose one.
	ref *block.BlockRef
	// listedInfo reports whether the serving filesystem supplied this entry's metadata.
	listedInfo bool
}

// readWatchEntries reads the directory's block reference and, unless it equals
// prevRef, all of its entries in one access of the directory node. changed is
// false when the listing was skipped.
func readWatchEntries(
	ctx context.Context,
	handle *unixfs.FSHandle,
	prevRef *block.BlockRef,
) (entries []watchDirent, ref *block.BlockRef, changed bool, err error) {
	err = handle.AccessOps(ctx, func(_ unixfs.FSCursor, ops unixfs.FSCursorOps) error {
		// Skip the listing while the directory subtree is unchanged.
		entries, ref, changed = nil, nil, true
		if refer, ok := ops.(nodeRefer); ok {
			ref = refer.GetNodeRef()
		}
		if !ref.GetEmpty() && ref.EqualsRef(prevRef) {
			changed = false
			return nil
		}

		// Read every entry of the changed directory, copying the node
		// reference out of the directory node.
		return ops.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
			// Retain the entry's listing metadata and, when present, its block reference.
			entry, listedInfo := dirEntryFromCursor(ent)
			wd := watchDirent{DirEntry: entry, listedInfo: listedInfo}
			if refer, ok := ent.(nodeRefer); ok {
				wd.ref = refer.GetNodeRef().Clone()
			}
			entries = append(entries, wd)
			return nil
		})
	})
	return entries, ref, changed, err
}

// WatchReaddir watches directory entries. The first response holds the whole
// listing, and each later response holds the entries a change added or changed
// and the names the change removed.
//
// An object-backed watch keeps one cursor, which applies each World object
// revision in place, and lists the directory only when its block reference
// changes. Each entry carries the info of its node. The watch reads the info
// again only when the entry's node reference changes.
func (r *FSHandleResource) WatchReaddir(req *s4wave_unixfs.HandleWatchReaddirRequest, strm s4wave_unixfs.SRPCFSHandleResourceService_WatchReaddirStream) error {
	// Read the listing after each change and send what changed.
	ctx := strm.Context()
	var w readdirWatch
	return r.watchChanges(
		ctx,
		func(handle *unixfs.FSHandle) error {
			_, err := w.read(ctx, handle)
			return err
		},
		func() error {
			resp, ok := w.diff()
			if !ok {
				return nil
			}
			return strm.Send(resp)
		},
	)
}

// readdirWatch is the listing one WatchReaddir stream has read and sent.
type readdirWatch struct {
	// dirRef is the block reference of the directory node last listed.
	dirRef *block.BlockRef
	// entries are the entries last listed, with their node info, in directory
	// order.
	entries []watchDirent
	// listed is set when a read listed the directory since the last diff.
	listed bool
	// sent are the entries last sent, by name, or nil before the first
	// response.
	sent map[string]*s4wave_unixfs.DirEntry
}

// read lists the directory at handle unless its node is unchanged, and returns
// how many entry nodes it read. An entry keeps the info last read while its
// node reference is unchanged, so only a new or changed entry costs a node
// read. A failed read leaves w unchanged.
func (w *readdirWatch) read(ctx context.Context, handle *unixfs.FSHandle) (int, error) {
	// List the directory only when its block reference changed.
	entries, ref, changed, err := readWatchEntries(ctx, handle, w.dirRef)
	if err != nil || !changed {
		return 0, err
	}

	// Reuse unchanged block entries and read a node only for missing metadata.
	var prev map[string]watchDirent
	var reads int
	for i, ent := range entries {
		if ent.listedInfo {
			continue
		}
		if !ent.ref.GetEmpty() {
			if prev == nil {
				prev = make(map[string]watchDirent, len(w.entries))
				for _, old := range w.entries {
					prev[old.GetName()] = old
				}
			}
			if old, ok := prev[ent.GetName()]; ok && ent.ref.EqualsRef(old.ref) {
				entries[i] = old
				continue
			}
		}
		reads++
		if err := readEntryInfo(ctx, handle, ent.DirEntry); err != nil {
			if errors.Is(err, unixfs_errors.ErrReleased) || ctx.Err() != nil {
				return reads, err
			}
			// Send the entry without its info, and read it again next time.
			entries[i].ref = nil
		}
	}
	w.dirRef, w.entries, w.listed = ref, entries, true
	return reads, nil
}

// diff returns the response that carries the receiver from the entries last
// sent to the entries last listed, and false when there is nothing to send.
func (w *readdirWatch) diff() (*s4wave_unixfs.HandleWatchReaddirResponse, bool) {
	// Only a new listing can hold a change.
	if !w.listed {
		return nil, false
	}
	w.listed = false

	// Send each entry that is new or differs from the one sent.
	first := w.sent == nil
	resp := &s4wave_unixfs.HandleWatchReaddirResponse{}
	sent := make(map[string]*s4wave_unixfs.DirEntry, len(w.entries))
	for _, ent := range w.entries {
		name := ent.GetName()
		sent[name] = ent.DirEntry
		if old, ok := w.sent[name]; !ok || (old != ent.DirEntry && !old.EqualVT(ent.DirEntry)) {
			resp.Entries = append(resp.Entries, ent.DirEntry)
		}
	}

	// Remove each name the listing no longer holds.
	for name := range w.sent {
		if _, ok := sent[name]; !ok {
			resp.Removed = append(resp.Removed, name)
		}
	}
	slices.Sort(resp.Removed)
	w.sent = sent
	return resp, first || len(resp.Entries) != 0 || len(resp.Removed) != 0
}

// watchChanges calls read with an independent handle on the resource's
// directory, then publish, and repeats both after each change until ctx ends or
// either fails. read runs under the resource tree read barrier, and publish
// runs outside it.
func (r *FSHandleResource) watchChanges(
	ctx context.Context,
	read func(handle *unixfs.FSHandle) error,
	publish func() error,
) error {
	// Open an independent watch handle.
	watchHandle, fsCursor, err := r.newWatchHandle(ctx)
	if err != nil {
		return err
	}
	defer func() { watchHandle.Release() }()

	for {
		// Capture the change notifications before reading the directory.
		var localCh, cursorCh <-chan struct{}
		r.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			localCh = getWaitCh()
		})
		if fsCursor != nil {
			cursorCh = fsCursor.GetChangeCh()
		}
		if fsCursor == nil {
			cursor, _, err := watchHandle.GetOps(ctx)
			if err != nil {
				return err
			}
			cursorCh = unixfs_rpc_client.CursorChangeCh(cursor)
		}

		// Replace a cursor released by a World object change beyond its root.
		if fsCursor != nil && fsCursor.CheckReleased() {
			nextHandle, nextCursor, err := r.newObjectFSHandle(ctx)
			if err != nil {
				return err
			}
			watchHandle.Release()
			watchHandle, fsCursor = nextHandle, nextCursor
			continue
		}

		// Read while the resource tree read barrier is held, and retry a read
		// that the cursor's release interrupted.
		releaseBarrier, err := r.handleMtx.Lock(ctx, false)
		if err != nil {
			return err
		}
		err = read(watchHandle)
		releaseBarrier()
		if errors.Is(err, unixfs_errors.ErrReleased) && fsCursor != nil && fsCursor.CheckReleased() {
			continue
		}
		if err != nil {
			return err
		}

		// Publish once the resource tree shows what the watch read. The tree
		// follows the World on its own cursor, and a client that learns of a
		// change reads it through the tree at once.
		if err := r.awaitStorage(ctx); err != nil {
			return err
		}
		if err := publish(); err != nil {
			return err
		}

		// Wait for a local change or a change applied to the watch cursor.
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-localCh:
		case <-cursorCh:
		}
	}
}

// newWatchHandle opens an independent handle for a watch. The World
// cursor is nil for a handle with no backing World object.
func (r *FSHandleResource) newWatchHandle(ctx context.Context) (*unixfs.FSHandle, *unixfs_world.FSCursor, error) {
	// Watch an object-backed directory on its own World cursor.
	if r.ws != nil && r.objKey != "" {
		return r.newObjectFSHandle(ctx)
	}

	// Clone a detached handle under the resource tree read barrier.
	releaseBarrier, err := r.handleMtx.Lock(ctx, false)
	if err != nil {
		return nil, nil, err
	}
	defer releaseBarrier()
	handle, err := r.handle.Clone(ctx)
	return handle, nil, err
}

// _ is a type assertion
var _ s4wave_unixfs.SRPCFSHandleResourceServiceServer = (*FSHandleResource)(nil)
