package unixfs_v86fs

import (
	"context"
	"io/fs"
	"math"
	"sync"
	"time"

	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	"github.com/sirupsen/logrus"
)

// Server implements the V86fsService SRPC server.
// It relays v86fs operations from a browser VM to FSHandle storage.
type Server struct {
	// le logs relay dispatch and mount failures. Nil-safe when unset.
	le       *logrus.Entry
	resolver MountResolver

	mtx      sync.Mutex
	mounts   map[string]*MountEntry
	sessions map[*session]struct{}
}

// NewServer constructs a new v86fs relay server.
func NewServer(le *logrus.Entry, resolver MountResolver) *Server {
	return &Server{
		le:       le,
		resolver: resolver,
		mounts:   make(map[string]*MountEntry),
		sessions: make(map[*session]struct{}),
	}
}

// mountNotifyMsg builds the MOUNT_NOTIFY frame instructing the guest to
// auto-mount a runtime mount, or nil for the root mount. The root mount
// (guest path "/") is mounted by the kernel via root=v86fs during boot, not by
// a host push. Pushing MOUNT_NOTIFY for "/" during early boot races
// prepare_namespace and wedges the root mount, so the root is never notified.
func mountNotifyMsg(entry *MountEntry) *V86FsMessage {
	if entry == nil || entry.Path == "/" {
		return nil
	}
	return &V86FsMessage{
		Body: &V86FsMessage_MountNotify{
			MountNotify: &V86FsMountNotify{
				Name:      entry.Name,
				MountPath: entry.Path,
			},
		},
	}
}

// registerLocalSession enrolls a new local session and seeds its mount notifications
// before a mount update can find the session in the registry.
func (s *Server) registerLocalSession(sess *session) {
	s.mtx.Lock()
	s.sessions[sess] = struct{}{}
	for _, entry := range s.mounts {
		if msg := mountNotifyMsg(entry); msg != nil {
			sess.seedNotification(msg)
		}
	}
	s.mtx.Unlock()
}

// unregisterSession removes a session from future mount fanout snapshots.
func (s *Server) unregisterSession(sess *session) {
	s.mtx.Lock()
	delete(s.sessions, sess)
	s.mtx.Unlock()
}

// AddMount registers a dynamic mount and sends MOUNT_NOTIFY to active sessions.
func (s *Server) AddMount(name, path string, handle *unixfs.FSHandle) {

	// Store the mount entry and snapshot the sessions.
	entry := &MountEntry{Name: name, Path: path, Handle: handle}
	s.mtx.Lock()
	s.mounts[name] = entry
	sessions := make([]*session, 0, len(s.sessions))
	for sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.mtx.Unlock()

	// Notify each session of the new mount.
	msg := mountNotifyMsg(entry)
	if msg == nil {
		return
	}
	for _, sess := range sessions {
		sess.queueNotification(msg)
	}
}

// RemoveMount removes a dynamic mount and sends UMOUNT_NOTIFY to active sessions.
func (s *Server) RemoveMount(name string) {

	// Remove the mount entry and snapshot the sessions.
	s.mtx.Lock()
	entry := s.mounts[name]
	delete(s.mounts, name)
	sessions := make([]*session, 0, len(s.sessions))
	for sess := range s.sessions {
		sessions = append(sessions, sess)
	}
	s.mtx.Unlock()

	// Notify each session of the removed mount.
	if entry == nil {
		return
	}

	// Build the unmount notification message.
	msg := &V86FsMessage{
		Body: &V86FsMessage_UmountNotify{
			UmountNotify: &V86FsUmountNotify{
				MountPath: entry.Path,
			},
		},
	}
	for _, sess := range sessions {
		sess.queueNotification(msg)
	}
}

// ListMounts returns the current dynamic mount table.
func (s *Server) ListMounts() []*MountEntry {

	// Copy the mount table under the server lock.
	s.mtx.Lock()
	defer s.mtx.Unlock()
	result := make([]*MountEntry, 0, len(s.mounts))
	for _, entry := range s.mounts {
		result = append(result, entry)
	}
	return result
}

