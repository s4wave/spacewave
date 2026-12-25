//go:build !tinygo

package s4wave_sandbox_reconciler

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"

	"github.com/pkg/errors"
	"github.com/s4wave/spacewave/db/world"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// SetCacheRoot sets the host directory that holds this Worker's cache mounts.
// Without one the Worker refuses every sandbox with a cache mount. Call it
// before the first resolution.
func (r *MountResolver) SetCacheRoot(dir string) {
	r.cacheRoot = dir
}

// resolveCacheDirs creates the host directory of each cache mount in spec and
// returns them by mount target. The directory is
//
//	<root>/<Space>/<repository>/volume-<name>
//	<root>/<Space>/<repository>/ignored-<workdir and path>
//
// where everything a spec chooses is hashed, except the volume name, which must be
// a plain file name. So a spec cannot name a directory
// outside its own Space's caches. Sandboxes of one Space that name the same
// cache share it. Costs one object read per cache mount.
func (r *MountResolver) resolveCacheDirs(ctx context.Context, spec *forge_sandbox.SandboxSpec) (map[string]string, error) {
	var dirs map[string]string
	for _, m := range spec.GetMounts() {
		// Require a Space, which owns the cache, and a place to keep it.
		if m.GetKind() != forge_sandbox.MountKind_MOUNT_KIND_CACHE {
			continue
		}
		spaceID := r.currentSpaceID()
		if spaceID == "" || r.cacheRoot == "" {
			return nil, errors.Errorf("sandbox cache mount %s: this Worker keeps no caches", m.GetTarget())
		}

		// Refuse a repository the Space does not have.
		repoKey := m.GetCache().GetRepoObjectKey()
		obj, found, err := r.ws.GetObject(ctx, repoKey)
		world.ReleaseObjectState(obj)
		if err != nil {
			return nil, errors.Wrapf(err, "sandbox cache mount %s", m.GetTarget())
		}
		if !found {
			return nil, errors.Errorf("sandbox cache mount %s: repository %s not found", m.GetTarget(), repoKey)
		}

		// Create the directory. Only this user may read it on the host.
		name, err := cacheDirName(spec, m)
		if err != nil {
			return nil, errors.Wrapf(err, "sandbox cache mount %s", m.GetTarget())
		}
		dir := filepath.Join(r.cacheRoot, hashCacheKey(spaceID), hashCacheKey(repoKey), name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, errors.Wrap(err, "create sandbox cache directory")
		}
		if dirs == nil {
			dirs = make(map[string]string)
		}
		dirs[m.GetTarget()] = dir
	}
	return dirs, nil
}

// cacheDirName returns the directory name of m's cache inside its repository's.
func cacheDirName(spec *forge_sandbox.SandboxSpec, m *forge_sandbox.Mount) (string, error) {
	// Name a volume by its name. Check it here too, where it becomes a path, since
	// a spec from the World need not have passed validation.
	if volume := m.GetCache().GetVolume(); volume != nil {
		if err := volume.Validate(); err != nil {
			return "", err
		}
		return "volume-" + volume.GetName(), nil
	}

	// Name an ignored directory by its workdir and its path there, so the same
	// directory of two workdirs never mixes.
	rel, err := spec.IgnoredCachePath(m)
	if err != nil {
		return "", err
	}
	return "ignored-" + hashCacheKey(m.GetCache().GetIgnored().GetWorkdirObjectKey(), rel), nil
}

// hashCacheKey returns a file name unique to parts. It hashes each part first,
// so parts never run into each other.
func hashCacheKey(parts ...string) string {
	all := sha256.New()
	for _, part := range parts {
		sum := sha256.Sum256([]byte(part))
		_, _ = all.Write(sum[:])
	}
	return hex.EncodeToString(all.Sum(nil))
}
