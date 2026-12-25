package unixfs_rpc_server

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"slices"
	"sync"
	"sync/atomic"

	timestamp "github.com/aperturerobotics/protobuf-go-lite/types/known/timestamppb"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_block "github.com/s4wave/spacewave/db/unixfs/block"
	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
)

// DirectoryWatch subscribes to a directory relative to the served root.
// The callback receives true when the directory itself is removed.
// The release function may be a no-op when native refresh is unavailable.
type DirectoryWatch func(path string, changed func(removed bool)) (release func())

// FSCursorService exposes an FSCursor and CursorOps tree via RPC.
//
// The server and client track FSCursor and CursorOps handles via integer IDs.
// The handle IDs start at 1, a zero ID indicates nil (empty).
type FSCursorService struct {
	// readOnly refuses mutations to every cursor this service exposes.
	readOnly bool
	// upload publishes a file on a backend that supplies its own atomic writer.
	upload FileUpload
	// watch subscribes open directory cursors to host changes.
	watch DirectoryWatch
	// hidden hides backend-private names from listings and lookups.
	hidden func(string) bool

	// mtx guards the fields below.
	// note: mtx is only ever locked for very short periods of time.
	// long-lived operations (like GetProxyCursor) are taken while mtx is
	// unlocked.
	mtx sync.Mutex

	// handleIDCtr is a counter for new handle ids.
	// add 1 to it and use the added value for the next id.
	handleIDCtr uint64

	// bcastCh is closed whenever any of the below fields change.
	// nil until at least one waiter is listening.
	bcastCh chan struct{}
	// handleIDToCursor maps the handle ID to the FSCursor.
	handleIDToCursor map[uint64]*localFSCursor
	// clients contains the map of ongoing FSCursorClient sessions.
	clients map[uint64]*fsCursorClient
	// handleIDToOps maps a handle ID to a FSCursorOps object.
	handleIDToOps map[uint64]unixfs.FSCursorOps
}

// localFSCursor contains a local FSCursor exposed to the remote.
// Tracks reference counts and routes events for interested clients.
// all fields are guarded by FSCursorService.mtx.
type localFSCursor struct {
	// released contains a multi-state of the released/init status of
	// localFSCursor.
	released atomic.Int32 // 0: not initialized yet, 1: initialized (send event), 2: released
	// parent is the identifier of the parent cursor, zero if root.
	parent uint64
	// name is the name of the entry traversed from parent via Lookup.
	// set only if parent != 0.
	name string
	// clients holds one client ID per reference to this cursor: one per
	// lookup or proxy reply that returned the handle. A client appears once
	// for each such reply, and ReleaseFSCursor removes one entry.
	// A handle is retired only after every lookup that returned it has been
	// released, so a late release of one reply cannot retire the handle
	// under another reply that the client still holds.
	// A reference is counted only while its client is connected: one added
	// for a client that left during resolution is dropped at once
	// (recordReplyRefLocked). The client releases the handle of every reply
	// it receives, including one whose caller gave up waiting.
	// these clients will receive notifications when the cursor changes.
	clients []uint64
	// cursor contains the FSCursor at this location.
	// this will be nil if the cursor has not been resolved yet.
	cursor unixfs.FSCursor
	// proxyHandleID is the handle identifier for the proxy cursor.
	// possible values:
	//  - nil: not resolved & no routine is attempting to resolve.
	//  - -1: GetProxyCursor returned nil, return nil for GetProxyCursor.
	//  - 0: a routine is attempting to resolve, wait for it.
	//  - >0: the handle was resolved.
	proxyHandleID *int64
	// opsHandleID is the handle identifier for the ops.
	// possible values:
	//  - nil: not resolved & no routine is attempting to resolve.
	//  - 0: a routine is attempting to resolve, wait for it.
	//  - >0: the handle was resolved.
	opsHandleID *uint64
	// children contains any child FSCursor nodes obtained from Lookup on the Ops.
	children map[string]uint64
	// subscription identifies a native watch while the cursor has clients.
	// Its release function is set when native registration completes.
	subscription *func()
}

// release conditionally calls release on the fsCursor.
func (l *localFSCursor) release() {
	l.stopWatching()
	if l.released.Swap(2) != 2 && l.cursor != nil {
		// Release in a separate routine to avoid deadlocks.
		go l.cursor.Release()
	}
}

// stopWatching detaches the directory subscription while the service is locked.
func (l *localFSCursor) stopWatching() {
	// Detach first so a queued native event cannot reach a future watch.
	sub := l.subscription
	l.subscription = nil
	if sub != nil && *sub != nil {
		go (*sub)()
	}
}

// fsCursorClient contains information about an ongoing FSCursorClient request.
type fsCursorClient struct {
	// released indicates the client was released.
	released bool
	// wake holds a signal while txQueue or released changed since the client's
	// stream last read them, so a change wakes only the clients it concerns.
	wake chan struct{}
	// txQueue is a queue of messages to transmit to the client.
	txQueue []*unixfs_rpc.FSCursorChange
	// pendingInvalidations records full invalidations already in txQueue.
	pendingInvalidations map[uint64]struct{}
	// cursors counts the references the client holds on each live cursor,
	// matching the client's entries in each localFSCursor.clients. A cursor
	// that retires drops out of every client's count.
	cursors map[uint64]int
}

