package unixfs_s4fs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// Server serves concurrent s4fs kernel requests over a unixfs.FSCursor root.
// It enforces S4FSProtocol.tla's invariants: generation-checked requests,
// concurrent worker queues, page-cache hints only on ErrOK, and disconnect
// draining that wakes every pending request with ErrIO. Its replies carry the
// versions S4FSFreshness.tla validates the kernel's caches with.
type Server struct {
	// root is the mounted root FSHandle (inode 1).
	root *unixfs.FSHandle
	// workers is the number of concurrent request workers.
	workers int
	// gen is the active session generation (starts at 1, increments on reconnect).
	gen atomic.Uint64
	// readOnly refuses mutating operations with ErrROFS when true (default false).
	readOnly atomic.Bool
	// changes counts changes of the tree.
	changes *changes
	// inodes maps inode numbers to paths and open handles.
	inodes *inodeTable
	// moves is held by a rename and shared by every other request. A rename gives
	// the files it moves new nodes. A write buffered on an old node would be lost,
	// and an open handle of a replaced file would lead to the new one.
	moves sync.RWMutex
	// waiting counts the requests, and the handles Close releases, that have not
	// ended.
	waiting atomic.Int64
	// ended counts those that have.
	ended atomic.Int64
	// abort ends the commits of buffered writes that no request asked for.
	abort context.CancelFunc
}

// NewServer constructs an s4fs userspace server over root with workers
// concurrent request handlers.
func NewServer(root unixfs.FSCursor, workers int) (*Server, error) {
	// Validate the root cursor and wrap it in an FSHandle.
	if root == nil {
		return nil, errors.New("s4fs: root cursor is required")
	}
	handle, err := unixfs.NewFSHandle(root)
	if err != nil {
		return nil, err
	}
	return NewServerFromHandle(handle, workers)
}

// NewServerFromHandle constructs an s4fs userspace server over an existing
// root FSHandle. Close releases all child handles created by lookups.
func NewServerFromHandle(handle *unixfs.FSHandle, workers int) (*Server, error) {
	// Validate the root handle and initialize the inode table.
	if handle == nil {
		return nil, errors.New("s4fs: root handle is required")
	}
	if workers < 1 {
		workers = 4
	}
	ctx, abort := context.WithCancel(context.Background())
	handle.SetFlushContext(ctx)
	s := &Server{
		root:    handle,
		workers: workers,
		changes: newChanges(handle),
		inodes:  newInodeTable(handle, maxOpenHandles),
		abort:   abort,
	}
	s.gen.Store(1)
	return s, nil
}

// Generation returns the server's current session generation.
func (s *Server) Generation() uint64 {
	return s.gen.Load()
}

// BumpGeneration advances the session generation for a reconnected mount,
// invalidating any request tagged with an older generation.
func (s *Server) BumpGeneration() uint64 {
	return s.gen.Add(1)
}

// SetReadOnly switches the server between read/write (false, default) and
// read-only (true, for frozen system roots).
func (s *Server) SetReadOnly(ro bool) {
	s.readOnly.Store(ro)
}

// Progress returns how many requests wait for the tree now and how many have
// ended. Close counts each handle it releases as a request. A server is stuck
// while some wait and none ends.
func (s *Server) Progress() (waiting, ended int64) {
	return s.waiting.Load(), s.ended.Load()
}

// Abort gives up the buffered writes that no request is storing. A Close that
// waits for a store that never answers returns, and later ones do not wait. The
// caller ends the requests themselves through the context it gave Serve.
func (s *Server) Abort() {
	s.abort()
}

// LostWrites returns the first error of a write the server accepted and could not
// store since the last sync of the whole tree or call, or nil. After Close it
// covers every write.
func (s *Server) LostWrites() error {
	return s.inodes.takeLost()
}

// SyncGeneration advances the server generation to gen when gen is newer,
// keeping the userspace server aligned with /dev/s4fs across reconnects.
func (s *Server) SyncGeneration(gen uint64) {
	// Monotonically advance generation so older generations stay rejected.
	for {
		cur := s.gen.Load()
		if gen <= cur {
			return
		}
		if s.gen.CompareAndSwap(cur, gen) {
			return
		}
	}
}

