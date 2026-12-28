package forge_sandbox

import (
	"path"
	"strings"

	"github.com/pkg/errors"
)

// maxCacheVolumeName bounds CacheVolume.Name in bytes.
const maxCacheVolumeName = 64

// validateMounts checks each mount in order. A kind this version does not know
// is refused, since a backend would otherwise bind its source as a host path.
func validateMounts(mounts []*Mount) error {
	// Index the cleaned targets of the earlier cursor mounts, so a later mount
	// of one target finds it without rescanning the earlier mounts.
	mountedCursorTargets := make(map[string]struct{}, len(mounts))
	for i, m := range mounts {
		// Require a known kind and an absolute target.
		if _, known := MountKind_name[int32(m.GetKind())]; !known {
			return errors.Errorf("sandbox: unknown mount kind %d for target %q", m.GetKind(), m.GetTarget())
		}
		if !strings.HasPrefix(m.GetTarget(), "/") {
			return errors.Errorf("sandbox: mount target must be absolute: %q", m.GetTarget())
		}

		// Require the source, or the cache, that the kind reads.
		if m.GetKind() == MountKind_MOUNT_KIND_CACHE {
			if err := validateCacheMount(m, mounts[:i]); err != nil {
				return errors.Wrapf(err, "sandbox: cache mount %q", m.GetTarget())
			}
			continue
		}
		if cache := m.GetCache(); cache.GetRepoObjectKey() != "" || cache.GetDirectory() != nil {
			return errors.Errorf("sandbox: mount %q sets cache but is not a cache mount", m.GetTarget())
		}
		if m.GetKind() != MountKind_MOUNT_KIND_TMPFS && strings.TrimSpace(m.GetSource()) == "" {
			return errors.Errorf("sandbox: mount source is required for target %q", m.GetTarget())
		}

		// Refuse a second mount of one target with a cursor, since a backend
		// finds a mount's cursor by its target.
		if m.hasCursor() {
			target := path.Clean(m.GetTarget())
			if _, dup := mountedCursorTargets[target]; dup {
				return errors.Errorf("sandbox: target %q is already mounted", m.GetTarget())
			}
			mountedCursorTargets[target] = struct{}{}
		}
	}
	return validateGitMounts(mounts)
}

// hasCursor reports whether a backend reads the mount through a cursor of a
// Space object.
func (m *Mount) hasCursor() bool {
	return m.GetKind() == MountKind_MOUNT_KIND_UNIXFS || m.GetKind() == MountKind_MOUNT_KIND_GIT_DIR
}

// validateGitMounts checks that each Git mount is a .git directory. The Git RPCs
// of a sandbox serve one worktree, so at most one may be writable.
func validateGitMounts(mounts []*Mount) error {
	var writable string
	for _, m := range mounts {
		// Require the name that Git looks for.
		if m.GetKind() != MountKind_MOUNT_KIND_GIT_DIR {
			continue
		}
		if path.Base(m.GetTarget()) != ".git" {
			return errors.Errorf("sandbox: git mount target must be named .git: %q", m.GetTarget())
		}

		// Allow one writable mount.
		if m.GetReadOnly() {
			continue
		}
		if writable != "" {
			return errors.Errorf("sandbox: git mounts %q and %q are both writable; at most one may be", writable, m.GetTarget())
		}
		writable = m.GetTarget()
	}
	return nil
}

// validateCacheMount checks that m names its cache only by Space objects and a
// plain volume name, never by a path. earlier lists the mounts applied before m.
func validateCacheMount(m *Mount, earlier []*Mount) error {
	// Refuse a host path and a target another mount already uses.
	if m.GetSource() != "" {
		return errors.New("source must be empty, the Worker chooses the directory")
	}
	target := path.Clean(m.GetTarget())
	if target != m.GetTarget() || target == "/" {
		return errors.New("target must be a clean path below the root")
	}
	for _, other := range earlier {
		if path.Clean(other.GetTarget()) == target {
			return errors.New("target is already mounted")
		}
	}

	// Require the repository and one cache directory of it.
	if m.GetCache().GetRepoObjectKey() == "" {
		return errors.New("repo_object_key is required")
	}
	switch dir := m.GetCache().GetDirectory().(type) {
	case *CacheMount_Volume:
		return dir.Volume.Validate()
	case *CacheMount_Ignored:
		_, err := ignoredDirPath(target, dir.Ignored.GetWorkdirObjectKey(), earlier)
		return err
	default:
		return errors.New("volume or ignored is required")
	}
}

// Validate requires a short lowercase name that starts with a letter or digit, so
// it can never be a path or a hidden file.
func (v *CacheVolume) Validate() error {
	// Bound the length.
	name := v.GetName()
	if name == "" || len(name) > maxCacheVolumeName {
		return errors.Errorf("volume name must have 1 to %d characters", maxCacheVolumeName)
	}

	// Check each character.
	for i, c := range []byte(name) {
		alphanumeric := c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
		if !alphanumeric && (i == 0 || c != '.' && c != '_' && c != '-') {
			return errors.Errorf("volume name %q must use a-z, 0-9, '.', '_' and '-' and start with a letter or digit", name)
		}
	}
	return nil
}

// IgnoredCachePath returns the path of an ignored-directory cache mount inside
// its workdir, such as "web/node_modules". The mounts must be valid.
func (s *SandboxSpec) IgnoredCachePath(m *Mount) (string, error) {
	return ignoredDirPath(path.Clean(m.GetTarget()), m.GetCache().GetIgnored().GetWorkdirObjectKey(), s.GetMounts())
}

// ignoredDirPath returns target relative to the UnixFS mount of workdirKey in
// mounts, which must contain target.
func ignoredDirPath(target, workdirKey string, mounts []*Mount) (string, error) {
	// Require the workdir the directory belongs to.
	if workdirKey == "" {
		return "", errors.New("workdir_object_key is required")
	}

	// Find the workdir mount that contains the target.
	for _, m := range mounts {
		if m.GetKind() != MountKind_MOUNT_KIND_UNIXFS || m.GetSource() != workdirKey {
			continue
		}
		prefix := strings.TrimSuffix(path.Clean(m.GetTarget()), "/") + "/"
		if rel, ok := strings.CutPrefix(target, prefix); ok && rel != "" {
			return rel, nil
		}
	}
	return "", errors.Errorf("target is not inside an earlier unixfs mount of %q", workdirKey)
}