// signal wakes the client's stream without blocking.
func (c *fsCursorClient) signal() {
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// addRef records one reference the client holds on a cursor.
func (c *fsCursorClient) addRef(cursorHandleID uint64) {
	if c.cursors == nil {
		c.cursors = make(map[uint64]int)
	}
	c.cursors[cursorHandleID]++
}

// dropRef removes one reference the client holds on a cursor.
// Returns false if the client holds none.
func (c *fsCursorClient) dropRef(cursorHandleID uint64) bool {
	n := c.cursors[cursorHandleID]
	if n == 0 {
		return false
	}
	if n == 1 {
		delete(c.cursors, cursorHandleID)
	} else {
		c.cursors[cursorHandleID] = n - 1
	}
	return true
}

// enqueueChange queues a change and wakes the client's stream, unless an unsent
// invalidation covers the change.
func (c *fsCursorClient) enqueueChange(ch *unixfs_rpc.FSCursorChange) {
	// A client holding several references to a cursor is offered the same
	// change once per reference, one after another under the service lock.
	if n := len(c.txQueue); n != 0 && c.txQueue[n-1] == ch {
		return
	}

	// One full invalidation covers all directory changes before transmission.
	if !ch.GetReleased() && ch.GetOffset() == 0 && ch.GetSize() == 0 {
		id := ch.GetCursorHandleId()
		if _, pending := c.pendingInvalidations[id]; pending {
			return
		}
		if c.pendingInvalidations == nil {
			c.pendingInvalidations = make(map[uint64]struct{})
		}
		c.pendingInvalidations[id] = struct{}{}
	}

	// Wake the stream for a change it has not already queued.
	c.txQueue = append(c.txQueue, ch)
	c.signal()
}

// NewFSCursorService constructs a FSCursorService from a FSCursor.
//
// NOTE: The FSCursor should never be released as long as the rpc service is
// available.
// Wrap the FSCursor with a unixfs.FSCursorGetter if the caller needs to
// auto re-construct the root.
func NewFSCursorService(rootCursor unixfs.FSCursor) *FSCursorService {
	return newFSCursorService(rootCursor, false)
}

// NewReadOnlyFSCursorService constructs a FSCursorService that refuses every
// operation that would change the tree. The lifetime rules of NewFSCursorService
// apply.
func NewReadOnlyFSCursorService(rootCursor unixfs.FSCursor) *FSCursorService {
	return newFSCursorService(rootCursor, true)
}

// NewFSCursorServiceWithDirectory serves a directory with native notifications.
// A nil publisher serves a read-only root.
// hidden can exclude backend-private names from directory reads.
func NewFSCursorServiceWithDirectory(rootCursor unixfs.FSCursor, upload FileUpload, watch DirectoryWatch, hidden func(string) bool) *FSCursorService {
	// Bind the native operations to this connection's cursor tree.
	service := newFSCursorService(rootCursor, upload == nil)
	service.upload = upload
	service.watch = watch
	service.hidden = hidden
	return service
}

// newFSCursorService records the root handle and the service's access mode.
func newFSCursorService(rootCursor unixfs.FSCursor, readOnly bool) *FSCursorService {
	return &FSCursorService{
		readOnly:    readOnly,
		handleIDCtr: 2, // root cursor is id #1
		handleIDToCursor: map[uint64]*localFSCursor{
			1: {cursor: rootCursor},
		},
		clients:       make(map[uint64]*fsCursorClient),
		handleIDToOps: make(map[uint64]unixfs.FSCursorOps),
	}
}

// NewFSCursorServiceWithHandle constructs a FSCursorService with a FSHandle.
//
// Constructs a FSCursor from the FSHandle when the service is accessed.
func NewFSCursorServiceWithHandle(rootHandle *unixfs.FSHandle) *FSCursorService {
	return NewFSCursorService(unixfs.NewFSCursorGetterWithHandle(rootHandle))
}

// lookupFSCursorLocked looks up the given fs cursor handle id while locked.
// if the cursor is released, drops the cursor from the set & transmits release
// notifications.
// checks if the cursor was released before returning
// returns nil if the cursor was not found.
func (f *FSCursorService) lookupFSCursorLocked(cursorHandleID uint64) *localFSCursor {
	cursor := f.handleIDToCursor[cursorHandleID]
	if cursor == nil {
		return nil
	}
	if cursor.cursor != nil && cursor.cursor.CheckReleased() {
		f.releaseFSCursorLocked(cursorHandleID, cursor, nil)
		return nil
	}
	return cursor
}

// releaseFSCursorLocked releases the fs cursor and enqueues a notification to
// clients.
// if the passed cursor is nil, the service looks up the cursor by
// cursorHandleID.
// if ch is nil, the service constructs a change object.
func (f *FSCursorService) releaseFSCursorLocked(
	cursorHandleID uint64,
	cursor *localFSCursor,
	ch *unixfs_rpc.FSCursorChange,
) {
	// lookup the cursor if the caller didn't pass the cursor
	if cursor == nil {
		cursor = f.handleIDToCursor[cursorHandleID]
		if cursor == nil {
			return
		}
	}

	// release the cursor if it hasn't been already
	cursor.release()

	// drop the cursor ops, if applicable.
	if cursor.opsHandleID != nil {
		opsHandleID := *cursor.opsHandleID
		if opsHandleID != 0 {
			delete(f.handleIDToOps, opsHandleID)
		}
	}

	// drop the cursor
	delete(f.handleIDToCursor, cursorHandleID)

	// transmit the released event if there are any clients, whose
	// references end with the handle.
	if len(cursor.clients) != 0 {
		for _, clientID := range cursor.clients {
			if client := f.clients[clientID]; client != nil {
				delete(client.cursors, cursorHandleID)
			}
		}

		// build the change if the caller didn't pre-allocate the change
		if ch == nil {
			ch = &unixfs_rpc.FSCursorChange{
				CursorHandleId: cursorHandleID,
				Released:       true,
			}
		}

		// enqueue the change now so that the child will be released before the parent
		f.enqueueCursorChangeLocked(cursor, ch)
	}

	// drop the cursor from the parent
	parentCursorID := cursor.parent
	if parentCursorID != 0 {
		parentCursor := f.lookupFSCursorLocked(parentCursorID)
		if parentCursor != nil {
			cursorName := cursor.name
			if cursorName != "" {
				if parentCursor.children[cursorName] == cursorHandleID {
					delete(parentCursor.children, cursorName)
					f.maybeReleaseFSCursorLocked(parentCursorID, parentCursor)
				}
			} else if parentCursor.proxyHandleID != nil && *parentCursor.proxyHandleID == int64(cursorHandleID) { //nolint:gosec
				parentCursor.proxyHandleID = nil
			}
		}
	}

	// broadcast change
	f.broadcastLocked()
}

// enqueueCursorChangeLocked enqueues a cursor change to all clients of the
// cursor.
// expects mtx is locked by caller.
func (f *FSCursorService) enqueueCursorChangeLocked(cursor *localFSCursor, ch *unixfs_rpc.FSCursorChange) {
	for _, clientID := range cursor.clients {
		if client, ok := f.clients[clientID]; ok {
			client.enqueueChange(ch)
		}
	}
}

// directoryPathLocked rebuilds the path of a cursor from its registered parents.
func (f *FSCursorService) directoryPathLocked(cursor *localFSCursor) (string, error) {
	// Use the same relative path as the cursor's filesystem operations.
	var parts []string
	for cursor.parent != 0 {
		if cursor.name != "" {
			parts = append(parts, cursor.name)
		}
		cursor = f.handleIDToCursor[cursor.parent]
		if cursor == nil {
			return "", unixfs_errors.ErrReleased
		}
	}
	slices.Reverse(parts)
	return path.Join(".", path.Join(parts...)), nil
}

// notifyDirectory sends a change for a still-open directory to its clients.
func (f *FSCursorService) notifyDirectory(id uint64, cursor *localFSCursor, sub *func(), removed bool) {
	// An event recorded before release can arrive after the cursor was removed.
	f.mtx.Lock()
	defer f.mtx.Unlock()
	if f.handleIDToCursor[id] != cursor || cursor.subscription != sub {
		return
	}

	// Retire a removed directory or send the standard cursor invalidation.
	change := &unixfs_rpc.FSCursorChange{CursorHandleId: id, Released: removed}
	if removed {
		f.releaseFSCursorLocked(id, cursor, change)
		return
	}
	f.enqueueCursorChangeLocked(cursor, change)
}

// lookupCursorOpsLocked gets the CursorOps for the given ops handle id.
// expects mtx to be locked
// returns the ops or an error (ErrReleased).
func (f *FSCursorService) lookupCursorOpsLocked(opsHandleID uint64) (unixfs.FSCursorOps, error) {
	ops, opsExists := f.handleIDToOps[opsHandleID]
	if !opsExists {
		return nil, unixfs_errors.ErrReleased
	}
	// TODO: check if calling ops.CheckReleased() is needed
	if ops.CheckReleased() {
		delete(f.handleIDToOps, opsHandleID)
		return nil, unixfs_errors.ErrReleased
	}
	return ops, nil
}

// accessCursorOps locks the mtx and calls a callback to access the CursorOps.
// expects mtx to NOT be locked
// translates the returned error to a UnixFSError, if any.
func (f *FSCursorService) accessCursorOps(opsHandleID uint64, cb func(ops unixfs.FSCursorOps) error) *unixfs_errors.UnixFSError {
	// Resolve the cursor operations handle before invoking the requested operation.
	if opsHandleID == 0 {
		return unixfs_errors.NewUnixFSError(unixfs_rpc.ErrHandleIDEmpty)
	}
	f.mtx.Lock()
	ops, err := f.lookupCursorOpsLocked(opsHandleID)
	f.mtx.Unlock()
	if err == nil {
		err = cb(ops)
	}
	return unixfs_errors.NewUnixFSError(err)
}

// accessWritableCursorOps refuses a mutation before looking up any cursor handles.
func (f *FSCursorService) accessWritableCursorOps(opsHandleID uint64, cb func(ops unixfs.FSCursorOps) error) *unixfs_errors.UnixFSError {
	// Enforce the root's access mode for every mutation.
	if f.readOnly {
		return unixfs_errors.NewUnixFSError(unixfs_errors.ErrReadOnly)
	}

	// Resolve the first handle needed for the mutation.
	return f.accessCursorOps(opsHandleID, cb)
}

// resolveFSCursorProxy gets the FSCursor proxy for a parent handle ID.
// expects mtx to NOT be locked
// returns the cursor or an error.
// returns nil, 0, nil if GetProxyCursor returned nil.
func (f *FSCursorService) resolveFSCursorProxy(ctx context.Context, parentCursorHandleID, clientID uint64) (unixfs.FSCursor, uint64, error) {
	if parentCursorHandleID == 0 {
		return nil, 0, unixfs_rpc.ErrHandleIDEmpty
	}
	if clientID == 0 {
		return nil, 0, unixfs_rpc.ErrClientIDEmpty
	}

	// Wait if a different routine needs time to resolve the cursor.
	var wait <-chan struct{}
	for {
		if wait != nil {
			select {
			case <-ctx.Done():
				return nil, 0, context.Canceled
			case <-wait:
			}
		}

		f.mtx.Lock()

		// check the client is still valid.
		clientObj := f.clients[clientID]
		if clientObj == nil || clientObj.released {
			f.mtx.Unlock()
			return nil, 0, unixfs_errors.ErrReleased
		}

		// check the parent cursor is still valid.
		parentCursor := f.lookupFSCursorLocked(parentCursorHandleID)
		if parentCursor == nil {
			f.mtx.Unlock()
			return nil, 0, unixfs_errors.ErrReleased
		}

		// Wait for the cursor to be resolved.
		fsCursor := parentCursor.cursor
		if fsCursor == nil {
			wait = f.getWaitChLocked()
			f.mtx.Unlock()
			continue
		}

		// if the pointer is set, another routine has resolved or is
		// resolving the proxy cursor.
		if parentCursor.proxyHandleID != nil {
			proxyHandleID := *parentCursor.proxyHandleID
			if proxyHandleID == 0 {
				// another routine is resolving the proxy cursor.
				// wait for that routine to finish.
				wait = f.getWaitChLocked()
				f.mtx.Unlock()
				continue
			} else if proxyHandleID == -1 {
				// GetProxyCursor previously returned nil, return nil now.
				f.mtx.Unlock()
				return nil, 0, nil
			}

			// proxyHandleID contains the ID of the proxy cursor handle.
			proxyCursor := f.handleIDToCursor[uint64(proxyHandleID)] //nolint:gosec
			if proxyCursor == nil {
				// the proxy cursor was released somewhere else.
				parentCursor.proxyHandleID = nil
			} else if proxyCursor.cursor != nil {
				if proxyCursor.cursor.CheckReleased() {
					// the cursor was already released, drop it.
					f.releaseFSCursorLocked(uint64(proxyHandleID), proxyCursor, nil) //nolint:gosec
					parentCursor.proxyHandleID = nil
				} else {
					// the proxy cursor is good. add a
					// reference for this reply & return the cursor
					proxyCursor.clients = append(proxyCursor.clients, clientID)
					clientObj.addRef(uint64(proxyHandleID)) //nolint:gosec
					f.mtx.Unlock()
					return proxyCursor.cursor, uint64(proxyHandleID), nil //nolint:gosec
				}
			} else {
				// wait for the cursor to be resolved.
				wait = f.getWaitChLocked()
				f.mtx.Unlock()
				continue
			}
		}

		// This call is the first to call resolveFSCursorProxy for this
		// cursor.
		parentCursor.proxyHandleID = new(int64)

		// call GetProxyCursor
		retHandleID := f.handleIDCtr
		f.handleIDCtr++

		var retNil bool
		var proxyFsCursor unixfs.FSCursor
		err := f.ingestFSCursorLocked(retHandleID, func() (unixfs.FSCursor, error) {
			proxyCursor, err := fsCursor.GetProxyCursor(ctx)
			retNil = err == nil && proxyCursor == nil
			proxyFsCursor = proxyCursor
			return proxyCursor, err
		}, parentCursorHandleID, "", clientID)

		// register the returned cursor (if applicable)
		if retNil {
			// mark as nil return value
			err = nil
			*parentCursor.proxyHandleID = -1
			proxyFsCursor = nil
			retHandleID = 0
		} else if err != nil {
			parentCursor.proxyHandleID = nil
		} else {
			*parentCursor.proxyHandleID = int64(retHandleID) //nolint:gosec
			err = f.recordReplyRefLocked(retHandleID, clientID)
			if err != nil {
				proxyFsCursor, retHandleID = nil, 0
			}
		}

		// signal to other watchers that the request is done
		f.broadcastLocked()
		f.mtx.Unlock()

		// return the result
		return proxyFsCursor, retHandleID, err
	}
}

// resolveCursorOps gets the CursorOps for a handle ID while locked.
// expects mtx to NOT be locked
// returns the ops or an error
// returns nil, ErrNotExist if GetCursorOps returned nil, nil
// returns ErrReleased if the cursor is not found
// will temporarily lock mtx while resolving the ops.
func (f *FSCursorService) resolveCursorOps(ctx context.Context, cursorHandleID uint64) (unixfs.FSCursorOps, uint64, error) {
	// Wait if a different routine needs time to resolve the ops.
	var wait <-chan struct{}
	for {
		if wait != nil {
			select {
			case <-ctx.Done():
				return nil, 0, context.Canceled
			case <-wait:
			}
		}

		// Check that the cursor is still registered & not released.
		f.mtx.Lock()
		cursor := f.lookupFSCursorLocked(cursorHandleID)
		if cursor == nil {
			f.mtx.Unlock()
			return nil, 0, unixfs_errors.ErrReleased
		}

		// Wait for the cursor to be resolved.
		fsCursor := cursor.cursor
		if fsCursor == nil {
			wait = f.getWaitChLocked()
			f.mtx.Unlock()
			continue
		}

		// if the pointer is set, another routine has/is resolving ops.
		if cursor.opsHandleID != nil {
			opsHandleID := *cursor.opsHandleID
			if opsHandleID == 0 {
				// another routine is resolving ops.
				// wait for that routine to finish.
				wait = f.getWaitChLocked()
				f.mtx.Unlock()
				continue
			}

			// opsHandleID contains the ID of the operations handle.
			ops := f.handleIDToOps[opsHandleID]
			if ops != nil && !ops.CheckReleased() && !f.needsDirectoryWatch(cursor, ops) {
				// the ops handle is valid.
				f.mtx.Unlock()
				return ops, opsHandleID, nil
			}

			// the ops handle was released already, drop the handle
			// and rebuild.
			delete(f.handleIDToOps, opsHandleID)
		}

		// Resolve the watch path before dropping the service lock.
		var directory string
		var sub *func()
		if f.watch != nil && cursor.subscription == nil && len(cursor.clients) != 0 {
			var err error
			directory, err = f.directoryPathLocked(cursor)
			if err != nil {
				f.mtx.Unlock()
				return nil, 0, err
			}
			sub = new(func())
			cursor.subscription = sub
		}
		pending := new(uint64)
		cursor.opsHandleID = pending
		f.mtx.Unlock()

		// Open the directory watch before returning operations to a listing reader.
		ops, err := fsCursor.GetCursorOps(ctx)
		var stop func()
		if err == nil {
			switch {
			case ops == nil:
				err = unixfs_errors.ErrNotExist
			case directory != "" && ops.GetIsDirectory():
				stop = f.watch(directory, func(removed bool) {
					f.notifyDirectory(cursorHandleID, cursor, sub, removed)
				})
			}
		}

		// A departing client may have released the cursor during native registration.
		f.mtx.Lock()
		if f.handleIDToCursor[cursorHandleID] != cursor || cursor.opsHandleID != pending {
			f.mtx.Unlock()
			if stop != nil {
				stop()
			}
			return nil, 0, unixfs_errors.ErrReleased
		}

		// Keep the acquired watch only while its registration is still current.
		if sub != nil {
			switch {
			case cursor.subscription == sub && stop != nil:
				*sub = stop
			case cursor.subscription == sub:
				cursor.subscription = nil
			case stop != nil:
				defer stop()
			}
		}

		// update the ops handle id
		var opsHandleID uint64
		if err == nil {
			opsHandleID = f.handleIDCtr
			f.handleIDCtr++
			*cursor.opsHandleID = opsHandleID
			f.handleIDToOps[opsHandleID] = ops
		} else {
			cursor.opsHandleID = nil
		}

		// signal to other watchers that the request is done
		f.broadcastLocked()
		f.mtx.Unlock()

		// return the result
		return ops, opsHandleID, err
	}
}

// needsDirectoryWatch reports whether an active directory cursor lacks a subscription.
func (f *FSCursorService) needsDirectoryWatch(cursor *localFSCursor, ops unixfs.FSCursorOps) bool {
	return f.watch != nil && cursor.subscription == nil && len(cursor.clients) != 0 && ops.GetIsDirectory()
}

// resolveFSCursorLookup resolves a lookup for a child of an FSCursor by name.
// expects mtx to NOT be locked
// returns the cursor or an error.
// returns nil, 0, nil if GetProxyCursor returned nil.
// checks that the cursor handle id matches the ops handle id.
// returns ErrReleased if either the cursor or the ops handle id are released or
// mismatch.
func (f *FSCursorService) resolveFSCursorLookup(
	ctx context.Context,
	parentCursorHandleID,
	opsHandleID,
	clientID uint64,
	lookupName string,
) (unixfs.FSCursor, uint64, error) {
	// Require parent cursor, operations, client, and child-name identifiers for lookup.
	if parentCursorHandleID == 0 || opsHandleID == 0 {
		return nil, 0, unixfs_rpc.ErrHandleIDEmpty
	}
	if clientID == 0 {
		return nil, 0, unixfs_rpc.ErrClientIDEmpty
	}
	if lookupName == "" {
		return nil, 0, unixfs_errors.ErrEmptyPath
	}

	// Wait if a different routine needs time to resolve the cursor.
	var wait <-chan struct{}
	for {
		if wait != nil {
			select {
			case <-ctx.Done():
				return nil, 0, context.Canceled
			case <-wait:
			}
		}

		f.mtx.Lock()

		// check the client is still valid.
		clientObj := f.clients[clientID]
		if clientObj == nil || clientObj.released {
			f.mtx.Unlock()
			return nil, 0, unixfs_errors.ErrReleased
		}

		// check that the parent cursor is still registered & not released & ops handle id matches.
		parentCursor := f.lookupFSCursorLocked(parentCursorHandleID)
		if parentCursor == nil || parentCursor.cursor == nil || parentCursor.opsHandleID == nil || *parentCursor.opsHandleID != opsHandleID {
			f.mtx.Unlock()
			return nil, 0, unixfs_errors.ErrReleased
		}

		// check if another routine is resolving or has resolved this child already.
		childCursorID, childCursorOk := parentCursor.children[lookupName]
		if childCursorOk {
			childCursor := f.handleIDToCursor[childCursorID]
			if childCursor == nil {
				delete(parentCursor.children, lookupName)
			} else if childCursor.cursor == nil {
				// another routine is resolving the cursor.
				// wait for that routine to finish.
				wait = f.getWaitChLocked()
				f.mtx.Unlock()
				continue
			} else {
				// add a reference for this reply
				childCursor.clients = append(childCursor.clients, clientID)
				clientObj.addRef(childCursorID)
				retCursor := childCursor.cursor
				f.mtx.Unlock()
				return retCursor, childCursorID, nil
			}
		}

		// lookup the ops handle and make sure it's not released.
		parentCursorOps := f.handleIDToOps[opsHandleID]
		if parentCursorOps != nil && parentCursorOps.CheckReleased() {
			parentCursorOps = nil
		}
		if parentCursorOps == nil {
			f.mtx.Unlock()
			return nil, 0, unixfs_errors.ErrReleased
		}

		// This call is the first to call Lookup for this cursor->name
		// combination.
		retHandleID := f.handleIDCtr
		f.handleIDCtr++
		if parentCursor.children == nil {
			parentCursor.children = make(map[string]uint64)
		}
		parentCursor.children[lookupName] = retHandleID

		// call Lookup
		var lookupFsCursor unixfs.FSCursor
		err := f.ingestFSCursorLocked(retHandleID, func() (unixfs.FSCursor, error) {
			cursor, err := parentCursorOps.Lookup(ctx, lookupName)
			if err == nil && cursor == nil {
				err = unixfs_errors.ErrNotExist
			}
			lookupFsCursor = cursor
			return cursor, err
		}, parentCursorHandleID, lookupName, clientID)

		// record the reply's reference on the client
		if err == nil {
			err = f.recordReplyRefLocked(retHandleID, clientID)
			if err != nil {
				lookupFsCursor = nil
			}
		}

		// signal to other watchers that the request is done
		f.broadcastLocked()
		f.mtx.Unlock()

		// return the result
		return lookupFsCursor, retHandleID, err
	}
}

// recordReplyRefLocked records on the client the reference that
// ingestFSCursorLocked added to a new cursor for its reply.
// The service was unlocked while the cursor resolved. If the client
// disconnected meanwhile, its cleanup has already run, so the reference is
// dropped here and the reply fails with ErrReleased. A cursor released while
// it resolved never reaches this call: ingestFSCursorLocked fails the reply
// first, and nothing else can retire the cursor while the service stays
// locked from that return to here.
// expects mtx is locked
func (f *FSCursorService) recordReplyRefLocked(cursorHandleID, clientID uint64) error {
	// Drop the reference of a client whose cleanup already ran.
	clientObj := f.clients[clientID]
	if clientObj == nil {
		_ = f.removeFSCursorRefLocked(cursorHandleID, clientID, false)
		return unixfs_errors.ErrReleased
	}

	// Count the reference on the client.
	clientObj.addRef(cursorHandleID)
	return nil
}

// removeFSCursorRefLocked removes one reference held by a client on a cursor.
// expects mtx is locked
// expects that the client already knows this cursor was released (does not send a event).
func (f *FSCursorService) removeFSCursorRefLocked(cursorHandleID, clientHandleID uint64, removeFromClient bool) error {
	// Require cursor and client identifiers before removing a cursor reference.
	if cursorHandleID == 0 {
		return unixfs_rpc.ErrHandleIDEmpty
	}
	if clientHandleID == 0 {
		return unixfs_rpc.ErrClientIDEmpty
	}

	// Remove the cursor handle from the client tracking record when requested.
	if removeFromClient {
		clientObj := f.clients[clientHandleID]
		if clientObj == nil || !clientObj.dropRef(cursorHandleID) {
			return nil
		}
	}

	// Find the registered cursor whose client reference is being removed.
	cursor, cursorOk := f.handleIDToCursor[cursorHandleID]
	if !cursorOk {
		return nil
	}

	// Find the client reference in the registered cursor before removing it.
	idx := slices.Index(cursor.clients, clientHandleID)
	if idx == -1 {
		return nil
	}

	// remove the client from the list of clients
	if len(cursor.clients) == 1 {
		cursor.clients = nil
		cursor.stopWatching()
		f.maybeReleaseFSCursorLocked(cursorHandleID, cursor)
	} else {
		cursor.clients = slices.Delete(cursor.clients, idx, idx+1)
	}

	return nil
}

// maybeReleaseFSCursorLocked conditionally releases the FSCursor.
// expects mtx to be locked
// if cursor is nil, the service looks up the cursor in this function.
// if no clients and (cursor is nil OR no children), release the cursor.
func (f *FSCursorService) maybeReleaseFSCursorLocked(cursorHandleID uint64, cursor *localFSCursor) {
	// The service owns the root through every temporary child's release.
	if cursorHandleID <= 1 {
		return
	}

	// Check whether the cursor is still registered when the caller has no entry.
	if cursor == nil {
		cursor = f.lookupFSCursorLocked(cursorHandleID)
		if cursor == nil {
			return
		}
	}

	// Release a descendant once neither a client nor one of its children needs it.
	if len(cursor.clients) == 0 && len(cursor.children) == 0 {
		f.releaseFSCursorLocked(cursorHandleID, cursor, nil)
	}
}

// ingestFSCursorLocked adds the FSCursor to the working set and resolves it.
// expects mtx to be locked when calling
// returns with mtx LOCKED.
// calls resolveFSCursor while mtx is UNLOCKED.
// will unlock the mtx while resolving the cursor or ErrReleased.
// returns the handle ID for the new cursor.
// parent should be the parent fs cursor id
// name is set if the cursor was derived from calling Lookup.
// clientID should be set to the id of the client who allocated this cursor.
func (f *FSCursorService) ingestFSCursorLocked(
	fsCursorID uint64,
	resolveFSCursor func() (unixfs.FSCursor, error),
	parent uint64,
	name string,
	clientID uint64,
) error {
	// Register the pending child cursor before resolving it outside the service lock.
	nextFSCursor := &localFSCursor{
		parent:  parent,
		name:    name,
		clients: []uint64{clientID},
	}
	if name != "" {
		// note: the caller is expected to have updated the
		// parent->children map.
		// otherwise defer registering the cursor until later.
		f.handleIDToCursor[fsCursorID] = nextFSCursor
		f.broadcastLocked()
	}
	f.mtx.Unlock()

	// resolve the fsCursor
	fsCursor, err := resolveFSCursor()
	if err == nil && fsCursor == nil {
		// treat nil return value as ErrReleased.
		err = unixfs_errors.ErrReleased
	}

	// Subscribe to cursor changes and detect release during cursor initialization.
	if err == nil {
		// Add the change callback and detect instant release callback within the same stack.
		fsCursor.AddChangeCb(func(ch *unixfs.FSCursorChange) bool {
			// sanity check to avoid nil reference exceptions due to cursor bugs
			if ch == nil {
				return true
			}
			released := ch.Released
			if released {
				if nextFSCursor.released.Load() > 1 {
					// if the cursor is already released,
					// return & remove the handler
					return false
				}
				if ch.Released && nextFSCursor.released.Swap(2) != 1 {
					// if released == 0 the cursor was
					// released before initialization was
					// complete.
					// avoid a mutex contention by returning
					// now.
					return false
				}
			} else if nextFSCursor.released.Load() == 0 {
				// if released == 0 cursor initialization is not
				// complete yet.
				return true
			}

			// ingestFSCursorLocked previously returned success.
			// remove the fsCursor now.
			cc := unixfs_rpc.NewFSCursorChange(fsCursorID, ch)
			f.mtx.Lock()
			if released {
				// the cursor is already released: mark the
				// cursor as released so the service does not
				// call Release again.
				nextFSCursor.released.Store(2)
				// release the cursor from the service's
				// internal structures
				f.releaseFSCursorLocked(fsCursorID, nextFSCursor, cc)
			} else {
				f.enqueueCursorChangeLocked(nextFSCursor, cc)
			}
			f.mtx.Unlock()

			return true
		})

		// the call above already marked the cursor as released if the
		// state != 0
		if swapped := nextFSCursor.released.CompareAndSwap(0, 1); !swapped {
			err = unixfs_errors.ErrReleased
		}
	}

	// mark the result
	f.mtx.Lock()

	// check if the parent cursor was deleted from the map already
	if err == nil {
		if _, ok := f.handleIDToCursor[parent]; !ok {
			err = unixfs_errors.ErrReleased
		}
	}

	// A cursor released after its initialization finished, before this lock,
	// is dead: its release callback may still be waiting for the lock, so it
	// has not retired the cursor yet. Registering it would hand the client a
	// handle that reports released from the start, so fail the reply and let
	// the error path below drop the cursor.
	if err == nil && fsCursor.CheckReleased() {
		err = unixfs_errors.ErrReleased
	}

	// if an earlier step already returned an error, stop early.
	nextFSCursor.cursor = fsCursor
	if err != nil {
		// drop the list of clients first so the service sends no change
		// notification.
		if name != "" {
			nextFSCursor.clients = nil
			f.releaseFSCursorLocked(fsCursorID, nextFSCursor, nil)
		} else {
			nextFSCursor.release()
		}
	} else if name == "" {
		// the cursor was already registered above if name != ""
		f.handleIDToCursor[fsCursorID] = nextFSCursor
	}

	return err
}

// FSCursorClient starts a new client stream allocating a client handle.
// When this RPC exits, all handles opened by the client are closed.
func (f *FSCursorService) FSCursorClient(
	req *unixfs_rpc.FSCursorClientRequest,
	strm unixfs_rpc.SRPCFSCursorService_FSCursorClientStream,
) error {
	// Use the RPC stream context for the cursor client lifecycle.
	ctx := strm.Context()

	// Add the client to the client set.
	f.mtx.Lock()
	clientHandleID := f.handleIDCtr
	f.handleIDCtr++
	clientObj := &fsCursorClient{wake: make(chan struct{}, 1)}
	if f.watch != nil {
		root := f.lookupFSCursorLocked(1)
		if root == nil {
			f.mtx.Unlock()
			return unixfs_errors.ErrReleased
		}
		root.clients = append(root.clients, clientHandleID)
		clientObj.addRef(1)
	}
	f.clients[clientHandleID] = clientObj
	f.mtx.Unlock()

	// Remove the client when returning.
	defer func() {
		// Drop the client cursor references and registration when the RPC stream exits.
		f.mtx.Lock()
		for cursorID, n := range clientObj.cursors {
			for range n {
				_ = f.removeFSCursorRefLocked(cursorID, clientHandleID, false)
			}
		}
		clientObj.cursors, clientObj.released = nil, true
		delete(f.clients, clientHandleID)
		f.mtx.Unlock()
	}()

	// Send the init message.
	if err := strm.Send(&unixfs_rpc.FSCursorClientResponse{
		Body: &unixfs_rpc.FSCursorClientResponse_Init{
			Init: &unixfs_rpc.FSClientInit{
				ClientHandleId: clientHandleID,
				CursorHandleId: 1,
			},
		},
	}); err != nil {
		return err
	}

	// Drain cursor change events to the client until stream cancellation or release.
	for {
		// Wait for a change to this client.
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-clientObj.wake:
		}

		// Take the queued changes.
		f.mtx.Lock()
		txQueue := clientObj.txQueue
		clientObj.txQueue = nil
		clear(clientObj.pendingInvalidations)
		released := clientObj.released
		f.mtx.Unlock()

		// Stop once the service dropped the client.
		if released {
			return unixfs_errors.ErrReleased
		}

		// Send the changes in order.
		for _, event := range txQueue {
			if err := strm.Send(&unixfs_rpc.FSCursorClientResponse{
				Body: &unixfs_rpc.FSCursorClientResponse_CursorChange{
					CursorChange: event,
				},
			}); err != nil {
				return err
			}
		}
	}
}