// Close releases the child handles, which stores their buffered writes. The
// caller keeps the root handle.
func (s *Server) Close() {
	s.changes.close()
	s.inodes.close(func(h *unixfs.FSHandle) {
		defer s.begin()()
		h.Release()
	})
}

// begin counts a request until the returned function runs.
func (s *Server) begin() (end func()) {
	// Count it as waiting, and later as ended.
	s.waiting.Add(1)
	return func() {
		s.ended.Add(1)
		s.waiting.Add(-1)
	}
}

// Serve runs concurrent worker goroutines reading from reqs and writing to
// resps until ctx is canceled or reqs is closed. On disconnect/cancel, every
// remaining queued request in reqs is drained with ErrIO and Cacheable=false
// so no waiting kernel reader deadlocks.
func (s *Server) Serve(ctx context.Context, reqs <-chan Request, resps chan<- Response) {
	// Start concurrent workers to handle requests in parallel.
	var wg sync.WaitGroup
	for range s.workers {
		wg.Go(func() {
			for {
				select {
				case <-ctx.Done():
					return
				case req, ok := <-reqs:
					if !ok {
						return
					}
					resps <- s.Handle(ctx, req)
				}
			}
		})
	}
	wg.Wait()

	// Drain any queued requests left behind after cancel with ErrIO.
	for {
		select {
		case req, ok := <-reqs:
			if !ok {
				return
			}
			resps <- Response{ID: req.ID, Gen: req.Gen, Err: ErrIO}
		default:
			return
		}
	}
}

// Handle executes one s4fs Request against the mounted UnixFS tree.
func (s *Server) Handle(ctx context.Context, req Request) Response {
	// Refuse frames that did not decode, requests of a stale session generation
	// or after a disconnect, and writes to a read-only mount.
	switch {
	case req.Op == 0:
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL}
	case req.Gen != s.gen.Load():
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrSTALE}
	case ctx.Err() != nil:
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrIO}
	case s.readOnly.Load() && req.Op.mutates():
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS}
	}

	// Run the operation. Only ErrOK replies are cacheable.
	defer s.begin()()
	var resp Response
	var err error
	if req.Op == OpRename {
		resp, err = s.handleRename(ctx, &req)
	} else {
		resp, err = s.handleShared(ctx, &req)
	}
	resp.ID, resp.Gen, resp.Err = req.ID, req.Gen, mapError(err)
	resp.Cacheable = err == nil
	return resp
}

// handleShared runs any operation but a rename on the inode req.Inode. It holds
// off renames from before it opens the inode's handle. A handle names a path, so
// one that outlives a rename could be the handle of another file.
func (s *Server) handleShared(ctx context.Context, req *Request) (Response, error) {
	// Open the inode and run the operation.
	s.moves.RLock()
	defer s.moves.RUnlock()
	var resp Response
	h, done, err := s.inodes.open(ctx, req.Inode)
	if err == nil {
		resp, err = s.handle(ctx, req, h)
		done()
	}

	// A file someone removed has nothing to store. The count still tells which
	// writes were lost, since a file moved outside the mount looks the same.
	if (req.Op == OpFlush || req.Op == OpFsync) && errors.Is(err, unixfs_errors.ErrNotExist) {
		return Response{Lost: s.inodes.lostWrites(req.Inode)}, nil
	}
	return resp, err
}

// handle runs the operation of req on h, the handle of req.Inode. The caller
// shares moves.
func (s *Server) handle(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	switch req.Op {
	case OpLookup:
		return s.handleLookup(ctx, req, h)
	case OpGetAttr:
		return s.handleGetAttr(ctx, req, h)
	case OpReadDir:
		return s.handleReadDir(ctx, req, h)
	case OpReadPage:
		return s.handleReadPage(ctx, req, h)
	case OpWritePage:
		return s.handleWritePage(ctx, req, h)
	case OpFsync, OpFlush:
		return s.handleStore(ctx, req, h)
	case OpCreate:
		return s.handleMknod(ctx, req, h, unixfs.NewFSCursorNodeType_File())
	case OpMkdir:
		return s.handleMknod(ctx, req, h, unixfs.NewFSCursorNodeType_Dir())
	case OpUnlink:
		return s.handleUnlink(ctx, req, h)
	case OpTruncate:
		if req.Offset < 0 {
			return Response{}, errInvalid
		}
		return Response{Size: uint64(req.Offset)}, h.Truncate(ctx, uint64(req.Offset), req.modTime())
	case OpReadlink:
		target, err := readlink(ctx, h)
		return Response{Data: []byte(target)}, err
	case OpSymlink:
		return s.handleSymlink(ctx, req, h)
	case OpSetAttr:
		return s.handleSetAttr(ctx, req, h)
	default:
		return Response{}, errInvalid
	}
}

