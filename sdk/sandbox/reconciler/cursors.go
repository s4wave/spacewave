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

// resolveCursors opens the Space UnixFS objects spec names as its root and as
// UnixFS mounts. The root is read-only here: backends layer their own
// copy-on-write overlay over it. A writable mount writes through FSWriter as
// World ops authored by the Worker peer. Opening a cursor is lazy, so this
// costs one object type lookup per object and no block reads.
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
		var cursor unixfs.FSCursor
		if m.GetReadOnly() {
			cursor = unixfs_world.NewFSCursor(r.le, r.ws, key, fsType, nil, false)
		} else {
			cursor, _ = unixfs_world.NewFSCursorWithWriter(ctx, r.le, r.ws, key, fsType, r.peerID)
		}
		if out.mounts == nil {
			out.mounts = make(map[string]unixfs.FSCursor)
		}
		out.mounts[m.GetTarget()] = cursor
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