// GetProxyCursor returns an FSCursor to replace an existing one, if necessary.
func (f *FSCursorService) GetProxyCursor(
	ctx context.Context,
	req *unixfs_rpc.GetProxyCursorRequest,
) (*unixfs_rpc.GetProxyCursorResponse, error) {
	var resp unixfs_rpc.GetProxyCursorResponse
	_, cursorHandleID, err := f.resolveFSCursorProxy(ctx, req.GetCursorHandleId(), req.GetClientHandleId())
	if err != nil {
		resp.UnixfsError = unixfs_errors.NewUnixFSError(err)
	} else {
		resp.CursorHandleId = cursorHandleID
	}

	return &resp, nil
}

// GetCursorOps resolves the CursorOps handle.
func (f *FSCursorService) GetCursorOps(
	ctx context.Context,
	req *unixfs_rpc.GetCursorOpsRequest,
) (*unixfs_rpc.GetCursorOpsResponse, error) {
	// Require a cursor handle before resolving its operations for the RPC response.
	cursorHandleID := req.GetCursorHandleId()
	if cursorHandleID == 0 {
		return nil, unixfs_rpc.ErrHandleIDEmpty
	}

	// Resolve cursor operations and encode their identity, type, or error in the response.
	var resp unixfs_rpc.GetCursorOpsResponse
	ops, opsHandleID, err := f.resolveCursorOps(ctx, cursorHandleID)
	if ops == nil && err == nil {
		err = unixfs_errors.ErrNotExist
	}
	if err != nil {
		resp.UnixfsError = unixfs_errors.NewUnixFSError(err)
	} else {
		resp.Name = ops.GetName()
		resp.NodeType = unixfs_block.FSCursorNodeTypeToNodeType(ops)
		resp.OpsHandleId = opsHandleID
	}

	return &resp, nil
}