// resolveMountName resolves a mount name: dynamic table first, then fallback resolver.
func (s *Server) resolveMountName(ctx context.Context, name string) (*unixfs.FSHandle, error) {

	// Look up the mount in the dynamic table first.
	s.mtx.Lock()
	entry := s.mounts[name]
	s.mtx.Unlock()
	if entry != nil {
		return entry.Handle.Clone(ctx)
	}

	// Fall back to the resolver or report the mount as missing.
	if s.resolver != nil {
		return s.resolver(ctx, name)
	}
	return nil, unixfs_errors.ErrNotExist
}

// RelayV86Fs implements the bidirectional streaming RPC.
func (s *Server) RelayV86Fs(strm SRPCV86FsService_RelayV86FsStream) error {

	// Create the session state for the stream.
	sess := &session{
		server:  s,
		ctx:     strm.Context(),
		strm:    strm,
		inodes:  make(map[uint64]*inodeEntry),
		handles: make(map[uint64]*handleEntry),
	}

	// Register the session and snapshot the current mount table to seed
	// the session with MOUNT_NOTIFY frames for pre-registered mounts.
	s.mtx.Lock()
	s.sessions[sess] = struct{}{}
	seed := make([]*V86FsMessage, 0, len(s.mounts))
	for _, entry := range s.mounts {
		if msg := mountNotifyMsg(entry); msg != nil {
			seed = append(seed, msg)
		}
	}
	s.mtx.Unlock()

	// Seed the session with mount notifications.
	for _, msg := range seed {
		sess.queueNotification(msg)
	}

	// Deregister the session and release its handles on exit.
	defer func() {
		s.unregisterSession(sess)
		sess.cleanup()
	}()

	return sess.run()
}

// session tracks state for one RelayV86Fs stream.
type session struct {
	server *Server
	ctx    context.Context
	strm   SRPCV86FsService_RelayV86FsStream

	mtx       sync.Mutex
	inodeCtr  uint64
	handleCtr uint64
	inodes    map[uint64]*inodeEntry
	handles   map[uint64]*handleEntry

	// bcast guards pending after registration and wakes the run loop.
	bcast broadcast.Broadcast
	// pending holds notifications in delivery order.
	pending []*V86FsMessage
}

// inodeEntry tracks an open FSHandle associated with an inode ID.
type inodeEntry struct {
	id     uint64
	handle *unixfs.FSHandle
}

// handleEntry tracks an open file for read/write.
type handleEntry struct {
	inodeID uint64
	handle  *unixfs.FSHandle
}

// seedNotification appends a notification to an unpublished local session.
// The caller holds the server lock until seeding is complete.
func (ss *session) seedNotification(msg *V86FsMessage) {
	ss.pending = append(ss.pending, msg)
}

// queueNotification appends a notification and wakes the run loop.
func (ss *session) queueNotification(msg *V86FsMessage) {
	ss.bcast.HoldLock(func(broadcast func(), getWaitCh func() <-chan struct{}) {
		ss.pending = append(ss.pending, msg)
		broadcast()
	})
}

// drainNotifications transfers the pending notifications to the local consumer.
func (ss *session) drainNotifications() []*V86FsMessage {
	var pending []*V86FsMessage
	ss.bcast.HoldLock(func(_ func(), _ func() <-chan struct{}) {
		pending = ss.pending
		ss.pending = nil
	})
	return pending
}

// requeueNotifications restores undelivered notifications ahead of newer arrivals.
func (ss *session) requeueNotifications(msgs []*V86FsMessage) {
	// Restore only a nonempty batch so an empty retry produces no wake.
	if len(msgs) == 0 {
		return
	}
	ss.bcast.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
		ss.pending = append(msgs, ss.pending...)
		broadcast()
	})
}