// handleLookup resolves req.Name inside directory h. The reply carries the
// versions of the entry and of the directory from one revision of the tree, and
// a missing entry's reply carries the directory's.
func (s *Server) handleLookup(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Read the directory's version, the entry and its attributes.
	var resp Response
	var child *unixfs.FSHandle
	stable, err := s.changes.snapshot(ctx, func(epoch uint64) error {
		// Start over from the version of the directory.
		resp = Response{}
		if child != nil {
			child.Release()
			child = nil
		}
		var err error
		if resp.ParentVersion, err = nodeVersion(ctx, h, epoch); err != nil {
			return err
		}
		if child, err = h.Lookup(ctx, req.Name); err != nil {
			child = nil
			return err
		}
		return readAttrs(ctx, child, epoch, &resp)
	})
	if !stable {
		resp.Version, resp.ParentVersion = 0, 0
	}
	if err != nil {
		if child != nil {
			child.Release()
		}
		return Response{ParentVersion: resp.ParentVersion}, err
	}

	// Give the entry its inode number.
	id, done := s.inodes.register(childKey{parent: req.Inode, name: req.Name}, resp.Mode.Type(), child)
	done()
	resp.Inode, resp.Lost = id, s.inodes.lostWrites(id)
	return resp, nil
}

// handleGetAttr returns the attributes and version of h.
func (s *Server) handleGetAttr(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	var resp Response
	stable, err := s.changes.snapshot(ctx, func(epoch uint64) error {
		resp = Response{Inode: req.Inode}
		return readAttrs(ctx, h, epoch, &resp)
	})
	if !stable {
		resp.Version = 0
	}
	return resp, err
}

// handleReadDir lists the entries of directory h whose names follow req.Name in
// byte order. The reply holds as many as fit and one more. Each reply continues
// after a name instead of a position, so a listing that takes several requests
// has every entry that stayed in the directory once, whatever was added or
// removed meanwhile, and ends at the last name.
//
// Each request reads the whole directory, because a cursor may list in any order.
func (s *Server) handleReadDir(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Read the entries still to send.
	var resp Response
	stable, err := s.changes.snapshot(ctx, func(epoch uint64) error {
		// Read the version of the listing.
		resp = Response{}
		var err error
		if resp.Version, err = nodeVersion(ctx, h, epoch); err != nil {
			return err
		}
		return h.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
			// Leave out entries already sent and names the kernel cannot hold.
			name := ent.GetName()
			if name <= req.Name || len(name) >= WireMaxName {
				return nil
			}
			resp.Entries = append(resp.Entries, Dirent{
				Name:      name,
				IsDir:     ent.GetIsDirectory(),
				IsFile:    ent.GetIsFile(),
				IsSymlink: ent.GetIsSymlink(),
			})
			return nil
		})
	})
	if !stable {
		resp.Version = 0
	}

	// Keep the first names that exceed the reply.
	slices.SortFunc(resp.Entries, func(a, b Dirent) int { return strings.Compare(a.Name, b.Name) })
	size := 0
	for i, ent := range resp.Entries {
		if size += direntHeader + len(ent.Name); size > WireMaxPageData {
			resp.Entries = resp.Entries[:i+1]
			break
		}
	}
	return resp, err
}