// ReleaseFSCursor releases an FSCursor handle.
// ReleaseFSCursor is a Fire and Forget RPC that returns instantly.
func (f *FSCursorService) ReleaseFSCursor(
	ctx context.Context,
	req *unixfs_rpc.ReleaseFSCursorRequest,
) (*unixfs_rpc.ReleaseFSCursorResponse, error) {
	// Remove the requested client reference from the registered cursor under the service lock.
	f.mtx.Lock()
	err := f.removeFSCursorRefLocked(req.GetCursorHandleId(), req.GetClientHandleId(), true)
	f.mtx.Unlock()
	if err != nil {
		return nil, err
	}
	return &unixfs_rpc.ReleaseFSCursorResponse{}, nil
}

// OpsGetPermissions returns the permissions bits of the file mode.
// The file mode portion of the value is ignored.
func (f *FSCursorService) OpsGetPermissions(
	ctx context.Context,
	req *unixfs_rpc.OpsGetPermissionsRequest,
) (*unixfs_rpc.OpsGetPermissionsResponse, error) {
	var resp unixfs_rpc.OpsGetPermissionsResponse
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		perms, err := ops.GetPermissions(ctx)
		if err != nil {
			return err
		}
		resp.FileMode = uint32(perms)
		return nil
	})

	return &resp, nil
}

