//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"context"

	"github.com/pkg/errors"
	git_world "github.com/s4wave/spacewave/db/git/world"
	"github.com/s4wave/spacewave/db/unixfs"
	unixfs_world "github.com/s4wave/spacewave/db/unixfs/world"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
	git_repofs "github.com/s4wave/spacewave/sdk/git/repofs"
	s4wave_git_world "github.com/s4wave/spacewave/sdk/git/world"
)

// sandboxCursors holds what one sandbox run reads. The reconciler owns it for the
// lifetime of the run and releases it after the runtime stops.
type sandboxCursors struct {
	*forge_sandbox.ResolvedMounts
	// watched lists the cursor of each UnixFS mount with the object it follows.
	watched []watchedMount
	// git executes the Git RPCs of the writable Git mount, nil without one.
	git *s4wave_git_world.WorktreeRPC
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
	if c != nil {
		c.Release()
	}
}

// addCursor records the cursor mounted at target.
func (c *sandboxCursors) addCursor(target string, cursor unixfs.FSCursor) {
	if c.Cursors == nil {
		c.Cursors = make(map[string]unixfs.FSCursor)
	}
	c.Cursors[target] = cursor
}

// apply sets everything the run reads on req.
func (c *sandboxCursors) apply(req *forge_sandbox.StartRequest) {
	c.Apply(req)
	if c.git != nil {
		req.GitRPC = c.git.Call
	}
}

// resolveCursors opens what one run of spec reads: what the Worker's MountResolver
// opens, and each Git mount, whose RPCs only the reconciler serves.
func (r *Reconciler) resolveCursors(ctx context.Context, spec *forge_sandbox.SandboxSpec) (*sandboxCursors, error) {
	// Open the root, the UnixFS mounts and the caches.
	out, err := r.mounts.resolve(ctx, spec)
	if err != nil {
		return nil, err
	}

	// Open each Git mount by its target.
	for _, m := range spec.GetMounts() {
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR {
			continue
		}
		if err := r.resolveGitMount(ctx, m, out); err != nil {
			out.release()
			return nil, errors.Wrapf(err, "sandbox mount %s", m.GetTarget())
		}
	}
	return out, nil
}

// ResolveMounts opens what spec reads from the Space and from this Worker's
// caches. It leaves out Git mounts, so a backend refuses them.
func (r *MountResolver) ResolveMounts(ctx context.Context, spec *forge_sandbox.SandboxSpec) (*forge_sandbox.ResolvedMounts, error) {
	cursors, err := r.resolve(ctx, spec)
	if err != nil {
		return nil, err
	}
	return cursors.ResolvedMounts, nil
}

// resolve opens the root of spec when it is a Space UnixFS object or a signed
// release, each UnixFS mount and each cache mount. The root is read-only here:
// backends layer their own copy-on-write overlay over it. A writable mount writes
// through FSWriter as World ops authored by the Worker peer. Every mount follows
// its object, so a command can wait for a World revision. A UnixFS object costs
// one type lookup and no block reads; openReleaseRoot states what a release costs.
func (r *MountResolver) resolve(ctx context.Context, spec *forge_sandbox.SandboxSpec) (*sandboxCursors, error) {
	// Resolve the caches first, since they hold nothing to release.
	cacheDirs, err := r.resolveCacheDirs(ctx, spec)
	if err != nil {
		return nil, err
	}
	out := &sandboxCursors{ResolvedMounts: &forge_sandbox.ResolvedMounts{CacheDirs: cacheDirs}}

	// Resolve the root when the Space holds it.
	if key := spec.GetRoot().GetUnixfs().GetObjectKey(); key != "" {
		fsType, err := r.lookupFsType(ctx, key)
		if err != nil {
			return nil, errors.Wrapf(err, "sandbox root %s", key)
		}
		out.Root = unixfs_world.NewFSCursor(r.le, r.ws, key, fsType, nil, false)
	}
	if release := spec.GetRoot().GetOsRelease(); release != nil {
		root, err := r.openReleaseRoot(ctx, release.GetReleaseObjectKey())
		if err != nil {
			return nil, errors.Wrapf(err, "sandbox root release %q", release.GetReleaseObjectKey())
		}
		out.Root = root
	}

	// Resolve each UnixFS mount by its target.
	for _, m := range spec.GetMounts() {
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_UNIXFS {
			continue
		}

		// Open the UnixFS object, writable unless the mount is read-only.
		key := m.GetSource()
		fsType, err := r.lookupFsType(ctx, key)
		if err != nil {
			out.Release()
			return nil, errors.Wrapf(err, "sandbox mount %s", m.GetTarget())
		}
		var cursor *unixfs_world.FSCursor
		if m.GetReadOnly() {
			cursor = unixfs_world.NewFSCursor(r.le, r.ws, key, fsType, nil, true)
		} else {
			cursor, _ = unixfs_world.NewFSCursorWithWriter(ctx, r.le, r.ws, key, fsType, r.peerID)
		}
		out.addCursor(m.GetTarget(), cursor)
		out.watched = append(out.watched, watchedMount{key: key, cursor: cursor})
	}
	return out, nil
}

// resolveGitMount opens the .git directory of the git/worktree object that m
// names and adds it to out, with the Git RPCs of the worktree unless m is
// read-only. The cursor follows the worktree until it is released, even after
// ctx ends.
func (r *Reconciler) resolveGitMount(ctx context.Context, m *forge_sandbox.Mount, out *sandboxCursors) error {
	// Refuse a missing object or another type now, not at the first read.
	key := m.GetSource()
	if _, err := git_world.WorktreeLookupRepoKey(ctx, r.ws, key); err != nil {
		return err
	}

	// Serve the directory, and the RPCs that change what it shows.
	out.addCursor(m.GetTarget(), git_repofs.NewWorktreeFSCursor(context.WithoutCancel(ctx), r.ws, key))
	if !m.GetReadOnly() {
		out.git = s4wave_git_world.NewWorktreeRPC(r.le, r.b, r.engine, r.ws, key)
	}
	return nil
}

// lookupFsType returns the UnixFS type of the World object key, failing when
// the object is missing.
func (r *MountResolver) lookupFsType(ctx context.Context, key string) (unixfs_world.FSType, error) {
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
