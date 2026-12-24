package forge_sandbox

import (
	"context"

	"github.com/s4wave/spacewave/db/unixfs"
)

// MountResolver opens what a spec reads from the Space and from its Worker's own
// disk: a root stored in the Space, UnixFS mounts and cache mounts. It leaves
// every other root and mount to the backend.
type MountResolver interface {
	// ResolveMounts opens the root and mounts of spec, or opens nothing and
	// returns an error. An error is ErrPolicyDenied when this Device's policy
	// refuses them, so another Worker may still run spec. The caller releases the
	// result after the runtime stops.
	ResolveMounts(ctx context.Context, spec *SandboxSpec) (*ResolvedMounts, error)
}

// ResolvedMounts holds what a MountResolver opened for one run.
type ResolvedMounts struct {
	// Root is the root's cursor, or nil when the root is not in the Space.
	Root unixfs.FSCursor
	// Cursors maps each MOUNT_KIND_UNIXFS mount's target to its cursor.
	Cursors map[string]unixfs.FSCursor
	// CacheDirs maps each MOUNT_KIND_CACHE mount's target to its host directory.
	CacheDirs map[string]string
}

// Apply sets the resolved root and mounts on req. It keeps req's root when
// nothing was resolved for it.
func (m *ResolvedMounts) Apply(req *StartRequest) {
	// Leave req alone when there is nothing to set.
	if m == nil || req == nil {
		return
	}

	// Hand the cursors and directories to the backend.
	if m.Root != nil {
		req.RootCursor = m.Root
	}
	req.MountCursors = m.Cursors
	req.CacheDirs = m.CacheDirs
}

// Release releases every cursor. Safe on nil.
func (m *ResolvedMounts) Release() {
	// Accept the empty result of a failed resolution.
	if m == nil {
		return
	}

	// Release the root and each mount. Cache directories outlive the run.
	if m.Root != nil {
		m.Root.Release()
	}
	for _, cursor := range m.Cursors {
		cursor.Release()
	}
}