// OpsSetPermissions updates the permissions bits of the file mode.
func (f *FSCursorService) OpsSetPermissions(
	ctx context.Context,
	req *unixfs_rpc.OpsSetPermissionsRequest,
) (*unixfs_rpc.OpsSetPermissionsResponse, error) {
	var resp unixfs_rpc.OpsSetPermissionsResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.SetPermissions(ctx, fs.FileMode(req.GetFileMode()), req.GetTimestamp().AsTime())
	})
	return &resp, nil
}

// OpsGetSize returns the size of the inode (in bytes).
func (f *FSCursorService) OpsGetSize(
	ctx context.Context,
	req *unixfs_rpc.OpsGetSizeRequest,
) (*unixfs_rpc.OpsGetSizeResponse, error) {
	var resp unixfs_rpc.OpsGetSizeResponse
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		size, err := ops.GetSize(ctx)
		resp.Size = size
		return err
	})
	return &resp, nil
}

// OpsGetModTimestamp returns the modification timestamp.
func (f *FSCursorService) OpsGetModTimestamp(
	ctx context.Context,
	req *unixfs_rpc.OpsGetModTimestampRequest,
) (*unixfs_rpc.OpsGetModTimestampResponse, error) {
	var resp unixfs_rpc.OpsGetModTimestampResponse
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		modTs, err := ops.GetModTimestamp(ctx)
		if err == nil {
			resp.ModTimestamp = timestamp.ToTimestamp(modTs)
		}
		return err
	})
	return &resp, nil
}

