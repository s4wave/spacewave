//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// sandboxCursors holds the Space UnixFS cursors one sandbox run reads: its
// root and each MOUNT_KIND_UNIXFS mount. The reconciler owns them for the
// lifetime of the run and releases them after the runtime stops.
type sandboxCursors struct {
	// root is the SandboxRoot UnixFS object cursor, nil for other roots.
	root unixfs.FSCursor
	// mounts maps each UnixFS mount target to its cursor.
	mounts map[string]unixfs.FSCursor
	// watched lists the cursor of each UnixFS mount with the object it follows.
	watched []watchedMount
}

// watchedMount is one UnixFS mount's cursor, which follows its World object.
type watchedMount struct {
	// key is the World object key.
	key string
	// cursor applies each revision of the object in turn.
	cursor *unixfs_world.FSCursor
}

// waitWorldRevision waits until the World reached rev and every UnixFS mount
// serves its object as of then or later. It returns at once for rev 0 and ends
// with ctx. Costs one object read per UnixFS mount.
func (c *sandboxCursors) waitWorldRevision(ctx context.Context, ws world.WorldState, rev uint64) error {
	// Wait for the World itself. A sandbox without UnixFS mounts still waits, so
	// the revision means the same for every sandbox.
	if rev == 0 {
		return nil
	}
	if _, err := ws.WaitSeqno(ctx, rev); err != nil {
		return errors.Wrapf(err, "wait for world revision %d", rev)
	}
	if c == nil {
		return nil
	}

	// Wait for each mount to apply its object's revision at that point.
	for _, m := range c.watched {
		if err := m.waitCurrent(ctx, ws); err != nil {
			return errors.Wrapf(err, "wait for sandbox mount of %s", m.key)
		}
	}
	return nil
}

// waitCurrent waits until the cursor applied the object revision ws has now.
func (m *watchedMount) waitCurrent(ctx context.Context, ws world.WorldState) error {
	// Read the revision to wait for.
	obj, found, err := ws.GetObject(ctx, m.key)
	defer world.ReleaseObjectState(obj)
	if err != nil {
		return err
	}
	if !found {
		return errors.New("object not found")
	}
	_, rev, err := obj.GetRootRef(ctx)
	if err != nil {
		return err
	}

	// Open the root if nothing read the mount yet. The cursor follows its
	// object only once it is open.
	if _, err := m.cursor.GetProxyCursor(ctx); err != nil {
		return err
	}
	return m.cursor.WaitObjectRev(ctx, rev)
}

// release releases every cursor. Safe on nil.
func (c *sandboxCursors) release() {
	if c == nil {
		return
	}
	if c.root != nil {
		c.root.Release()
	}
	for _, m := range c.mounts {
		m.Release()
	}
}

// apply sets the resolved cursors on req.
func (c *sandboxCursors) apply(req *forge_sandbox.StartRequest) {
	if c == nil || req == nil {
		return
	}
	req.RootCursor = c.root
	req.MountCursors = c.mounts
}

// resolveMounts opens what spec mounts: its Space UnixFS objects, which the
// caller releases after the run, and its caches on this host.
func (r *Reconciler) resolveMounts(ctx context.Context, spec *forge_sandbox.SandboxSpec) (*sandboxCursors, map[string]string, error) {
	// Resolve the caches first, since they hold nothing to release.
	cacheDirs, err := r.resolveCacheDirs(ctx, spec)
	if err != nil {
		return nil, nil, err
	}
	cursors, err := r.resolveCursors(ctx, spec)
	if err != nil {
		return nil, nil, err
	}
	return cursors, cacheDirs, nil
}

// resolveCursors opens the Space UnixFS objects spec names as its root and as
// UnixFS mounts. The root is read-only here: backends layer their own
// copy-on-write overlay over it. A writable mount writes through FSWriter as
// World ops authored by the Worker peer. Every mount follows its object, so a
// command can wait for a World revision. Opening a cursor is lazy, so this costs
// one object type lookup per object and no block reads.
func (r *Reconciler) resolveCursors(ctx context.Context, spec *forge_sandbox.SandboxSpec) (*sandboxCursors, error) {
	out := &sandboxCursors{}

	// Resolve the root when it is a Space UnixFS object.
	if key := spec.GetRoot().GetUnixfs().GetObjectKey(); key != "" {
		fsType, err := r.lookupFsType(ctx, key)
		if err != nil {
			return nil, errors.Wrapf(err, "sandbox root %s", key)
		}
		out.root = unixfs_world.NewFSCursor(r.le, r.ws, key, fsType, nil, false)
	}

	// Resolve each UnixFS mount by its target.
	for _, m := range spec.GetMounts() {
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_UNIXFS {
			continue
		}
		key := m.GetSource()
		fsType, err := r.lookupFsType(ctx, key)
		if err != nil {
			out.release()
			return nil, errors.Wrapf(err, "sandbox mount %s", m.GetTarget())
		}
		var cursor *unixfs_world.FSCursor
		if m.GetReadOnly() {
			cursor = unixfs_world.NewFSCursor(r.le, r.ws, key, fsType, nil, true)
		} else {
			cursor, _ = unixfs_world.NewFSCursorWithWriter(ctx, r.le, r.ws, key, fsType, r.peerID)
		}
		if out.mounts == nil {
			out.mounts = make(map[string]unixfs.FSCursor)
		}
		out.mounts[m.GetTarget()] = cursor
		out.watched = append(out.watched, watchedMount{key: key, cursor: cursor})
	}
	return out, nil
}

// lookupFsType returns the UnixFS type of the World object key, failing when
// the object is missing.
func (r *Reconciler) lookupFsType(ctx context.Context, key string) (unixfs_world.FSType, error) {
	// Refuse a missing object, which LookupFsType reports as untyped.
	obj, found, err := r.ws.GetObject(ctx, key)
	world.ReleaseObjectState(obj)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, errors.Errorf("unixfs object %s not found", key)
	}
	fsType, _, err := unixfs_world.LookupFsType(ctx, r.ws, key)
	return fsType, err
}
