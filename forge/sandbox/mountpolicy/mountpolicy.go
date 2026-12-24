// Package sandbox_mountpolicy resolves the mounts of a sandbox start request and
// refuses each one the Device does not allow. A backend mounts only what Resolve
// returns, so no mount can be skipped or reach a path outside the allowlist.
package sandbox_mountpolicy

import (
	"path"
	"strings"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/unixfs"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// ErrTargetDenied is returned for a mount target a sandbox may not cover.
var ErrTargetDenied = errors.New("sandbox: mount target denied")

// protectedTargets are the guest trees no mount may cover or sit inside, because
// the kernel and the sandbox's own supervisor depend on them.
var protectedTargets = []string{"/proc", "/sys", "/dev"}

// Mount is one mount a backend must make, in the order Resolve returns it.
type Mount struct {
	// Kind is MOUNT_KIND_HOST_BIND, MOUNT_KIND_UNIXFS, MOUNT_KIND_TMPFS,
	// MOUNT_KIND_CACHE, or MOUNT_KIND_GIT_DIR.
	Kind forge_sandbox.MountKind
	// Target is the clean absolute path inside the sandbox.
	Target string
	// ReadOnly mounts the target read-only. It is always set for a Git directory,
	// which a sandbox changes only through the Git RPCs.
	ReadOnly bool
	// HostPath is the allowed, symlink-free host path of a host bind, or the
	// directory the Worker keeps for a cache.
	HostPath string
	// Cursor is the resolved tree of a UnixFS or Git mount. The caller of Start owns it.
	Cursor unixfs.FSCursor
}

// Resolve checks every mount of req, first its spec's and then its Worker's, and
// returns them in that order. It fails on
// the first mount it cannot allow, so a sandbox never starts without a mount its
// spec asked for.
func Resolve(req *forge_sandbox.StartRequest, hostPaths *HostPaths) ([]Mount, error) {
	requested := req.MountedSpec().GetMounts()
	mounts := make([]Mount, 0, len(requested))
	for _, m := range requested {
		// Check the target against the guest's protected trees and the mounts
		// before it.
		target := m.GetTarget()
		if err := checkTarget(target, mounts); err != nil {
			return nil, err
		}
		out := Mount{Kind: m.GetKind(), Target: target, ReadOnly: m.GetReadOnly()}

		// Resolve the source of each kind, and refuse a kind this build lacks.
		switch m.GetKind() {
		case forge_sandbox.MountKind_MOUNT_KIND_TMPFS:
		case forge_sandbox.MountKind_MOUNT_KIND_UNIXFS, forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR:
			out.ReadOnly = out.ReadOnly || m.GetKind() == forge_sandbox.MountKind_MOUNT_KIND_GIT_DIR
			out.Cursor = req.MountCursors[target]
			if out.Cursor == nil {
				return nil, errors.Errorf("sandbox: %s mount %q at %q was not resolved", m.GetKind().String(), m.GetSource(), target)
			}
		case forge_sandbox.MountKind_MOUNT_KIND_CACHE:
			// The Worker chose this directory, so the allowlist does not apply.
			out.HostPath = req.CacheDirs[target]
			if out.HostPath == "" {
				return nil, errors.Errorf("sandbox: cache mount %q was not resolved", target)
			}
		case forge_sandbox.MountKind_MOUNT_KIND_UNKNOWN, forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND:
			resolved, err := hostPaths.Resolve(m.GetSource(), req.StagedRoots)
			if err != nil {
				return nil, errors.Wrapf(err, "mount %q", target)
			}
			out.Kind = forge_sandbox.MountKind_MOUNT_KIND_HOST_BIND
			out.HostPath = resolved
		default:
			return nil, errors.Wrapf(forge_sandbox.ErrCapabilitiesUnmet, "unknown mount kind %s at %q", m.GetKind().String(), target)
		}
		mounts = append(mounts, out)
	}
	return mounts, nil
}

// checkTarget refuses a target that is not a clean absolute path, that covers
// the root or a protected tree, or that would hide a mount in earlier.
func checkTarget(target string, earlier []Mount) error {
	// Require one spelling per path, so comparisons below are exact.
	if !path.IsAbs(target) || path.Clean(target) != target || strings.ContainsRune(target, 0) {
		return errors.Wrapf(ErrTargetDenied, "%q is not a clean absolute path", target)
	}
	if target == "/" {
		return errors.Wrap(ErrTargetDenied, "a mount may not replace the sandbox root")
	}
	for _, protected := range protectedTargets {
		if contains(protected, target) {
			return errors.Wrapf(ErrTargetDenied, "%q is inside %s", target, protected)
		}
	}

	// Refuse a mount that would cover one the spec already asked for.
	for _, m := range earlier {
		if contains(target, m.Target) {
			return errors.Wrapf(ErrTargetDenied, "%q would hide the mount at %q", target, m.Target)
		}
	}
	return nil
}

// contains reports whether the clean absolute path p is dir or is below it.
func contains(dir, p string) bool {
	return p == dir || strings.HasPrefix(p, dir+"/")
}