// allocInodeID allocates a new inode ID and registers the FSHandle. The change
// callback is registered before the ID reaches the guest, so every later
// commit to the inode pushes an invalidation.
func (ss *session) allocInodeID(h *unixfs.FSHandle) uint64 {
	// Allocate the inode ID and register the handle.
	ss.mtx.Lock()
	ss.inodeCtr++
	id := ss.inodeCtr
	ss.inodes[id] = &inodeEntry{id: id, handle: h}
	ss.mtx.Unlock()

	// Queue an invalidation notification for each change to the inode.
	_ = h.AccessOps(ss.context(), func(cursor unixfs.FSCursor, _ unixfs.FSCursorOps) error {
		cursor.AddChangeCb(func(ch *unixfs.FSCursorChange) bool {
			if ch == nil {
				return true
			}
			ss.queueNotification(&V86FsMessage{
				Body: &V86FsMessage_Invalidate{
					Invalidate: &V86FsInvalidate{
						InodeId: id,
						Offset:  ch.Offset,
						Size:    ch.Size,
					},
				},
			})
			return !ch.Released
		})
		return nil
	})
	return id
}

// getInode returns the FSHandle for an inode ID.
func (ss *session) getInode(id uint64) *unixfs.FSHandle {

	// Look up the inode entry under the session lock.
	ss.mtx.Lock()
	defer ss.mtx.Unlock()
	entry := ss.inodes[id]
	if entry == nil {
		return nil
	}
	return entry.handle
}

// allocHandleID allocates a new file handle ID.
func (ss *session) allocHandleID(inodeID uint64, h *unixfs.FSHandle) uint64 {

	// Allocate the handle ID under the session lock.
	ss.mtx.Lock()
	defer ss.mtx.Unlock()
	ss.handleCtr++
	id := ss.handleCtr
	ss.handles[id] = &handleEntry{inodeID: inodeID, handle: h}
	return id
}

// getHandle returns the handle entry for a handle ID.
func (ss *session) getHandle(id uint64) *handleEntry {
	ss.mtx.Lock()
	defer ss.mtx.Unlock()
	return ss.handles[id]
}

// removeHandle removes and returns the handle entry.
func (ss *session) removeHandle(id uint64) *handleEntry {

	// Remove and return the handle entry under the session lock.
	ss.mtx.Lock()
	defer ss.mtx.Unlock()
	entry := ss.handles[id]
	delete(ss.handles, id)
	return entry
}

// cleanup releases all tracked handles and inodes.
func (ss *session) cleanup() {

	// Release every tracked handle and inode under the session lock.
	ss.mtx.Lock()
	defer ss.mtx.Unlock()
	for _, h := range ss.handles {
		h.handle.Release()
	}
	ss.handles = nil
	for _, e := range ss.inodes {
		e.handle.Release()
	}
	ss.inodes = nil
}

func (ss *session) context() context.Context {
	if ss.ctx != nil {
		return ss.ctx
	}
	return ss.strm.Context()
}

// recvMsg is a received message or error from the stream.
type recvMsg struct {
	msg *V86FsMessage
	err error
}

// run processes incoming messages and sends notifications.
func (ss *session) run() error {
	// Receive messages until the stream or this session ends.
	ctx, cancel := context.WithCancel(ss.strm.Context())
	defer cancel()
	recvCh := make(chan recvMsg, 1)
	go func() {
		for {
			msg, err := ss.strm.Recv()
			select {
			case recvCh <- recvMsg{msg, err}:
			case <-ctx.Done():
				return
			}
			if err != nil {
				return
			}
		}
	}()

	// Answer each message, and push notifications between them.
	for {
		// Snapshot and drain pending notifications under bcast lock.
		var waitCh <-chan struct{}
		var pending []*V86FsMessage
		ss.bcast.HoldLock(func(_ func(), getWaitCh func() <-chan struct{}) {
			waitCh = getWaitCh()
			pending = ss.pending
			ss.pending = nil
		})
		for _, msg := range pending {
			if err := ss.strm.Send(msg); err != nil {
				return err
			}
		}

		// Wait for the next message or notification.
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-waitCh:
			// New notifications queued, loop back to drain.
		case rm := <-recvCh:
			if rm.err != nil {
				return rm.err
			}
			reply, err := ss.dispatch(ctx, rm.msg)
			if err != nil {
				reply = &V86FsMessage{
					Tag: rm.msg.GetTag(),
					Body: &V86FsMessage_ErrorReply{
						ErrorReply: &V86FsErrorReply{Status: errnoFromError(err)},
					},
				}
			}
			if reply != nil {
				if err := ss.strm.Send(reply); err != nil {
					return err
				}
			}
		}
	}
}

