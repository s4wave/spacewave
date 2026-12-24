package sandbox_mountpolicy

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"

	"github.com/pkg/errors"
	forge_sandbox "github.com/s4wave/spacewave/forge/sandbox"
)

// HostPaths is the Device-local allowlist of host paths a sandbox may use. Any
// writer of a Space can write a SandboxSpec, so the host path in a spec is only a
// request. A nil or empty allowlist refuses every host path.
type HostPaths struct {
	// roots are the clean absolute paths whose trees may be used.
	roots []string
}

// NewHostPaths builds an allowlist from the operator's absolute paths. Each path
// allows itself and everything below it.
func NewHostPaths(roots ...string) (*HostPaths, error) {
	h := &HostPaths{roots: make([]string, 0, len(roots))}
	for _, root := range roots {
		if root == "" {
			continue
		}
		if !filepath.IsAbs(root) {
			return nil, errors.Errorf("sandbox: allowed host path must be absolute: %q", root)
		}
		h.roots = append(h.roots, filepath.Clean(root))
	}
	return h, nil
}

// Resolve returns source with its symlinks followed, when that path is inside
// the allowlist or inside one of staged, the directories the Worker itself
// created for this run. The check runs on the followed path, so a symlink inside
// an allowed tree cannot lead out. It fails with ErrPolicyDenied otherwise,
// whether or not source exists, so a refusal tells the writer of a spec nothing
// about the host. Only a path missing from an allowed tree fails with
// fs.ErrNotExist.
func (h *HostPaths) Resolve(source string, staged []string) (string, error) {
	// Refuse before touching the filesystem when nothing is allowed.
	if !filepath.IsAbs(source) {
		return "", errors.Wrapf(forge_sandbox.ErrPolicyDenied, "host path must be absolute: %q", source)
	}
	roots := slices.Clone(staged)
	if h != nil {
		roots = append(roots, h.roots...)
	}
	if len(roots) == 0 {
		return "", errors.Wrapf(forge_sandbox.ErrPolicyDenied, "this Device allows no host path: %q", source)
	}

	// Follow every symlink, and compare the result with each allowed root.
	clean := filepath.Clean(source)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil && missingInside(roots, clean) {
		return "", errors.Wrapf(err, "sandbox: resolve host path %q", source)
	}
	if err != nil || !insideResolved(roots, resolved) {
		return "", errors.Wrapf(forge_sandbox.ErrPolicyDenied, "host path %q is not in this Device's allowlist", source)
	}
	return resolved, nil
}

// ResolveNew is Resolve for a file that may not exist yet, such as a socket that
// a sandbox creates. The directory of a missing file must exist and be allowed.
func (h *HostPaths) ResolveNew(source string, staged []string) (string, error) {
	// Resolve an existing file like any other path.
	resolved, err := h.Resolve(source, staged)
	if !errors.Is(err, fs.ErrNotExist) {
		return resolved, err
	}

	// Resolve the directory of a missing one.
	clean := filepath.Clean(source)
	dir, err := h.Resolve(filepath.Dir(clean), staged)
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, filepath.Base(clean)), nil
}

// inside reports whether path is root or below it, by name alone.
func inside(root, path string) bool {
	rel, err := filepath.Rel(root, path)
	return err == nil && filepath.IsLocal(rel)
}

// insideResolved reports whether path, whose symlinks were followed, is inside
// one of roots, whose own symlinks are followed too.
func insideResolved(roots []string, path string) bool {
	return slices.ContainsFunc(roots, func(root string) bool {
		allowed, err := filepath.EvalSymlinks(root)
		return err == nil && inside(allowed, path)
	})
}

// missingInside reports whether path, which cannot be resolved, is missing from
// one of roots rather than hidden behind a symlink that leads out of them.
func missingInside(roots []string, path string) bool {
	// Require a path that is inside a root by name.
	named := func(path string) bool {
		return slices.ContainsFunc(roots, func(root string) bool { return inside(root, path) })
	}
	if !named(path) {
		return false
	}

	// Follow the deepest part that exists. A dangling symlink exists itself, but
	// does not resolve.
	for ; named(path); path = filepath.Dir(path) {
		if _, err := os.Lstat(path); err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(path)
		return err == nil && insideResolved(roots, resolved)
	}
	return true
}
