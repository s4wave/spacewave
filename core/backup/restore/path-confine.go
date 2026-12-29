package backup_restore

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pkg/errors"
)

// CleanHomeRelPath validates and normalizes a slash-separated home-relative
// path, rejecting absolute paths, parent traversal, backslashes, NUL bytes,
// and any path targeting ~/.spacewave/.
func CleanHomeRelPath(rel string) (string, error) {
	// Reject empty paths, NUL bytes, backslashes, and absolute paths.
	trimmed := strings.TrimSpace(rel)
	if trimmed == "" || strings.ContainsRune(trimmed, 0) || strings.Contains(trimmed, "\\") {
		return "", errors.Wrapf(ErrSymlinkEscape, "invalid relative path %q", rel)
	}
	if strings.HasPrefix(trimmed, "/") {
		return "", errors.Wrapf(ErrSymlinkEscape, "absolute path %q not allowed", rel)
	}

	// Reject any dot or parent traversal segment before cleaning.
	for seg := range strings.SplitSeq(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", errors.Wrapf(ErrSymlinkEscape, "invalid path segment in %q", rel)
		}
	}
	clean := path.Clean(trimmed)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || strings.HasPrefix(clean, "/") {
		return "", errors.Wrapf(ErrSymlinkEscape, "path %q escapes home directory", rel)
	}

	// Unconditionally refuse ~/.spacewave and any child beneath it, case-insensitively
	// for macOS APFS and HFS+ volumes.
	firstSeg, _, _ := strings.Cut(clean, "/")
	if strings.EqualFold(firstSeg, ".spacewave") {
		return "", errors.Wrapf(ErrForbiddenPath, "path %q", rel)
	}
	return clean, nil
}

// CanonicalizeHomeDir resolves homeDir to a canonical path while rejecting a
// symlink at homeDir itself.
func CanonicalizeHomeDir(homeDir string) (string, error) {
	// Require a non-empty path and reject a symlink target at homeDir.
	if strings.TrimSpace(homeDir) == "" {
		return "", ErrHomeDirRequired
	}
	absHome, err := filepath.Abs(homeDir)
	if err != nil {
		return "", errors.Wrap(err, "resolve target home directory")
	}
	if info, err := os.Lstat(absHome); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", errors.Wrapf(ErrSymlinkEscape, "target home %q is a symlink", absHome)
		}
	} else if !os.IsNotExist(err) {
		return "", errors.Wrap(err, "stat target home directory")
	}

	// Resolve existing ancestor symlinks (such as /var -> /private/var on macOS).
	cur := absHome
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", errors.Wrap(evalErr, "canonicalize target home directory")
			}
			for _, t := range slices.Backward(tail) {
				resolved = filepath.Join(resolved, t)
			}
			return resolved, nil
		} else if !os.IsNotExist(err) {
			return "", errors.Wrap(err, "stat home ancestor")
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return absHome, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// ConfinedHomePath joins rel below canonHome while verifying that no existing
// intermediate component is a symlink escaping canonHome. When allowLeafSymlink
// is false, an existing symlink at the leaf is also rejected.
func ConfinedHomePath(canonHome, rel string, allowLeafSymlink bool) (string, error) {
	// Normalize and validate rel before touching the filesystem.
	cleanRel, err := CleanHomeRelPath(rel)
	if err != nil {
		return "", err
	}

	// Walk every existing component beneath canonHome and reject symlink traversal.
	segments := strings.Split(cleanRel, "/")
	cur := canonHome
	for i, seg := range segments {
		cur = filepath.Join(cur, seg)
		isLeaf := i == len(segments)-1
		info, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			break
		}
		if err != nil {
			return "", errors.Wrapf(err, "lstat %q", cur)
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if isLeaf && allowLeafSymlink {
				break
			}
			return "", errors.Wrapf(ErrSymlinkEscape, "path %q traverses symlink %q", rel, cur)
		}
		resolved, err := filepath.EvalSymlinks(cur)
		if err != nil {
			return "", errors.Wrapf(err, "eval symlinks %q", cur)
		}
		relCheck, err := filepath.Rel(canonHome, resolved)
		if err != nil {
			return "", errors.Wrapf(err, "rel check %q", cur)
		}
		normCheck := path.Clean(filepath.ToSlash(relCheck))
		if normCheck == "." || normCheck == ".." || strings.HasPrefix(normCheck, "../") {
			return "", errors.Wrapf(ErrSymlinkEscape, "path %q escapes %q", rel, canonHome)
		}
	}

	// Confirm the final lexical destination stays strictly inside canonHome.
	candidate := filepath.Join(canonHome, filepath.FromSlash(cleanRel))
	relOut, err := filepath.Rel(canonHome, candidate)
	if err != nil {
		return "", errors.Wrapf(err, "rel check %q", candidate)
	}
	normOut := path.Clean(filepath.ToSlash(relOut))
	if normOut == "." || normOut == ".." || strings.HasPrefix(normOut, "../") {
		return "", errors.Wrapf(ErrSymlinkEscape, "path %q escapes %q", rel, canonHome)
	}
	return candidate, nil
}

// SanitizeSecretFilename derives a safe single-component filename from
// displayName or objectKey with zero path separators or traversal characters.
func SanitizeSecretFilename(displayName, objectKey string) string {
	// Prefer displayName, falling back to the trailing segment of objectKey.
	raw := strings.TrimSpace(displayName)
	if raw == "" {
		raw = path.Base(strings.TrimSpace(objectKey))
	}

	// Replace unsafe runes with underscores and trim leading dots.
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	clean := strings.TrimLeft(b.String(), ".")
	if clean == "" {
		return "secret"
	}
	return clean
}

// DefaultSecretDestRelPath computes the confined home-relative destination
// path for one portable secret item.
func DefaultSecretDestRelPath(item SecretItem, overrides map[string]string) (string, error) {
	// Honor an explicit per-key override or item destination first.
	if override, ok := overrides[item.ObjectKey]; ok && strings.TrimSpace(override) != "" {
		return CleanHomeRelPath(override)
	}
	if strings.TrimSpace(item.DestRelPath) != "" {
		return CleanHomeRelPath(item.DestRelPath)
	}

	// Route SSH private keys into ~/.ssh/ and other secrets into a dedicated directory.
	name := SanitizeSecretFilename(item.DisplayName, item.ObjectKey)
	if item.Kind == "ssh_private_key" {
		return CleanHomeRelPath(".ssh/" + name)
	}
	return CleanHomeRelPath(".spacewave-restored-secrets/" + name)
}

// CanonicalizePath resolves target to an absolute canonical path by evaluating
// symlinks on its deepest existing ancestor (and leaf if it exists).
func CanonicalizePath(target string) (string, error) {
	// Convert to an absolute path before walking ancestors.
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return "", errors.Wrap(err, "resolve path")
	}

	// Walk up to the deepest existing ancestor so symlinks on existing segments resolve.
	cur := absTarget
	var tail []string
	for {
		if _, err := os.Lstat(cur); err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", errors.Wrap(evalErr, "canonicalize path")
			}
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved, nil
		} else if !os.IsNotExist(err) {
			return "", errors.Wrap(err, "stat path ancestor")
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return absTarget, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}