// dispatch handles a single incoming v86fs message.
func (ss *session) dispatch(ctx context.Context, msg *V86FsMessage) (*V86FsMessage, error) {
	tag := msg.GetTag()

	switch body := msg.GetBody().(type) {
	case *V86FsMessage_MountRequest:
		return ss.handleMount(ctx, tag, body.MountRequest)
	case *V86FsMessage_LookupRequest:
		return ss.handleLookup(ctx, tag, body.LookupRequest)
	case *V86FsMessage_GetattrRequest:
		return ss.handleGetattr(ctx, tag, body.GetattrRequest)
	case *V86FsMessage_ReaddirRequest:
		return ss.handleReaddir(ctx, tag, body.ReaddirRequest)
	case *V86FsMessage_OpenRequest:
		return ss.handleOpen(ctx, tag, body.OpenRequest)
	case *V86FsMessage_CloseRequest:
		return ss.handleClose(ctx, tag, body.CloseRequest)
	case *V86FsMessage_ReadRequest:
		return ss.handleRead(ctx, tag, body.ReadRequest)
	case *V86FsMessage_CreateRequest:
		return ss.handleCreate(ctx, tag, body.CreateRequest)
	case *V86FsMessage_WriteRequest:
		return ss.handleWrite(ctx, tag, body.WriteRequest)
	case *V86FsMessage_MkdirRequest:
		return ss.handleMkdir(ctx, tag, body.MkdirRequest)
	case *V86FsMessage_SetattrRequest:
		return ss.handleSetattr(ctx, tag, body.SetattrRequest)
	case *V86FsMessage_FsyncRequest:
		return ss.handleFsync(ctx, tag, body.FsyncRequest)
	case *V86FsMessage_UnlinkRequest:
		return ss.handleUnlink(ctx, tag, body.UnlinkRequest)
	case *V86FsMessage_RenameRequest:
		return ss.handleRename(ctx, tag, body.RenameRequest)
	case *V86FsMessage_SymlinkRequest:
		return ss.handleSymlink(ctx, tag, body.SymlinkRequest)
	case *V86FsMessage_ReadlinkRequest:
		return ss.handleReadlink(ctx, tag, body.ReadlinkRequest)
	case *V86FsMessage_StatfsRequest:
		return ss.handleStatfs(ctx, tag, body.StatfsRequest)
	default:
		ss.server.le.WithField("tag", tag).WithField("body", msg.GetBody()).Debug("v86fs dispatch unknown message type")
		return nil, errors.New("unknown message type")
	}
}

func (ss *session) handleMount(ctx context.Context, tag uint32, req *V86FsMountRequest) (*V86FsMessage, error) {
	// Resolve the mount name to a filesystem handle.
	handle, err := ss.server.resolveMountName(ctx, req.GetName())
	if err != nil {
		ss.server.le.WithError(err).WithField("mount", req.GetName()).Debug("v86fs mount resolve failed")
		return nil, err
	}
	mode, err := getNodeMode(ctx, handle)
	if err != nil {
		ss.server.le.WithError(err).WithField("mount", req.GetName()).Debug("v86fs mount mode lookup failed")
		handle.Release()
		return nil, err
	}
	id := ss.allocInodeID(handle)
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_MountReply{
			MountReply: &V86FsMountReply{
				Status:      0,
				RootInodeId: id,
				Mode:        mode,
			},
		},
	}, nil
}

