package unixfs_access

import (
	"context"
	"sync"

	"github.com/s4wave/spacewave/db/unixfs"
)

// RotatingAccess provides a stable AccessUnixFSFunc whose backing provider can rotate.
type RotatingAccess struct {
	// mtx guards current and waiters.
	mtx sync.Mutex
	// current is the active access function.
	current AccessUnixFSFunc
	// waiters are the release callbacks of the accesses not yet released.
	waiters map[uint64]func()
	// nextWaiter is the key of the next entry in waiters.
	nextWaiter uint64
}

// NewRotatingAccess constructs a blocked RotatingAccess.
func NewRotatingAccess() *RotatingAccess {
	return &RotatingAccess{
		current: newBlockedAccess(),
		waiters: make(map[uint64]func()),
	}
}

// AccessUnixFS accesses the current UnixFS provider.
func (r *RotatingAccess) AccessUnixFS(ctx context.Context, released func()) (*unixfs.FSHandle, func(), error) {
	// Snapshot the UnixFS provider and register the access release callback.
	r.mtx.Lock()
	current := r.current
	id := r.nextWaiter
	r.nextWaiter++
	if released != nil {
		r.waiters[id] = released
	}
	r.mtx.Unlock()

	// Access the provider, and forget the callback with the access.
	handle, release, err := current(ctx, released)
	if err != nil {
		r.forget(id)
		return nil, nil, err
	}
	return handle, func() {
		r.forget(id)
		if release != nil {
			release()
		}
	}, nil
}

// forget drops the release callback of an access that ended.
func (r *RotatingAccess) forget(id uint64) {
	r.mtx.Lock()
	defer r.mtx.Unlock()
	delete(r.waiters, id)
}

// SetCurrent sets the current UnixFS provider and releases waiting access attempts.
func (r *RotatingAccess) SetCurrent(fn AccessUnixFSFunc) {
	// Replace the UnixFS provider and detach its pending release callbacks.
	r.mtx.Lock()
	r.current = fn
	waiters := r.waiters
	r.waiters = make(map[uint64]func())
	r.mtx.Unlock()

	// Notify access attempts that their UnixFS provider changed.
	for _, waiter := range waiters {
		waiter()
	}
}

// SetBlocked sets the current UnixFS provider to block until another provider is published.
func (r *RotatingAccess) SetBlocked() {
	r.SetCurrent(newBlockedAccess())
}

func newBlockedAccess() AccessUnixFSFunc {
	return func(ctx context.Context, released func()) (*unixfs.FSHandle, func(), error) {
		<-ctx.Done()
		return nil, nil, ctx.Err()
	}
}
