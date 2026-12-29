package folder

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// forbiddenRoots returns the canonical Spacewave state directories that
// FolderLink unconditionally refuses to capture.
func forbiddenRoots() []string {
	// Collect the default ~/.spacewave root and any configured state path.
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".spacewave"))
	}
	if statePath := os.Getenv("SPACEWAVE_STATE_PATH"); statePath != "" {
		if abs, err := filepath.Abs(statePath); err == nil {
			candidates = append(candidates, abs)
		}
	}

	// Clean each root and include its symlink-resolved form, even when the leaf
	// directory does not exist yet.
	roots := make([]string, 0, len(candidates)*2)
	seen := make(map[string]struct{}, len(candidates)*2)
	add := func(p string) {
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		roots = append(roots, clean)
	}
	for _, raw := range candidates {
		add(raw)
		add(resolveCanonicalPath(raw))
	}
	return roots
}

// resolveCanonicalPath resolves symlinks along p, walking up to the nearest
// existing ancestor when p does not exist yet and re-joining the remaining
// path components.
func resolveCanonicalPath(p string) string {
	// Resolve the whole path directly when it exists.
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return filepath.Clean(resolved)
	}

	// Walk up until an existing ancestor resolves, then re-join the tail.
	var tail []string
	cur := clean
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return clean
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		resolved, err := filepath.EvalSymlinks(cur)
		if err != nil {
			continue
		}
		slices.Reverse(tail)
		parts := make([]string, 0, 1+len(tail))
		parts = append(parts, filepath.Clean(resolved))
		parts = append(parts, tail...)
		return filepath.Join(parts...)
	}
}

// isForbiddenPath reports whether candidate equals or lies inside any root in
// roots using normalized relative paths.
func isForbiddenPath(candidate string, roots []string) bool {
	clean := filepath.Clean(candidate)
	for _, root := range roots {
		rel, err := filepath.Rel(root, clean)
		if err != nil {
			continue
		}
		slash := filepath.ToSlash(rel)
		if slash == "." || (slash != ".." && !strings.HasPrefix(slash, "../")) {
			return true
		}
	}
	return false
}
