package unixfs_s4fs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"sync"
	"sync/atomic"
	"time"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// childKey identifies a child entry by parent inode and basename.
type childKey struct {
	parent uint64
	name   string
}

// Server serves concurrent s4fs kernel requests over a unixfs.FSCursor root.
// It enforces S4FSProtocol.tla's invariants: generation-checked requests,
// concurrent worker queues, immutable page-cache hints only on ErrOK, and
// disconnect draining that wakes every pending request with ErrIO.
type Server struct {
	// root is the mounted root FSHandle (inode 1).
	root *unixfs.FSHandle
	// workers is the number of concurrent request workers.
	workers int
	// gen is the active session generation (starts at 1, increments on reconnect).
	gen atomic.Uint64
	// readOnly refuses mutating operations with ErrROFS when true (default false).
	readOnly atomic.Bool
	// mtx guards inodes and nextInode.
	mtx sync.RWMutex
	// inodes maps active inode IDs to their open FSHandles.
	inodes map[uint64]*unixfs.FSHandle
	// children maps (parentInode, name) to the active child inode ID.
	children map[childKey]uint64
	// nextInode allocates monotonic inode numbers starting at 2.
	nextInode uint64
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
	s := &Server{
		root:      handle,
		workers:   workers,
		inodes:    map[uint64]*unixfs.FSHandle{RootInode: handle},
		children:  map[childKey]uint64{},
		nextInode: RootInode + 1,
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

// Close releases all tracked child inode handles (leaving a borrowed root
// handle owned by the caller when CloseWithRoot is not used).
func (s *Server) Close() {
	// Release every tracked handle and clear the inode table.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for id, h := range s.inodes {
		if id != RootInode {
			h.Release()
		}
		delete(s.inodes, id)
	}
	clear(s.children)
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
			resps <- Response{
				ID:        req.ID,
				Gen:       req.Gen,
				Err:       ErrIO,
				Cacheable: false,
			}
		default:
			return
		}
	}
}

// Handle executes one s4fs Request against the mounted UnixFS tree.
func (s *Server) Handle(ctx context.Context, req Request) Response {
	// Reject requests from a stale session generation.
	if req.Gen != s.gen.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrSTALE, Cacheable: false}
	}
	if ctx.Err() != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrIO, Cacheable: false}
	}

	// Resolve the target inode handle.
	s.mtx.RLock()
	h := s.inodes[req.Inode]
	s.mtx.RUnlock()
	if h == nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrNOENT, Cacheable: false}
	}

	// Dispatch by operation; only verified ErrOK replies set Cacheable=true.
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
	case OpFsync:
		return s.handleFsync(ctx, req, h)
	case OpCreate:
		return s.handleCreate(ctx, req, h)
	case OpMkdir:
		return s.handleMkdir(ctx, req, h)
	case OpUnlink:
		return s.handleUnlink(ctx, req, h)
	case OpTruncate:
		return s.handleTruncate(ctx, req, h)
	case OpReadlink:
		return s.handleReadlink(ctx, req, h)
	case OpRename:
		return s.handleRename(ctx, req, h)
	default:
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}
}

// handleLookup resolves req.Name inside parent handle h and allocates an inode.
func (s *Server) handleLookup(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Resolve the child handle and fetch its metadata.
	child, err := h.Lookup(ctx, req.Name)
	if err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	info, err := child.GetFileInfo(ctx)
	if err != nil {
		child.Release()
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}

	// Register the child inode and return its cacheable metadata.
	s.mtx.Lock()
	id := s.nextInode
	s.nextInode++
	s.inodes[id] = child
	s.children[childKey{parent: req.Inode, name: req.Name}] = id
	s.mtx.Unlock()
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Inode:     id,
		Mode:      info.Mode(),
		Size:      clampSize(info.Size()),
	}
}

// handleGetAttr returns the file mode and byte size for handle h.
func (s *Server) handleGetAttr(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Read inode attributes from the underlying FSHandle.
	info, err := h.GetFileInfo(ctx)
	if err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Inode:     req.Inode,
		Mode:      info.Mode(),
		Size:      clampSize(info.Size()),
	}
}

// handleReadDir lists directory entries for handle h.
func (s *Server) handleReadDir(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Collect directory entries from the handle.
	var entries []Dirent
	err := h.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		entries = append(entries, Dirent{
			Name:      ent.GetName(),
			IsDir:     ent.GetIsDirectory(),
			IsFile:    ent.GetIsFile(),
			IsSymlink: ent.GetIsSymlink(),
		})
		return nil
	})
	if err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Entries:   entries,
	}
}

// handleReadPage reads req.Size bytes at req.Offset from regular file h.
func (s *Server) handleReadPage(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Reject negative offsets before reading.
	if req.Offset < 0 {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}
	buf := make([]byte, req.Size)
	n, err := h.ReadAt(ctx, req.Offset, buf)
	if err != nil && !errors.Is(err, io.EOF) {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Data:      buf[:n],
	}
}

// handleWritePage flushes a dirty page payload at req.Offset to regular file h.
func (s *Server) handleWritePage(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Refuse writes on read-only mounts or negative offsets.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS, Cacheable: false}
	}
	if req.Offset < 0 {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}
	if err := h.WriteAt(ctx, req.Offset, req.Data, time.Now()); err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Size:      uint64(len(req.Data)),
	}
}

