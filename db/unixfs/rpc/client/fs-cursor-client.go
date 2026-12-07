package unixfs_rpc_client

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"

	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_rpc "github.com/s4wave/spacewave/db/unixfs/rpc"
)

// FSCursorClient is the cursor returned by GetProxyCursor on FSCursor.
// It is recommended to use FSCursor instead as it will automatically re-connect.
//
// this cursor manages the event watching loop on FSCursor.
// the cursor will be released if the FSCursorClient RPC is canceled.
type FSCursorClient struct {
	// remoteFSCursor implements FSCursor with remote rootCursorHandleID.
	*remoteFSCursor
	// ctx is the context to use for global operations (release handle).
	ctx context.Context
	// cancel cancels the context for the cursor client.
	cancel context.CancelFunc
	// client is the client object for requests.
	client unixfs_rpc.SRPCFSCursorServiceClient
	// clientHandleID is the client handle id to use for requests.
	clientHandleID uint64
	// mtx guards the fields below.
	mtx sync.Mutex
	// cursors maps a remote cursor id to its live local cursors.
	// The server returns one remote handle for repeated lookups of a path,
	// and counts one reference per reply. Each reply gets its own local
	// cursor, and each local cursor sends one release, so the counts match.
	// A reply whose caller gave up is released on arrival (callForHandle).
	cursors map[uint64][]*remoteFSCursor
}

// BuildFSCursorClient constructs & initializes the FSCursorClient, starting the
// management goroutine and initializing a client id with the remote service.
//
// does not return until the init message is received from the remote.
// the context is used for the persistent goroutine.
func BuildFSCursorClient(rctx context.Context, client unixfs_rpc.SRPCFSCursorServiceClient) (*FSCursorClient, error) {
	// Open the cursor event stream with a cancelable client lifetime.
	ctx, ctxCancel := context.WithCancel(rctx)
	strm, err := client.FSCursorClient(ctx, &unixfs_rpc.FSCursorClientRequest{})
	if err != nil {
		ctxCancel()
		return nil, err
	}

	// Receive the initial cursor response before exposing the client.
	resp, err := strm.Recv()
	if err != nil {
		ctxCancel()
		_ = strm.Close()
		return nil, err
	}

	// handle error response
	if err := resp.GetUnixfsError().ToGoError(); err != nil {
		ctxCancel()
		_ = strm.Close()
		return nil, err
	}

	// handle successful init
	initMsg := resp.GetInit()
	if initMsg == nil {
		ctxCancel()
		_ = strm.Close()
		return nil, errors.New("unexpected non-init msg as first response to FSCursorClient")
	}

	// Require server handles for both the client and its root cursor.
	clientHandleID, rootCursorHandleID := initMsg.GetClientHandleId(), initMsg.GetCursorHandleId()
	if clientHandleID == 0 {
		ctxCancel()
		_ = strm.Close()
		return nil, errors.New("unexpected empty client handle id in fs cursor client init")
	}
	if rootCursorHandleID == 0 {
		ctxCancel()
		_ = strm.Close()
		return nil, errors.New("unexpected empty root cursor handle id in fs cursor client init")
	}

	// Register the root cursor and start receiving events for the client.
	fsc := &FSCursorClient{
		ctx:            ctx,
		cancel:         ctxCancel,
		client:         client,
		clientHandleID: clientHandleID,
		cursors:        make(map[uint64][]*remoteFSCursor, 1),
	}
	fsc.remoteFSCursor = newRemoteFSCursor(fsc, rootCursorHandleID)
	fsc.cursors[rootCursorHandleID] = []*remoteFSCursor{fsc.remoteFSCursor}
	go fsc.execute(ctx, strm)

	return fsc, nil
}

// execute is the goroutine managing the FSCursorClient.
func (c *FSCursorClient) execute(ctx context.Context, strm unixfs_rpc.SRPCFSCursorService_FSCursorClientClient) {
	// Release client handles and close the event stream when reception ends.
	defer func() {
		// Cancel the client lifetime before retiring its registered handles.
		c.Release()

		// Mark the registered cursors and their operations released under the client lock.
		c.mtx.Lock()
		for _, cursors := range c.cursors {
			for _, remoteCursor := range cursors {
				remoteCursor.released.Store(true)
				remoteCursor.takeChangeChLocked()
			}
		}
		c.cursors = make(map[uint64][]*remoteFSCursor)
		c.mtx.Unlock()

		// Close the remote event stream after retiring the local handles.
		_ = strm.Close()
	}()

	// Receive cursor changes for the lifetime of the remote event stream.
	msg := &unixfs_rpc.FSCursorClientResponse{}
	for {
		// Receive the next cursor event into the reusable response.
		msg.Reset()
		if err := strm.RecvTo(msg); err != nil {
			return
		}

		// Apply cursor changes received from the remote filesystem.
		switch resp := msg.GetBody().(type) {
		case *unixfs_rpc.FSCursorClientResponse_CursorChange:
			if ch := resp.CursorChange; ch != nil {
				c.handleCursorChange(ctx, ch)
			}
		}
	}
}

