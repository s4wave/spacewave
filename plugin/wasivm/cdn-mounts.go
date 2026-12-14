package wasivm_plugin

import (
	"context"
	"sync"

	"github.com/aperturerobotics/controllerbus/bus"
	"github.com/aperturerobotics/util/broadcast"
	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/core/cdn"
	cdn_sharedobject "github.com/s4wave/spacewave/core/cdn/sharedobject"
	"github.com/s4wave/spacewave/db/block"
	"github.com/sirupsen/logrus"
)

// cdnMountFunc mounts the World of the CDN Space spaceID.
type cdnMountFunc func(ctx context.Context, le *logrus.Entry, b bus.Bus, spaceID string) (*cdn_sharedobject.MountedWorld, error)

// mountCdnWorld mounts the CDN Space spaceID from the configured CDN origin.
func mountCdnWorld(ctx context.Context, le *logrus.Entry, b bus.Bus, spaceID string) (*cdn_sharedobject.MountedWorld, error) {
	baseURL := cdn.BaseURL()
	w, err := cdn_sharedobject.MountWorld(ctx, le, b, baseURL, spaceID)
	return w, errors.Wrapf(err, "mount the CDN Space %s from %s", spaceID, baseURL)
}

// defaultCdnMounts shares the CDN mounts of every VM and run in the process.
var defaultCdnMounts = newCdnMounts(mountCdnWorld)

// cdnMounts shares one mounted World, and so one CDN transport and its cache,
// among every reader of a CDN Space on a bus. A VM booting a published image
// reads through the mount the other VMs on the image already filled. The mount
// keeps the head it mounted until its last reader releases it.
type cdnMounts struct {
	// mount mounts a CDN Space.
	mount cdnMountFunc

	// mtx guards entries and the reference counts and results of each entry.
	mtx sync.Mutex
	// entries holds the mount of each Space on each bus.
	entries map[cdnMountKey]*cdnMount
}

// cdnMountKey identifies the mount of a CDN Space on a bus.
type cdnMountKey struct {
	// b is the bus the mount resolves block types on.
	b bus.Bus
	// spaceID is the CDN Space.
	spaceID string
}

// cdnMount is one shared mount of a CDN Space.
type cdnMount struct {
	// key identifies the mount.
	key cdnMountKey
	// cancel ends the mount's own context.
	cancel context.CancelFunc
	// ready closes once the mount finished, with world or err set.
	ready chan struct{}
	// stats broadcasts each change of the store's stats.
	stats broadcast.Broadcast

	// refs counts the holders of the mount. Guarded by cdnMounts.mtx.
	refs int
	// mounted is set once the mount finished. Guarded by cdnMounts.mtx.
	mounted bool
	// world is the mounted World, set before ready closes.
	world *cdn_sharedobject.MountedWorld
	// err is the error of the mount, set before ready closes.
	err error
}

// newCdnMounts constructs an empty mount table using mount.
func newCdnMounts(mount cdnMountFunc) *cdnMounts {
	return &cdnMounts{mount: mount, entries: make(map[cdnMountKey]*cdnMount)}
}

// acquire returns the mount of the CDN Space spaceID on b, mounting it when
// nobody holds it. The mount outlives ctx; ctx only bounds the wait. Release
// the mount with release.
func (m *cdnMounts) acquire(ctx context.Context, le *logrus.Entry, b bus.Bus, spaceID string) (*cdnMount, error) {
	// Join the mount of the Space, or start one.
	key := cdnMountKey{b: b, spaceID: spaceID}
	m.mtx.Lock()
	e := m.entries[key]
	start := e == nil
	if start {
		mountCtx, cancel := context.WithCancel(block.WithReadClass(context.WithoutCancel(ctx), block.ReadInteractive))
		e = &cdnMount{key: key, cancel: cancel, ready: make(chan struct{})}
		m.entries[key] = e
		go m.run(mountCtx, le, e)
	}
	e.refs++
	m.mtx.Unlock()

	// Wait for the mount to finish.
	select {
	case <-ctx.Done():
		m.release(e)
		return nil, context.Cause(ctx)
	case <-e.ready:
	}
	if e.err != nil {
		m.release(e)
		return nil, e.err
	}
	return e, nil
}

// acquireExisting returns the finished mount of spaceID on b when someone
// holds it. Release the mount with release.
func (m *cdnMounts) acquireExisting(b bus.Bus, spaceID string) (*cdnMount, bool) {
	// Hold the finished mount, if any, under the table lock.
	m.mtx.Lock()
	defer m.mtx.Unlock()
	e := m.entries[cdnMountKey{b: b, spaceID: spaceID}]
	if e == nil || !e.mounted || e.err != nil {
		return nil, false
	}
	e.refs++
	return e, true
}

// run mounts the Space of e, then publishes the result. A mount whose holders
// all left while it mounted is released here.
func (m *cdnMounts) run(ctx context.Context, le *logrus.Entry, e *cdnMount) {
	// Mount the Space and forward its stats to the mount's watchers.
	world, err := m.mount(ctx, le, e.key.b, e.key.spaceID)
	if err == nil {
		world.Store.SetStatsChangedCallback(func() {
			e.stats.HoldLock(func(broadcast func(), _ func() <-chan struct{}) {
				broadcast()
			})
		})
	}

	// Publish the result, dropping a failed or abandoned mount from the table.
	m.mtx.Lock()
	e.world, e.err, e.mounted = world, err, true
	abandoned := e.refs == 0
	if (err != nil || abandoned) && m.entries[e.key] == e {
		delete(m.entries, e.key)
	}
	m.mtx.Unlock()
	close(e.ready)

	// Release a mount nobody holds anymore.
	if abandoned {
		e.cancel()
		if world != nil {
			world.Release()
		}
	}
}

// release drops one hold of e. The last hold closes the mount, or leaves it
// to run when the mount has not finished.
func (m *cdnMounts) release(e *cdnMount) {
	// Drop the hold and the table entry with the last one.
	m.mtx.Lock()
	e.refs--
	last := e.refs == 0
	if last && m.entries[e.key] == e {
		delete(m.entries, e.key)
	}
	mounted := e.mounted
	m.mtx.Unlock()

	// Close the finished mount once nobody holds it.
	if last {
		e.cancel()
		if mounted && e.world != nil {
			e.world.Release()
		}
	}
}

// count returns the number of mounts in the table.
func (m *cdnMounts) count() int {
	m.mtx.Lock()
	defer m.mtx.Unlock()
	return len(m.entries)
}