// handleReadPage reads up to req.Size bytes at req.Offset from regular file h.
func (s *Server) handleReadPage(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Reject a range the wire cannot carry.
	if req.Offset < 0 || req.Size > WireMaxPageData {
		return Response{}, errInvalid
	}

	// Read the bytes and the version they belong to.
	var resp Response
	buf := make([]byte, req.Size)
	stable, err := s.changes.snapshot(ctx, func(epoch uint64) error {
		// Read the version first, which commits buffered writes.
		version, err := nodeVersion(ctx, h, epoch)
		if err != nil {
			return err
		}
		n, err := h.ReadAt(ctx, req.Offset, buf)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		resp = Response{Version: version, Data: buf[:n]}
		return nil
	})
	if !stable {
		resp.Version = 0
	}
	return resp, err
}

// handleWritePage buffers or stores the bytes of req in file h.
func (s *Server) handleWritePage(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Count the write if it is accepted now and cannot be stored later.
	if req.Offset < 0 {
		return Response{}, errInvalid
	}
	if err := h.OnWriteLost(ctx, func(err error) { s.inodes.writeLost(req.Inode, err) }); err != nil {
		return Response{}, err
	}
	err := h.WriteAt(ctx, req.Offset, req.Data, req.modTime())
	return Response{Lost: s.inodes.lostWrites(req.Inode)}, err
}

// handleStore stores the writes buffered for file h, or for the whole tree with
// OpFsync. A write that could not be stored is not an error of this request,
// because another request may have met the failure. The reply for a file has its
// count of lost writes instead, and the reply for the root the first error since
// the last one.
func (s *Server) handleStore(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// A read-only mount buffers nothing.
	if s.readOnly.Load() {
		return Response{}, nil
	}

	// Commit the writes. They stay buffered only when ctx ends first. Any other
	// error comes after the commit and says nothing about them.
	var err error
	if req.Op == OpFlush {
		err = h.AccessOps(ctx, func(unixfs.FSCursor, unixfs.FSCursorOps) error { return nil })
	} else {
		err = h.Sync(ctx)
	}
	if err != nil && ctx.Err() != nil {
		return Response{}, err
	}

	// Report what was lost.
	if req.Inode == RootInode {
		return Response{}, s.inodes.takeLost()
	}
	return Response{Lost: s.inodes.lostWrites(req.Inode)}, nil
}

// handleMknod creates req.Name inside directory h and returns its inode.
func (s *Server) handleMknod(ctx context.Context, req *Request, h *unixfs.FSHandle, kind unixfs.FSCursorNodeType) (Response, error) {
	if err := h.Mknod(ctx, true, []string{req.Name}, kind, req.Mode, req.modTime()); err != nil {
		return Response{}, err
	}
	return s.handleLookup(ctx, req, h)
}

// handleSymlink creates the link req.Name to the target req.Data inside
// directory h and returns its inode.
func (s *Server) handleSymlink(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Store the target's components as written. The store refuses empty ones,
	// which name the same directory as the component before them.
	target := string(req.Data)
	parts := strings.FieldsFunc(target, func(r rune) bool { return r == unixfs.PathSeparator })
	if len(parts) == 0 {
		parts = []string{"."}
	}
	isAbs := strings.HasPrefix(target, string(unixfs.PathSeparator))
	if err := h.Symlink(ctx, true, req.Name, parts, isAbs, req.modTime()); err != nil {
		return Response{}, err
	}
	return s.handleLookup(ctx, req, h)
}

// handleUnlink removes the entry req.Name from directory h.
func (s *Server) handleUnlink(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Remove the entry and forget its inode.
	if err := h.RemoveEntry(ctx, req.Name, req.modTime()); err != nil {
		return Response{}, err
	}
	s.inodes.remove(childKey{parent: req.Inode, name: req.Name})
	return Response{}, nil
}