// OpsSetModTimestamp updates the modification timestamp of the node.
func (f *FSCursorService) OpsSetModTimestamp(
	ctx context.Context,
	req *unixfs_rpc.OpsSetModTimestampRequest,
) (*unixfs_rpc.OpsSetModTimestampResponse, error) {
	var resp unixfs_rpc.OpsSetModTimestampResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.SetModTimestamp(ctx, req.GetModTimestamp().AsTime())
	})
	return &resp, nil
}

// OpsReadAt reads from a location in a File node.
func (f *FSCursorService) OpsReadAt(
	ctx context.Context,
	req *unixfs_rpc.OpsReadAtRequest,
) (*unixfs_rpc.OpsReadAtResponse, error) {
	// Validate and limit the requested file read before filling the RPC response.
	var resp unixfs_rpc.OpsReadAtResponse
	readSize, offset := req.GetSize(), req.GetOffset()
	if readSize < 0 {
		return nil, errors.New("negative-size read not allowed")
	}
	if readSize > unixfs_rpc.ReadAtSizeLimit {
		readSize = unixfs_rpc.ReadAtSizeLimit
	}
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		// todo: use a buffer arena here?
		readBuf := make([]byte, readSize)
		var readAmt int64
		var err error
		if reader, ok := ops.(unixfs.VersionedFileReader); req.GetWantVersion() && ok {
			readAmt, resp.Version, err = reader.ReadAtVersion(ctx, offset, readBuf)
		} else {
			readAmt, err = ops.ReadAt(ctx, offset, readBuf)
		}
		if err != nil && err != io.EOF {
			readAmt = 0
		}
		if int(readAmt) > len(readBuf) {
			readAmt = int64(len(readBuf))
		}
		if readAmt > 0 {
			resp.Data = readBuf[:readAmt]
		}
		return err
	})
	return &resp, nil
}

