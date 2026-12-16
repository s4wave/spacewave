package unixfs

import (
	"context"
	"sync/atomic"

	unixfs_errors "github.com/s4wave/spacewave/db/unixfs/errors"
)

// FSHandleCursor implements a FSCursor attached to a FSHandle.
type FSHandleCursor struct {
	// released indicates this FSHandleCursor was released.
	released atomic.Bool
	// handle is the FSHandle.
	handle *FSHandle
	// releaseHandle indicates Release should release the FSHandle.
	releaseHandle bool
	// relFunc is the function to call when released.
	// relFunc may be nil.
	relFunc func()
}

// NewFSHandleCursor constructs a new FSHandleCursor attached to the given FSHandle.
//
// if releaseHandle is set, the Release function will also release the FSHandle.
// if relFunc is set, the release function will be called when the FSHandleCursor is released.
func NewFSHandleCursor(handle *FSHandle, releaseHandle bool, relFunc func()) *FSHandleCursor {
	return &FSHandleCursor{handle: handle, releaseHandle: releaseHandle, relFunc: relFunc}
}

// CheckReleased checks if the fscursor is released without locking anything.
func (f *FSHandleCursor) CheckReleased() bool {
	if f.handle.CheckReleased() {
		f.released.Store(true)
		return true
	}
	return f.released.Load()
}

// GetCursorOps returns the interface implementing FSHandleCursorOps.
// Called after AddChangeCb and only if GetProxyCursor returns nil, nil.
// Return nil, nil to indicate this position is null (nothing here).
// Return nil, ErrReleased to indicate this FSHandleCursor was released.
func (f *FSHandleCursor) GetCursorOps(ctx context.Context) (FSCursorOps, error) {
	// Require a live cursor and handle before resolving operations.
	if f.released.Load() {
		return nil, unixfs_errors.ErrReleased
	}
	if f.handle.CheckReleased() {
		f.released.Store(true)
		return nil, unixfs_errors.ErrReleased
	}
	_, ops, err := f.handle.GetOps(ctx)
	if err != nil {
		return nil, err
	}
	if ops == nil {
		return nil, nil
	}
	return &handleCursorOps{FSCursorOps: ops, cursor: f}, nil
}

// handleCursorOps is the ops of an FSHandleCursor. They are the handle's ops,
// which a cursor that does not own its handle leaves open when it releases, so
// they also report released once the cursor is: an FSCursor's ops end with it.
type handleCursorOps struct {
	FSCursorOps
	// cursor is the cursor the ops were returned for.
	cursor *FSHandleCursor
}

// UnwrapCursorOps returns the handle's ops the wrapper reports for, so an
// implementation that moves or copies between its own ops can recognize them.
func (o *handleCursorOps) UnwrapCursorOps() FSCursorOps {
	return o.FSCursorOps
}

// CheckReleased checks if the handle's ops or the cursor are released.
func (o *handleCursorOps) CheckReleased() bool {
	return o.FSCursorOps.CheckReleased() || o.cursor.CheckReleased()
}

// Release releases the filesystem cursor.
// note: locks rmtx. must NOT be locked when calling.
func (f *FSHandleCursor) Release() {
	if !f.released.Swap(true) && f.releaseHandle {
		f.handle.Release()
		if f.relFunc != nil {
			f.relFunc()
		}
	}
}

// AddChangeCb is not applicable.
func (f *FSHandleCursor) AddChangeCb(cb FSCursorChangeCb) {}

// GetProxyCursor is not applicable to a FSHandle cursor.
func (f *FSHandleCursor) GetProxyCursor(ctx context.Context) (FSCursor, error) {
	return nil, nil
}

// _ is a type assertion
var _ FSCursor = (*FSHandleCursor)(nil)