// handleCursorChange handles an incoming cursor change message.
func (c *FSCursorClient) handleCursorChange(ctx context.Context, ch *unixfs_rpc.FSCursorChange) {
	// Ignore cursor events without a remote handle.
	cursorHandleID := ch.GetCursorHandleId()
	if cursorHandleID == 0 {
		return
	}

	// Lock the cursor registry while applying the remote change.
	c.mtx.Lock()
	defer c.mtx.Unlock()

	// Retire every local cursor for a released remote handle; their
	// operations follow them. End the connection if its root went away.
	cursors := c.cursors[cursorHandleID]
	if ch.Released {
		delete(c.cursors, cursorHandleID)
		for _, cursor := range cursors {
			cursor.released.Store(true)
			if cursor == c.remoteFSCursor {
				c.cancel()
			}
		}
	}

	// Wake open listings and forward the change to each cursor's callbacks.
	for _, cursor := range cursors {
		cursor.takeChangeChLocked()
		if len(cursor.cbs) != 0 {
			change := ch.ToFSCursorChange()
			change.Cursor = cursor
			cursor.cbs = cursor.cbs.CallCbs(change)
		}
	}
}

// ingestCursorLocked registers a local cursor for one remote reply carrying
// cursorHandleID. Each call returns a new cursor, even for a handle already
// held, because the server counts one reference per reply and each cursor
// releases exactly one. Expects mtx is locked.
func (c *FSCursorClient) ingestCursorLocked(cursorHandleID uint64) *remoteFSCursor {
	cursor := newRemoteFSCursor(c, cursorHandleID)
	c.cursors[cursorHandleID] = append(c.cursors[cursorHandleID], cursor)
	return cursor
}

// forgetCursorLocked removes a released local cursor from the registry.
// Expects mtx is locked.
func (c *FSCursorClient) forgetCursorLocked(cursor *remoteFSCursor) {
	cursors := c.cursors[cursor.cursorHandleID]
	idx := slices.Index(cursors, cursor)
	if idx == -1 {
		return
	}
	if len(cursors) == 1 {
		delete(c.cursors, cursor.cursorHandleID)
	} else {
		c.cursors[cursor.cursorHandleID] = slices.Delete(cursors, idx, idx+1)
	}
}

// callForHandle runs a request whose reply carries one cursor handle
// reference. The server counts the reference when it replies, so the request
// runs on the client lifetime and its reply always arrives. If ctx ends first,
// callForHandle returns the context's error, and the reply's handle, if any,
// is released when it arrives. call returns the handle with a nil error, or an
// error and no reference.
func (c *FSCursorClient) callForHandle(ctx context.Context, call func(ctx context.Context) (uint64, error)) (uint64, error) {
	// A caller that cannot cancel waits for the reply directly.
	if ctx.Done() == nil {
		return call(c.ctx)
	}

	// Whichever of the reply and the caller's cancellation claims the call
	// first decides who owns the handle.
	const pending, replied, abandoned = 0, 1, 2
	var state atomic.Int32
	var handleID uint64
	var err error
	done := make(chan struct{})
	go func() {
		handleID, err = call(c.ctx)
		if !state.CompareAndSwap(pending, replied) && err == nil && handleID != 0 {
			c.releaseHandle(handleID)
		}
		close(done)
	}()

	// Return the reply, or give it up if the caller's context ends first.
	select {
	case <-done:
	case <-ctx.Done():
		if state.CompareAndSwap(pending, abandoned) {
			return 0, context.Cause(ctx)
		}
		<-done
	}
	return handleID, err
}

// releaseHandle drops one reference this client holds on a remote cursor
// handle. The server may already have retired the cursor or the connection.
func (c *FSCursorClient) releaseHandle(cursorHandleID uint64) {
	_, _ = c.client.ReleaseFSCursor(c.ctx, &unixfs_rpc.ReleaseFSCursorRequest{
		CursorHandleId: cursorHandleID,
		ClientHandleId: c.clientHandleID,
	})
}

// Context ends when the cursor event stream closes or the client is released.
func (c *FSCursorClient) Context() context.Context {
	return c.ctx
}

// Release releases the filesystem cursor client.
// All sub-cursors will be automatically canceled as well.
func (c *FSCursorClient) Release() {
	c.released.Store(true)
	c.cancel()
}

// _ is a type assertion
var _ unixfs.FSCursor = (*FSCursor)(nil)
