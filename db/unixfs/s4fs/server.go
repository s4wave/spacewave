package unixfs_s4fs

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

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
	// mtx guards inodes and nextInode.
	mtx sync.RWMutex
	// inodes maps active inode IDs to their open FSHandles.
	inodes map[uint64]*unixfs.FSHandle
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
	if workers < 1 {
		workers = 4
	}
	handle, err := unixfs.NewFSHandle(root)
	if err != nil {
		return nil, err
	}
	s := &Server{
		root:      handle,
		workers:   workers,
		inodes:    map[uint64]*unixfs.FSHandle{RootInode: handle},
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

// Close releases all tracked inode handles.
func (s *Server) Close() {
	// Release every open handle and clear the inode table.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	for id, h := range s.inodes {
		h.Release()
		delete(s.inodes, id)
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
		wg.Add(1)
		go func() {
			defer wg.Done()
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
		}()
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

// clampSize converts a non-negative file size to uint64, clamping negatives to 0.
func clampSize(n int64) uint64 {
	if n <= 0 {
		return 0
	}
	return uint64(n)
}

// mapError translates UnixFS errors into s4fs wire error codes.
func mapError(err error) ErrCode {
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