// OpsGetOptimalWriteSize returns the best write size to use for the Write call.
func (f *FSCursorService) OpsGetOptimalWriteSize(
	ctx context.Context,
	req *unixfs_rpc.OpsGetOptimalWriteSizeRequest,
) (*unixfs_rpc.OpsGetOptimalWriteSizeResponse, error) {
	var resp unixfs_rpc.OpsGetOptimalWriteSizeResponse
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		optimalWriteSize, err := ops.GetOptimalWriteSize(ctx)
		resp.OptimalWriteSize = optimalWriteSize
		return err
	})
	return &resp, nil
}

// OpsWriteAt writes to a location within a File node synchronously.
func (f *FSCursorService) OpsWriteAt(
	ctx context.Context,
	req *unixfs_rpc.OpsWriteAtRequest,
) (*unixfs_rpc.OpsWriteAtResponse, error) {
	var resp unixfs_rpc.OpsWriteAtResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.WriteAt(ctx, req.GetOffset(), req.GetData(), req.GetTimestamp().AsTime())
	})
	return &resp, nil
}

// OpsTruncate shrinks or extends a file to the specified size.
func (f *FSCursorService) OpsTruncate(
	ctx context.Context,
	req *unixfs_rpc.OpsTruncateRequest,
) (*unixfs_rpc.OpsTruncateResponse, error) {
	var resp unixfs_rpc.OpsTruncateResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.Truncate(ctx, req.GetNsize(), req.GetTimestamp().AsTime())
	})
	return &resp, nil
}

// OpsLookup looks up a child entry in a directory.
func (f *FSCursorService) OpsLookup(
	ctx context.Context,
	req *unixfs_rpc.OpsLookupRequest,
) (*unixfs_rpc.OpsLookupResponse, error) {
	// A backend's staging names are absent from the served namespace.
	if f.hidden != nil && f.hidden(req.GetName()) {
		return &unixfs_rpc.OpsLookupResponse{UnixfsError: unixfs_errors.NewUnixFSError(unixfs_errors.ErrNotExist)}, nil
	}

	// Resolve visible names against the registered parent cursor.
	_, retCursorID, err := f.resolveFSCursorLookup(
		ctx,
		req.GetCursorHandleId(),
		req.GetOpsHandleId(),
		req.GetClientHandleId(),
		req.GetName(),
	)

	// Return either the filesystem refusal or the registered child handle.
	if err != nil {
		return &unixfs_rpc.OpsLookupResponse{UnixfsError: unixfs_errors.NewUnixFSError(err)}, nil
	}
	return &unixfs_rpc.OpsLookupResponse{CursorHandleId: retCursorID}, nil
}

// OpsReaddirAll reads all directory entries in a stream.
func (f *FSCursorService) OpsReaddirAll(
	req *unixfs_rpc.OpsReaddirAllRequest,
	strm unixfs_rpc.SRPCFSCursorService_OpsReaddirAllStream,
) error {
	// Skip visible entries when the backend has private names.
	ctx := strm.Context()
	skip := req.GetSkip()
	var skipVisible uint64
	if f.hidden != nil {
		skipVisible, skip = skip, 0
	}

	// Stream visible entries without accumulating a filtered directory.
	readErr := f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.ReaddirAll(ctx, skip, func(ent unixfs.FSCursorDirent) error {
			if ent == nil || f.hidden != nil && f.hidden(ent.GetName()) {
				return nil
			}
			if skipVisible != 0 {
				skipVisible--
				return nil
			}
			return strm.Send(&unixfs_rpc.OpsReaddirAllResponse{
				Body: &unixfs_rpc.OpsReaddirAllResponse_Dirent{
					Dirent: unixfs_rpc.NewFSCursorDirent(ent),
				},
			})
		})
	})

	// Complete the stream with either the read error or its end marker.
	if readErr != nil {
		return strm.Send(&unixfs_rpc.OpsReaddirAllResponse{
			Body: &unixfs_rpc.OpsReaddirAllResponse_UnixfsError{
				UnixfsError: readErr,
			},
		})
	} else {
		if err := strm.Send(&unixfs_rpc.OpsReaddirAllResponse{
			Body: &unixfs_rpc.OpsReaddirAllResponse_Done{Done: true},
		}); err != nil {
			return err
		}
	}
	return strm.Close()
}

// OpsMknod creates child entries in a directory.
func (f *FSCursorService) OpsMknod(
	ctx context.Context,
	req *unixfs_rpc.OpsMknodRequest,
) (*unixfs_rpc.OpsMknodResponse, error) {
	var resp unixfs_rpc.OpsMknodResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.Mknod(
			ctx,
			req.GetCheckExist(),
			req.GetNames(),
			req.GetNodeType(),
			fs.FileMode(req.GetPermissions()),
			req.GetTimestamp().AsTime(),
		)
	})
	return &resp, nil
}

// OpsSymlink creates a symbolic link from a location to a path.
func (f *FSCursorService) OpsSymlink(
	ctx context.Context,
	req *unixfs_rpc.OpsSymlinkRequest,
) (*unixfs_rpc.OpsSymlinkResponse, error) {
	var resp unixfs_rpc.OpsSymlinkResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.Symlink(
			ctx,
			req.GetCheckExist(),
			req.GetName(),
			req.GetSymlink().GetTargetPath().GetNodes(),
			req.GetSymlink().GetTargetPath().GetAbsolute(),
			req.GetTimestamp().AsTime(),
		)
	})
	return &resp, nil
}

// OpsReadlink reads a symbolic link contents.
func (f *FSCursorService) OpsReadlink(
	ctx context.Context,
	req *unixfs_rpc.OpsReadlinkRequest,
) (*unixfs_rpc.OpsReadlinkResponse, error) {
	var resp unixfs_rpc.OpsReadlinkResponse
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		rp, rpAbsolute, err := ops.Readlink(
			ctx,
			req.GetName(),
		)
		if err != nil {
			return err
		}
		resp.Symlink = unixfs_block.NewFSSymlink(unixfs_block.NewFSPath(rp, rpAbsolute))
		return nil
	})
	return &resp, nil
}