func (ss *session) handleLookup(ctx context.Context, tag uint32, req *V86FsLookupRequest) (*V86FsMessage, error) {
	// Look up the parent inode and resolve the child name.
	parent := ss.getInode(req.GetParentId())
	if parent == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	child, err := parent.Lookup(ctx, req.GetName())
	if err != nil {
		// A missing child is a normal negative lookup, not a transport error.
		// The guest only reads the ENOENT status from a typed LOOKUP_R reply and
		// maps any ERROR_REPLY to EIO, so absence must be reported as a typed
		// reply with status set, matching every other v86fs reply.
		if errors.Is(err, unixfs_errors.ErrNotExist) || errors.Is(err, fs.ErrNotExist) {
			return &V86FsMessage{
				Tag: tag,
				Body: &V86FsMessage_LookupReply{
					LookupReply: &V86FsLookupReply{Status: enoent},
				},
			}, nil
		}
		return nil, err
	}

	// Read the child mode and size and allocate its inode.
	mode, err := getNodeMode(ctx, child)
	if err != nil {
		child.Release()
		return nil, err
	}
	size, err := child.GetSize(ctx)
	if err != nil {
		child.Release()
		return nil, err
	}
	id := ss.allocInodeID(child)
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_LookupReply{
			LookupReply: &V86FsLookupReply{
				Status:  0,
				InodeId: id,
				Mode:    mode,
				Size:    size,
			},
		},
	}, nil
}