// handleRename moves req.Name from the directory inode req.Inode to the directory
// inode req.Offset with the new name req.Data.
func (s *Server) handleRename(ctx context.Context, req *Request) (Response, error) {
	// Store most buffered writes while other requests still run.
	newName := string(req.Data)
	if req.Name == "" || newName == "" || req.Offset <= 0 {
		return Response{}, errInvalid
	}
	if err := s.inodes.root.Sync(ctx); err != nil {
		return Response{}, err
	}

	// Store what they buffered meanwhile once none runs.
	s.moves.Lock()
	defer s.moves.Unlock()
	if err := s.inodes.root.Sync(ctx); err != nil {
		return Response{}, err
	}

	// Open both directories.
	h, release, err := s.inodes.open(ctx, req.Inode)
	if err != nil {
		return Response{}, err
	}
	defer release()
	dest, done, err := s.inodes.open(ctx, uint64(req.Offset))
	if err != nil {
		return Response{}, err
	}
	defer done()

	// Move the entry and keep its inode number.
	if err := h.RenameEntry(ctx, req.Name, dest, newName, req.modTime()); err != nil {
		return Response{}, err
	}
	s.inodes.rename(childKey{parent: req.Inode, name: req.Name}, childKey{parent: uint64(req.Offset), name: newName})
	return Response{}, nil
}

// handleSetAttr stores the attributes of h that req.Size marks.
func (s *Server) handleSetAttr(ctx context.Context, req *Request, h *unixfs.FSHandle) (Response, error) {
	// Store the modification time, or read the one to keep.
	mtime := req.modTime()
	if req.Size&SetAttrMtime != 0 {
		if err := h.SetModTimestamp(ctx, mtime); err != nil {
			return Response{}, err
		}
	} else {
		info, err := h.GetFileInfo(ctx)
		if err != nil {
			return Response{}, err
		}
		mtime = info.ModTime()
	}

	// Store the permission bits, which also stores a modification time.
	if req.Size&SetAttrMode == 0 {
		return Response{}, nil
	}
	return Response{}, h.SetPermissions(ctx, req.Mode, mtime)
}

// readAttrs reads the attributes and version of h into resp.
func readAttrs(ctx context.Context, h *unixfs.FSHandle, epoch uint64, resp *Response) error {
	// Read the version first, which commits buffered writes.
	var err error
	if resp.Version, err = nodeVersion(ctx, h, epoch); err != nil {
		return err
	}
	info, err := h.GetFileInfo(ctx)
	if err != nil {
		return err
	}
	resp.Mode, resp.Mtime = info.Mode(), info.ModTime()
	resp.Size = uint64(max(info.Size(), 0))

	// A link's size is the length of the target Readlink returns.
	if resp.Mode&fs.ModeSymlink != 0 {
		target, err := readlink(ctx, h)
		if err != nil {
			return err
		}
		resp.Size = uint64(len(target))
	}
	return nil
}

// readlink returns the target of the symbolic link h.
func readlink(ctx context.Context, h *unixfs.FSHandle) (string, error) {
	// Join the stored components.
	parts, isAbs, err := h.Readlink(ctx, "")
	if err != nil {
		return "", err
	}
	return unixfs.JoinLinkTarget(parts, isAbs), nil
}

// errInvalid reports a request with an unusable field.
var errInvalid = errors.New("s4fs: invalid request")

// errorCodes maps UnixFS errors to wire error codes, first match first.
var errorCodes = []struct {
	// err is the error errors.Is matches.
	err error
	// code is its wire code.
	code ErrCode
}{
	{unixfs_errors.ErrExist, ErrEXIST},
	{unixfs_errors.ErrNotExist, ErrNOENT},
	{unixfs_errors.ErrCrossFsRename, ErrXDEV},
	{unixfs_errors.ErrNotDirectory, ErrNOTDIR},
	{unixfs_errors.ErrNotEmpty, ErrNOTEMPTY},
	{unixfs_errors.ErrReadOnly, ErrROFS},
	{unixfs_errors.ErrReleased, ErrSTALE},
	{unixfs_errors.ErrMoveToSelf, ErrINVAL},
	{unixfs_errors.ErrNotSymlink, ErrINVAL},
	{unixfs_errors.ErrEmptyPath, ErrINVAL},
	{unixfs_block.ErrDirectoryNameInvalidUTF8, ErrINVAL},
	{errInvalid, ErrINVAL},
}

// mapError returns the wire code of err, ErrOK for nil and ErrIO for an error
// without its own code.
func mapError(err error) ErrCode {
	if err == nil {
		return ErrOK
	}
	for _, known := range errorCodes {
		if errors.Is(err, known.err) {
			return known.code
		}
	}
	return ErrIO
}
