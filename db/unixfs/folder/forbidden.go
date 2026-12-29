package folder

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// CanonicalizeRoots returns a deduplicated slice containing both the cleaned
// absolute path and the symlink-resolved canonical path for every non-empty
// entry in paths.
func CanonicalizeRoots(paths []string) []string {
	// Deduplicate cleaned and canonicalized forms for each input path.
	roots := make([]string, 0, len(paths)*2)
	seen := make(map[string]struct{}, len(paths)*2)
	add := func(p string) {
		// Ignore empty or already-recorded roots.
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; ok {
			return
		}
		seen[clean] = struct{}{}
		roots = append(roots, clean)
	}
	for _, raw := range paths {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		abs := raw
		if resolvedAbs, err := filepath.Abs(raw); err == nil {
			abs = resolvedAbs
		}
		add(abs)
		add(resolveCanonicalPath(abs))
	}
	return roots
}

// ForbiddenRootsForHome returns the canonical Spacewave state directories
// under homeDir (or os.UserHomeDir when homeDir is empty) and
// SPACEWAVE_STATE_PATH that backup and FolderLink unconditionally refuse to
// capture.
func ForbiddenRootsForHome(homeDir string) []string {
	// Collect the default ~/.spacewave root and any configured state path.
	var candidates []string
	if homeDir != "" {
		candidates = append(candidates, filepath.Join(homeDir, ".spacewave"))
	} else if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".spacewave"))
	}
	if statePath := os.Getenv("SPACEWAVE_STATE_PATH"); statePath != "" {
		candidates = append(candidates, statePath)
	}
	return CanonicalizeRoots(candidates)
}

// IsForbiddenPath reports whether candidate or its symlink-resolved canonical
// path equals or lies inside any root in roots.
func IsForbiddenPath(candidate string, roots []string) bool {
	if isForbiddenPath(candidate, roots) {
		return true
	}
	canonical := resolveCanonicalPath(candidate)
	return canonical != filepath.Clean(candidate) && isForbiddenPath(canonical, roots)
}

// forbiddenRootsWithOptions merges default Spacewave state roots with an
// optional non-default homeDir and any extra forbidden paths.
func forbiddenRootsWithOptions(homeDir string, extra []string) []string {
	// Combine default roots, homeDir/.spacewave, and caller-supplied exclusions.
	var candidates []string
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		candidates = append(candidates, filepath.Join(home, ".spacewave"))
	}
	if strings.TrimSpace(homeDir) != "" {
		candidates = append(candidates, filepath.Join(homeDir, ".spacewave"))
	}
	if statePath := os.Getenv("SPACEWAVE_STATE_PATH"); statePath != "" {
		candidates = append(candidates, statePath)
	}
	candidates = append(candidates, extra...)
	return CanonicalizeRoots(candidates)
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