func (ss *session) handleGetattr(ctx context.Context, tag uint32, req *V86FsGetattrRequest) (*V86FsMessage, error) {
	// Look up the inode and read its attributes.
	h := ss.getInode(req.GetInodeId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	mode, err := getNodeMode(ctx, h)
	if err != nil {
		return nil, err
	}
	size, err := h.GetSize(ctx)
	if err != nil {
		return nil, err
	}

	// Read the modification time and build the reply. The wire carries
	// unsigned seconds, so a time before the epoch, such as the zero time of a
	// tar root with no entry of its own, is reported as the epoch.
	mtime, err := h.GetModTimestamp(ctx)
	if err != nil {
		return nil, err
	}
	if mtime.Before(time.Unix(0, 0)) {
		mtime = time.Unix(0, 0)
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_GetattrReply{
			GetattrReply: &V86FsGetattrReply{
				Status:    0,
				Mode:      mode,
				Size:      size,
				MtimeSec:  mtime.Unix(),
				MtimeNsec: uint32(mtime.Nanosecond()), //nolint:gosec
			},
		},
	}, nil
}

func (ss *session) handleReaddir(ctx context.Context, tag uint32, req *V86FsReaddirRequest) (*V86FsMessage, error) {
	// Look up the directory inode and enumerate its entries.
	h := ss.getInode(req.GetDirId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	var entries []*V86FsDirEntry
	err := h.ReaddirAll(ctx, 0, func(ent unixfs.FSCursorDirent) error {
		// Compute the entry type for the directory entry.
		dtType := nodeTypeToDtType(ent)

		// Allocate an inode for this entry via lookup.
		child, lerr := h.Lookup(ctx, ent.GetName())
		if lerr != nil {
			return lerr
		}
		childID := ss.allocInodeID(child)
		entries = append(entries, &V86FsDirEntry{
			InodeId: childID,
			DtType:  dtType,
			Name:    ent.GetName(),
		})
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_ReaddirReply{
			ReaddirReply: &V86FsReaddirReply{
				Status:  0,
				Entries: entries,
			},
		},
	}, nil
}

func (ss *session) handleOpen(ctx context.Context, tag uint32, req *V86FsOpenRequest) (*V86FsMessage, error) {
	// Look up the inode and allocate a file handle.
	h := ss.getInode(req.GetInodeId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	clone, err := h.Clone(ctx)
	if err != nil {
		return nil, err
	}
	hid := ss.allocHandleID(req.GetInodeId(), clone)
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_OpenReply{
			OpenReply: &V86FsOpenReply{
				Status:   0,
				HandleId: hid,
			},
		},
	}, nil
}

func (ss *session) handleClose(_ context.Context, tag uint32, req *V86FsCloseRequest) (*V86FsMessage, error) {
	entry := ss.removeHandle(req.GetHandleId())
	if entry != nil {
		entry.handle.Release()
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_CloseReply{
			CloseReply: &V86FsCloseReply{Status: 0},
		},
	}, nil
}

// maxReadSize is the largest number of bytes returned by one read request.
const maxReadSize = 1 << 20

func (ss *session) handleRead(ctx context.Context, tag uint32, req *V86FsReadRequest) (*V86FsMessage, error) {
	// Look up the read handle.
	entry := ss.getHandle(req.GetHandleId())
	if entry == nil {
		return nil, unixfs_errors.ErrNotExist
	}

	// None
	// Bound the guest-controlled read size: larger requests return a short read.
	buf := make([]byte, min(req.GetSize(), maxReadSize))
	offset := req.GetOffset()
	if offset > math.MaxInt64 {
		return nil, errors.New("read offset exceeds int64")
	}

	// Read from the handle and build the reply.
	n, err := entry.handle.ReadAt(ctx, int64(offset), buf)
	if err != nil && n == 0 {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_ReadReply{
			ReadReply: &V86FsReadReply{
				Status: 0,
				Data:   buf[:n],
			},
		},
	}, nil
}

func (ss *session) handleCreate(ctx context.Context, tag uint32, req *V86FsCreateRequest) (*V86FsMessage, error) {
	// Look up the parent inode and create the child file.
	parent := ss.getInode(req.GetParentId())
	if parent == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	perm := fs.FileMode(req.GetMode()) & fs.ModePerm
	err := parent.Mknod(ctx, true, []string{req.GetName()}, unixfs.NewFSCursorNodeType_File(), perm, time.Now())
	if err != nil {
		return nil, err
	}

	// Look up the new child and allocate its inode.
	child, err := parent.Lookup(ctx, req.GetName())
	if err != nil {
		return nil, err
	}
	id := ss.allocInodeID(child)
	mode, err := getNodeMode(ctx, child)
	if err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_CreateReply{
			CreateReply: &V86FsCreateReply{
				Status:  0,
				InodeId: id,
				Mode:    mode,
			},
		},
	}, nil
}

func (ss *session) handleWrite(ctx context.Context, tag uint32, req *V86FsWriteRequest) (*V86FsMessage, error) {
	// Look up the inode and validate the write offset.
	h := ss.getInode(req.GetInodeId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	data := req.GetData()
	offset := req.GetOffset()
	if offset > math.MaxInt64 {
		return nil, errors.New("write offset exceeds int64")
	}

	// Write the data to the handle.
	err := h.WriteAt(ctx, int64(offset), data, time.Now())
	if err != nil {
		return nil, err
	}
	if uint64(len(data)) > uint64(math.MaxUint32) {
		return nil, errors.New("write size exceeds uint32")
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_WriteReply{
			WriteReply: &V86FsWriteReply{
				Status:       0,
				BytesWritten: uint32(len(data)), //nolint:gosec
			},
		},
	}, nil
}

func (ss *session) handleMkdir(ctx context.Context, tag uint32, req *V86FsMkdirRequest) (*V86FsMessage, error) {
	// Look up the parent inode and create the child directory.
	parent := ss.getInode(req.GetParentId())
	if parent == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	perm := fs.FileMode(req.GetMode()) & fs.ModePerm
	err := parent.Mknod(ctx, true, []string{req.GetName()}, unixfs.NewFSCursorNodeType_Dir(), perm, time.Now())
	if err != nil {
		return nil, err
	}

	// Look up the new child and allocate its inode.
	child, err := parent.Lookup(ctx, req.GetName())
	if err != nil {
		return nil, err
	}
	id := ss.allocInodeID(child)
	mode, err := getNodeMode(ctx, child)
	if err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_MkdirReply{
			MkdirReply: &V86FsMkdirReply{
				Status:  0,
				InodeId: id,
				Mode:    mode,
			},
		},
	}, nil
}

func (ss *session) handleSetattr(ctx context.Context, tag uint32, req *V86FsSetattrRequest) (*V86FsMessage, error) {
	// Look up the inode and apply the requested attribute changes.
	h := ss.getInode(req.GetInodeId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	valid := req.GetValid()
	now := time.Now()
	if valid&attrMode != 0 {
		perm := fs.FileMode(req.GetMode()) & fs.ModePerm
		if err := h.SetPermissions(ctx, perm, now); err != nil {
			return nil, err
		}
	}
	if valid&attrSize != 0 {
		if err := h.Truncate(ctx, req.GetSize(), now); err != nil {
			return nil, err
		}
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_SetattrReply{
			SetattrReply: &V86FsSetattrReply{Status: 0},
		},
	}, nil
}

func (ss *session) handleFsync(ctx context.Context, tag uint32, req *V86FsFsyncRequest) (*V86FsMessage, error) {
	// Commit the buffered writes of the inode's tree.
	h := ss.getInode(req.GetInodeId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	if err := h.Sync(ctx); err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_FsyncReply{
			FsyncReply: &V86FsFsyncReply{Status: 0},
		},
	}, nil
}

func (ss *session) handleUnlink(ctx context.Context, tag uint32, req *V86FsUnlinkRequest) (*V86FsMessage, error) {
	// Look up the parent inode and remove the child.
	parent := ss.getInode(req.GetParentId())
	if parent == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	err := parent.RemoveEntry(ctx, req.GetName(), time.Now())
	if err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_UnlinkReply{
			UnlinkReply: &V86FsUnlinkReply{Status: 0},
		},
	}, nil
}

func (ss *session) handleRename(ctx context.Context, tag uint32, req *V86FsRenameRequest) (*V86FsMessage, error) {
	// Look up both parent inodes.
	oldParent := ss.getInode(req.GetOldParentId())
	if oldParent == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	newParent := ss.getInode(req.GetNewParentId())
	if newParent == nil {
		return nil, unixfs_errors.ErrNotExist
	}

	// Rename the source node into the new parent.
	err := oldParent.RenameEntry(ctx, req.GetOldName(), newParent, req.GetNewName(), time.Now())
	if err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_RenameReply{
			RenameReply: &V86FsRenameReply{Status: 0},
		},
	}, nil
}

func (ss *session) handleSymlink(ctx context.Context, tag uint32, req *V86FsSymlinkRequest) (*V86FsMessage, error) {
	// Look up the parent inode and create the symlink.
	parent := ss.getInode(req.GetParentId())
	if parent == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	target := req.GetTarget()
	isAbs := len(target) > 0 && target[0] == '/'
	targetParts, _ := unixfs.SplitPath(target)
	err := parent.Symlink(ctx, true, req.GetName(), targetParts, isAbs, time.Now())
	if err != nil {
		return nil, err
	}

	// Look up the new symlink and allocate its inode.
	child, err := parent.Lookup(ctx, req.GetName())
	if err != nil {
		return nil, err
	}
	id := ss.allocInodeID(child)
	mode, err := getNodeMode(ctx, child)
	if err != nil {
		return nil, err
	}
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_SymlinkReply{
			SymlinkReply: &V86FsSymlinkReply{
				Status:  0,
				InodeId: id,
				Mode:    mode,
			},
		},
	}, nil
}

