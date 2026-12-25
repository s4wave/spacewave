package unixfs

import (
	"cmp"
	"io/fs"
	"path"
	"strings"
)

// PathSeparator is the universally used path separator.
const PathSeparator = '/'

// SplitPath splits a path string.
// Absolute paths are ignored (converted to relative paths starting at ./).
// Returns if the path was absolute or relative.
func SplitPath(tpath string) (out []string, isAbsolute bool) {
	// Normalize the path and record whether it starts at the root.
	tpath = path.Clean(tpath)
	if len(tpath) >= 1 && tpath[0] == PathSeparator {
		isAbsolute = true
		tpath = tpath[1:]
	}

	// check for ./
	if len(tpath) >= 2 && tpath[0] == '.' && tpath[1] == PathSeparator {
		tpath = tpath[2:] // Can path.Clean leave a ./ prefix?
	}
	if len(tpath) == 0 || (len(tpath) == 1 && tpath[0] == '.') {
		return nil, isAbsolute
	}
	return strings.Split(tpath, string([]rune{PathSeparator})), isAbsolute
}

// JoinPath joins a list of path components to a path.
func JoinPath(pathc []string, isAbsolute bool) string {
	// Join the path components and preserve the absolute path marker.
	p := strings.Join(pathc, string([]rune{PathSeparator}))
	if isAbsolute {
		p = string([]rune{PathSeparator}) + p
	}
	cleanPath := path.Clean(p)
	if !isAbsolute && cleanPath[0] == '/' {
		if len(cleanPath) == 1 {
			cleanPath = "."
		} else {
			cleanPath = cleanPath[1:]
		}
	}
	return cleanPath
}

// SplitLinkTarget splits the target of a symbolic link into components without
// cleaning it, so JoinLinkTarget returns the same bytes. A stored target may not
// have an empty component, so a component keeps the repeated slashes beside it.
// The target "/" alone becomes "/.".
func SplitLinkTarget(target string) (parts []string, isAbsolute bool) {
	// Set leading slashes aside for the first component.
	rest, isAbsolute := strings.CutPrefix(target, "/")
	if rest == "" {
		return []string{"."}, isAbsolute
	}
	first := strings.TrimLeft(rest, "/")
	leading := rest[:len(rest)-len(first)]

	// Give every other empty component to the one before it.
	for part := range strings.SplitSeq(first, "/") {
		if part == "" && len(parts) != 0 {
			parts[len(parts)-1] += "/"
			continue
		}
		parts = append(parts, part)
	}
	parts[0] = leading + parts[0]
	return parts, isAbsolute
}

// JoinLinkTarget returns the target of a symbolic link with the components that
// SplitLinkTarget or SplitPath returned.
func JoinLinkTarget(parts []string, isAbsolute bool) string {
	target := strings.Join(parts, "/")
	if isAbsolute {
		return "/" + target
	}
	return cmp.Or(target, ".")
}

// JoinPathPts joins multiple path parts slices.
// (concats the slices together).
func JoinPathPts(pts ...[]string) []string {
	if len(pts) == 0 {
		return nil
	}
	out := make([]string, 0, len(pts)*len(pts[0]))
	for _, pti := range pts {
		out = append(out, pti...)
	}
	return out
}

// CleanSplitValidateRelativePath cleans a path, splits it, and validates it.
// Coerces the path to be a relative path, not absolute.
func CleanSplitValidateRelativePath(filePath string) (pathPts []string, err error) {
	// Normalize the path into a valid relative filesystem path.
	filePath = path.Clean(filePath)
	if filePath == "/" || filePath == "." {
		filePath = ""
	}
	if filePath != "" && filePath[0] == PathSeparator {
		filePath = filePath[1:]
	}
	if filePath != "" && !fs.ValidPath(filePath) {
		return nil, fs.ErrInvalid
	}

	// Split the validated path into components for traversal.
	pathPts, _ = SplitPath(filePath)
	return pathPts, nil
}