// OpsCopyTo copies a dirent inode to another inode with an optimized operation.
func (f *FSCursorService) OpsCopyTo(
	ctx context.Context,
	req *unixfs_rpc.OpsCopyToRequest,
) (*unixfs_rpc.OpsCopyToResponse, error) {
	// Prepare the RPC response for copying the source cursor into a target directory.
	var resp unixfs_rpc.OpsCopyToResponse

	// access the source ops
	var srcOps unixfs.FSCursorOps
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(srcOpsRet unixfs.FSCursorOps) error {
		srcOps = srcOpsRet
		return nil
	})
	if resp.UnixfsError != nil {
		return &resp, nil
	}

	// access the destination ops and copy
	resp.UnixfsError = f.accessCursorOps(req.GetTargetDirOpsHandleId(), func(dstOps unixfs.FSCursorOps) error {
		// perform the operation
		done, err := srcOps.CopyTo(ctx, dstOps, req.GetTargetName(), req.GetTimestamp().AsTime())
		resp.Done = done
		return err
	})

	return &resp, nil
}

// OpsCopyFrom copies from another inode with an optimized operation.
func (f *FSCursorService) OpsCopyFrom(
	ctx context.Context,
	req *unixfs_rpc.OpsCopyFromRequest,
) (*unixfs_rpc.OpsCopyFromResponse, error) {
	// Prepare the RPC response for copying a source cursor into this directory.
	var resp unixfs_rpc.OpsCopyFromResponse

	// access the source ops
	var srcOps unixfs.FSCursorOps
	resp.UnixfsError = f.accessWritableCursorOps(req.GetSrcCursorOpsHandleId(), func(srcOpsRet unixfs.FSCursorOps) error {
		srcOps = srcOpsRet
		return nil
	})
	if resp.UnixfsError != nil {
		return &resp, nil
	}

	// access the destination ops and copy
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(dstOps unixfs.FSCursorOps) error {
		// perform the operation
		done, err := dstOps.CopyFrom(ctx, req.GetName(), srcOps, req.GetTimestamp().AsTime())
		resp.Done = done
		return err
	})

	return &resp, nil
}

// OpsMoveTo moves to another inode with an atomic, optimized operation.
func (f *FSCursorService) OpsMoveTo(
	ctx context.Context,
	req *unixfs_rpc.OpsMoveToRequest,
) (*unixfs_rpc.OpsMoveToResponse, error) {
	// Prepare the RPC response for moving the source cursor into a target directory.
	var resp unixfs_rpc.OpsMoveToResponse

	// access the source ops
	var srcOps unixfs.FSCursorOps
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(srcOpsRet unixfs.FSCursorOps) error {
		srcOps = srcOpsRet
		return nil
	})
	if resp.UnixfsError != nil {
		return &resp, nil
	}
	if srcOps == nil || srcOps.CheckReleased() {
		resp.UnixfsError = unixfs_errors.NewUnixFSError(unixfs_errors.ErrReleased)
		return &resp, nil
	}

	// access the destination ops and move
	resp.UnixfsError = f.accessCursorOps(req.GetTargetDirOpsHandleId(), func(dstOps unixfs.FSCursorOps) error {
		if dstOps == nil || dstOps.CheckReleased() {
			return unixfs_errors.ErrReleased
		}

		// perform the operation
		done, err := srcOps.MoveTo(ctx, dstOps, req.GetTargetName(), req.GetTimestamp().AsTime())
		resp.Done = done
		return err
	})

	return &resp, nil
}

// OpsMoveFrom moves from another inode with an atomic, optimized operation.
func (f *FSCursorService) OpsMoveFrom(
	ctx context.Context,
	req *unixfs_rpc.OpsMoveFromRequest,
) (*unixfs_rpc.OpsMoveFromResponse, error) {
	// Prepare the RPC response for moving a source cursor into this directory.
	var resp unixfs_rpc.OpsMoveFromResponse

	// access the source ops
	var srcOps unixfs.FSCursorOps
	resp.UnixfsError = f.accessWritableCursorOps(req.GetSrcOpsHandleId(), func(srcOpsRet unixfs.FSCursorOps) error {
		srcOps = srcOpsRet
		return nil
	})
	if resp.UnixfsError != nil {
		return &resp, nil
	}

	// access the destination ops and copy
	resp.UnixfsError = f.accessCursorOps(req.GetOpsHandleId(), func(dstOps unixfs.FSCursorOps) error {
		// perform the operation
		done, err := dstOps.MoveFrom(ctx, req.GetName(), srcOps, req.GetTimestamp().AsTime())
		resp.Done = done
		return err
	})

	return &resp, nil
}

// OpsRemove deletes entries from a directory.
func (f *FSCursorService) OpsRemove(
	ctx context.Context,
	req *unixfs_rpc.OpsRemoveRequest,
) (*unixfs_rpc.OpsRemoveResponse, error) {
	var resp unixfs_rpc.OpsRemoveResponse
	resp.UnixfsError = f.accessWritableCursorOps(req.GetOpsHandleId(), func(ops unixfs.FSCursorOps) error {
		return ops.Remove(ctx, req.GetNames(), req.GetTimestamp().AsTime())
	})
	return &resp, nil
}

// Release clears all contents of the service, releasing all cursors.
// If releaseRoot is set, the root cursor is released as well.
// Drops all clients without sending release notifications.
func (f *FSCursorService) Release(releaseRoot bool) {
	// Release client registrations while holding the cursor service state lock.
	f.mtx.Lock()
	for _, client := range f.clients {
		client.released, client.cursors, client.txQueue = true, nil, nil
		client.signal()
	}

	// Clear client and operations records and release the selected cursor handles.
	// f.handleIDCtr = 1
	f.clients = make(map[uint64]*fsCursorClient)
	f.handleIDToOps = make(map[uint64]unixfs.FSCursorOps)
	for id, localCursor := range f.handleIDToCursor {
		if id == 1 && !releaseRoot {
			localCursor.clients = nil
			localCursor.stopWatching()
			continue
		}
		// NOTE: release calls the actual Release function in a separate goroutine to avoid deadlocks.
		localCursor.release()
		localCursor.opsHandleID, localCursor.proxyHandleID = nil, nil
		localCursor.clients = nil
		delete(f.handleIDToCursor, id)
	}
	f.broadcastLocked()
	f.mtx.Unlock()
}

// getWaitChLocked returns a channel that is closed when broadcastLocked is called.
func (f *FSCursorService) getWaitChLocked() <-chan struct{} {
	if f.bcastCh == nil {
		f.bcastCh = make(chan struct{})
	}
	return f.bcastCh
}

// broadcastLocked notifies any waiters that cursors have changed resolution state.
func (f *FSCursorService) broadcastLocked() {
	if f.bcastCh != nil {
		close(f.bcastCh)
		f.bcastCh = nil
	}
}

// TODO: if GetProxyCursor returns the same FSCursor or GetCursorOps returns
// the same ops, in other words, if those calls re-use objects multiple times,
// the service treats those objects as separate objects here.
//
// Treating reused objects as separate objects may spuriously release cursors.
// The client will re-build the cursors in this case.
// if this is a real performance issue we can add mapping for this later.
const _ int = 0

// _ is a type assertion
var _ unixfs_rpc.SRPCFSCursorServiceServer = (*FSCursorService)(nil)