func (ss *session) handleReadlink(ctx context.Context, tag uint32, req *V86FsReadlinkRequest) (*V86FsMessage, error) {
	// Look up the inode and read the link target.
	h := ss.getInode(req.GetInodeId())
	if h == nil {
		return nil, unixfs_errors.ErrNotExist
	}
	parts, isAbs, err := h.Readlink(ctx, "")
	if err != nil {
		return nil, err
	}
	target := unixfs.JoinLinkTarget(parts, isAbs)
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_ReadlinkReply{
			ReadlinkReply: &V86FsReadlinkReply{
				Status: 0,
				Target: target,
			},
		},
	}, nil
}

func (ss *session) handleStatfs(_ context.Context, tag uint32, _ *V86FsStatfsRequest) (*V86FsMessage, error) {
	return &V86FsMessage{
		Tag: tag,
		Body: &V86FsMessage_StatfsReply{
			StatfsReply: &V86FsStatfsReply{
				Status: 0,
				Blocks: 1 << 20,
				Bfree:  1 << 19,
				Bavail: 1 << 19,
				Files:  1 << 16,
				Ffree:  1 << 15,
				Bsize:  4096,
			},
		},
	}, nil
}

// _ is a type assertion
var _ SRPCV86FsServiceServer = (*Server)(nil)