// handleFsync commits pending writes on handle h to durable storage.
func (s *Server) handleFsync(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Flush and sync handle h; a read-only mount succeeds trivially.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrOK, Cacheable: true}
	}
	if err := h.Sync(ctx); err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return Response{ID: req.ID, Gen: req.Gen, Err: ErrOK, Cacheable: true}
}

// handleCreate creates a regular file inside directory h and returns its inode.
func (s *Server) handleCreate(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Refuse mutations on read-only mounts or empty names.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS, Cacheable: false}
	}
	if req.Name == "" {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}
	mode := req.Mode
	if mode == 0 {
		mode = 0o644
	}
	if err := h.Mknod(ctx, true, []string{req.Name}, unixfs.NewFSCursorNodeType_File(), mode, time.Now()); err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return s.handleLookup(ctx, req, h)
}

// handleMkdir creates a subdirectory inside directory h and returns its inode.
func (s *Server) handleMkdir(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Refuse mutations on read-only mounts or empty names.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS, Cacheable: false}
	}
	if req.Name == "" {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}
	mode := req.Mode
	if mode == 0 {
		mode = 0o755
	}

	// Create the subdirectory in the underlying UnixFS handle.
	child, err := h.MkdirLookup(ctx, req.Name, mode, time.Now())
	if err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}

	// Register the new directory inode and return its attributes.
	s.mtx.Lock()
	id := s.nextInode
	s.nextInode++
	s.inodes[id] = child
	s.children[childKey{parent: req.Inode, name: req.Name}] = id
	s.mtx.Unlock()
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Inode:     id,
		Mode:      fs.ModeDir | mode,
	}
}

// handleUnlink removes a child entry from directory h.
func (s *Server) handleUnlink(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Refuse mutations on read-only mounts or empty names.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS, Cacheable: false}
	}
	if req.Name == "" {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}

	// Remove the child entry and release any cached child handle.
	if err := h.Remove(ctx, []string{req.Name}, time.Now()); err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	s.mtx.Lock()
	key := childKey{parent: req.Inode, name: req.Name}
	if childID, ok := s.children[key]; ok {
		delete(s.children, key)
		if ch := s.inodes[childID]; ch != nil {
			ch.Release()
			delete(s.inodes, childID)
		}
	}
	s.mtx.Unlock()
	return Response{ID: req.ID, Gen: req.Gen, Err: ErrOK, Cacheable: true}
}

// handleTruncate resizes regular file h to req.Offset bytes.
func (s *Server) handleTruncate(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Refuse mutations on read-only mounts or negative sizes.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS, Cacheable: false}
	}
	if req.Offset < 0 {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}
	if err := h.Truncate(ctx, uint64(req.Offset), time.Now()); err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	return Response{ID: req.ID, Gen: req.Gen, Err: ErrOK, Cacheable: true, Size: uint64(req.Offset)}
}

// handleReadlink reads the symlink target path for handle h.
func (s *Server) handleReadlink(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Read the target segments and reconstruct a POSIX path.
	parts, isAbs, err := h.Readlink(ctx, "")
	if err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	target := path.Join(parts...)
	if isAbs {
		target = "/" + target
	}
	return Response{
		ID:        req.ID,
		Gen:       req.Gen,
		Err:       ErrOK,
		Cacheable: true,
		Data:      []byte(target),
	}
}

// handleRename moves req.Name from directory h to newParent (req.Offset) with
// new name string(req.Data).
func (s *Server) handleRename(ctx context.Context, req Request, h *unixfs.FSHandle) Response {
	// Refuse mutations on read-only mounts or invalid names.
	if s.readOnly.Load() {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrROFS, Cacheable: false}
	}
	newName := string(req.Data)
	if req.Name == "" || newName == "" || req.Offset <= 0 {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrINVAL, Cacheable: false}
	}

	// Resolve the destination parent handle and child being moved.
	s.mtx.RLock()
	newParent := s.inodes[uint64(req.Offset)]
	s.mtx.RUnlock()
	if newParent == nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: ErrNOENT, Cacheable: false}
	}
	child, err := h.Lookup(ctx, req.Name)
	if err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	defer child.Release()

	// Perform the rename and update tracked child mappings.
	if err := child.Rename(ctx, newParent, newName, time.Now()); err != nil {
		return Response{ID: req.ID, Gen: req.Gen, Err: mapError(err), Cacheable: false}
	}
	s.mtx.Lock()
	oldKey := childKey{parent: req.Inode, name: req.Name}
	if childID, ok := s.children[oldKey]; ok {
		delete(s.children, oldKey)
		s.children[childKey{parent: uint64(req.Offset), name: newName}] = childID
	}
	s.mtx.Unlock()
	return Response{ID: req.ID, Gen: req.Gen, Err: ErrOK, Cacheable: true}
}

// clampSize converts a non-negative file size to uint64, clamping negatives to 0.
func clampSize(n int64) uint64 {
	if n <= 0 {
		return 0
	}
	return uint64(n)
}

// mapError translates UnixFS errors into s4fs wire error codes.
func mapError(err error) ErrCode {
	// Map known UnixFS sentinel errors to POSIX errnos.
	if errors.Is(err, unixfs_errors.ErrExist) {
		return ErrEXIST
	}
	if errors.Is(err, unixfs_errors.ErrNotExist) {
		return ErrNOENT
	}
	if errors.Is(err, unixfs_errors.ErrNotDirectory) {
		return ErrNOTDIR
	}
	if errors.Is(err, unixfs_errors.ErrReleased) {
		return ErrSTALE
	}
	return ErrIO
}
