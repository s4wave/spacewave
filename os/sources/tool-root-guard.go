package os_sources

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// ToolRootMarkerFile is the regular marker file required inside every
// dedicated trusted host toolroot directory.
const ToolRootMarkerFile = ".spacewave-toolroot"

// TrustedToolRootGuard enforces symlink-aware confinement of host toolroot and
// bind-mount paths to dedicated trusted toolroot directories outside host OS
// system and user directories.
type TrustedToolRootGuard struct {
	// TrustedBaseDirs lists dedicated parent directories permitted to contain
	// disposable sandbox toolroots. Every host toolroot must resolve strictly
	// beneath one of these directories.
	TrustedBaseDirs []string
	// RequireMarker enforces that ToolRootMarkerFile exists as a regular
	// non-symlink file inside every validated toolroot directory.
	RequireMarker bool
}

// NewTrustedToolRootGuard constructs a fail-closed guard permitting host
// toolroots only inside trustedBaseDirs with ToolRootMarkerFile present.
func NewTrustedToolRootGuard(trustedBaseDirs ...string) *TrustedToolRootGuard {
	return &TrustedToolRootGuard{
		TrustedBaseDirs: trustedBaseDirs,
		RequireMarker:   true,
	}
}

// WriteToolRootMarker writes the dedicated ToolRootMarkerFile into toolRootDir
// so TrustedToolRootGuard can verify toolRootDir is an intentional toolroot.
func WriteToolRootMarker(toolRootDir string) error {
	// Confirm toolRootDir exists as a real directory before writing marker.
	info, err := os.Lstat(toolRootDir)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return errors.Wrapf(ErrHostRootForbidden, "toolroot %q must be a real directory", toolRootDir)
	}

	// Create the marker once. Never follow an existing marker symlink or
	// truncate a file linked into the tool root.
	marker, err := os.OpenFile(filepath.Join(toolRootDir, ToolRootMarkerFile), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return marker.Close()
}

// ValidateToolRoot resolves symlinks across every ancestor and top-level child
// of rawPath, rejects host system/user directories and symlink escapes, and
// requires rawPath to reside strictly inside g.TrustedBaseDirs with a valid
// ToolRootMarkerFile when g.RequireMarker is true.
func (g *TrustedToolRootGuard) ValidateToolRoot(rawPath string) (string, error) {
	// Require an explicit guard with at least one dedicated trusted base directory.
	if g == nil || len(g.TrustedBaseDirs) == 0 {
		return "", errors.Wrap(ErrHostRootForbidden, "dedicated trusted toolroot base directory is required")
	}
	resolved, err := ResolveAndValidateHostPath("sandbox toolroot", rawPath, true)
	if err != nil {
		return "", err
	}

	// Verify resolved resides strictly inside one resolved trusted base directory
	// and that no relative component beneath that base is a symlink.
	if err := matchTrustedBaseDir(rawPath, resolved, g.TrustedBaseDirs); err != nil {
		return "", err
	}

	// Require the dedicated marker file and verify no interior symlink escapes.
	if g.RequireMarker {
		markerPath := filepath.Join(resolved, ToolRootMarkerFile)
		mInfo, mErr := os.Lstat(markerPath)
		if mErr != nil || mInfo.Mode()&os.ModeSymlink != 0 || !mInfo.Mode().IsRegular() {
			return "", errors.Wrapf(ErrHostRootForbidden, "toolroot %q missing regular %s marker", rawPath, ToolRootMarkerFile)
		}
	}
	if err := checkToolRootInteriorSymlinks(resolved); err != nil {
		return "", err
	}
	return resolved, nil
}

// ResolveAndValidateHostPath performs lexical validation, resolves symlinks on
// disk (when present or when mustExist is true), inspects every ancestor for
// symlink escapes into host system/user trees, and fails closed on any violation.
func ResolveAndValidateHostPath(label, rawPath string, mustExist bool) (string, error) {
	// Reject raw lexical path violations and parent-directory traversal first.
	if err := validateDisposableHostPathLexical(label, rawPath); err != nil {
		return "", err
	}
	cleaned := filepath.Clean(strings.TrimSpace(rawPath))

	// Check every ancestor component on disk for symlink escapes to host/user dirs.
	if err := inspectAncestorSymlinks(label, cleaned); err != nil {
		return "", err
	}

	// Stat and resolve the full path via EvalSymlinks when present on disk.
	info, statErr := os.Lstat(cleaned)
	if statErr != nil {
		if os.IsNotExist(statErr) && !mustExist {
			return cleaned, nil
		}
		return "", errors.Wrapf(ErrHostRootForbidden, "%s %q cannot be verified on disk: %v", label, rawPath, statErr)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", errors.Wrapf(ErrHostRootForbidden, "%s %q must not be a symlink", label, rawPath)
	}
	resolved, err := filepath.EvalSymlinks(cleaned)
	if err != nil {
		return "", errors.Wrapf(ErrHostRootForbidden, "%s %q symlink resolution failed: %v", label, rawPath, err)
	}
	if err := validateResolvedHostPath(label, resolved); err != nil {
		return "", err
	}
	if mustExist && !info.IsDir() {
		return "", errors.Wrapf(ErrHostRootForbidden, "%s %q must be a directory", label, rawPath)
	}
	return resolved, nil
}

// inspectAncestorSymlinks walks every ancestor of cleaned on disk and rejects
// any symlink pointing at host / or forbidden host system/user directories.
func inspectAncestorSymlinks(label, cleaned string) error {
	// Build ancestor prefixes from root down to cleaned.
	parts := strings.Split(strings.TrimPrefix(cleaned, "/"), "/")
	var cur strings.Builder
	for _, part := range parts {
		if part == "" {
			continue
		}
		cur.WriteString("/" + part)
		info, err := os.Lstat(cur.String())
		if err != nil {
			if os.IsNotExist(err) {
				break
			}
			return errors.Wrapf(ErrHostRootForbidden, "%s ancestor %q stat failed: %v", label, cur.String(), err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			continue
		}
		target, eErr := filepath.EvalSymlinks(cur.String())
		if eErr != nil {
			return errors.Wrapf(ErrHostRootForbidden, "%s symlink ancestor %q cannot resolve: %v", label, cur.String(), eErr)
		}
		if !isPermittedOSTempAlias(cur.String(), target) {
			return errors.Wrapf(ErrHostRootForbidden, "%s traverses symlink %q", label, cur.String())
		}
	}
	return nil
}

// isPermittedOSTempAlias allows only standard platform /tmp -> /private/tmp or
// /var -> /private/var OS aliases on macOS when strictly serving temp dirs.
func isPermittedOSTempAlias(linkPath, resolvedTarget string) bool {
	return (linkPath == "/tmp" && resolvedTarget == "/private/tmp") ||
		(linkPath == "/var" && resolvedTarget == "/private/var")
}

// matchTrustedBaseDir verifies resolved sits strictly inside one resolved
// directory in trustedBases (each itself validated outside host/user trees).
func matchTrustedBaseDir(rawPath, resolved string, trustedBases []string) error {
	// Resolve each trusted base directory and check strict containment.
	for _, base := range trustedBases {
		if strings.TrimSpace(base) == "" {
			continue
		}
		baseResolved, err := filepath.EvalSymlinks(filepath.Clean(base))
		if err != nil {
			continue
		}
		if err := validateResolvedHostPath("trusted base", baseResolved); err != nil {
			continue
		}
		rel, err := filepath.Rel(baseResolved, resolved)
		if err != nil {
			continue
		}
		if rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil
		}
	}
	return errors.Wrapf(ErrHostRootForbidden, "toolroot %q (%q) is outside dedicated trusted toolroot base directories", rawPath, resolved)
}

// checkToolRootInteriorSymlinks validates every link without walking through
// directory links. Root.Stat rejects absolute links and intermediate escapes.
func checkToolRootInteriorSymlinks(resolved string) error {
	root, err := os.OpenRoot(resolved)
	if err != nil {
		return err
	}
	defer root.Close()

	// A partial walk cannot establish containment.
	return filepath.WalkDir(resolved, func(path string, entry os.DirEntry, err error) error {
		// Resolve links from the open root, leaving ordinary entries untouched.
		if err != nil || entry.Type()&os.ModeSymlink == 0 {
			return err
		}
		rel, err := filepath.Rel(resolved, path)
		if err != nil {
			return err
		}
		if _, err := root.Stat(rel); err != nil {
			return errors.Wrapf(ErrHostRootForbidden, "unresolved or escaping toolroot link %q: %v", path, err)
		}
		return nil
	})
}

// validateResolvedHostPath rejects "/", host system trees, and host user home
// directories on a symlink-resolved canonical path.
func validateResolvedHostPath(label, resolved string) error {
	// Reject empty, non-absolute, root "/", and system/user prefixes.
	cleaned := filepath.Clean(strings.TrimSpace(resolved))
	if cleaned == "" || cleaned == "." || cleaned == "/" || !strings.HasPrefix(cleaned, "/") {
		return errors.Wrapf(ErrHostRootForbidden, "%s %q resolves to host /", label, resolved)
	}
	for _, prefix := range forbiddenHostPrefixes {
		if cleaned == prefix || strings.HasPrefix(cleaned, prefix+"/") {
			return errors.Wrapf(ErrHostRootForbidden, "%s %q resolves inside forbidden host directory %s", label, resolved, prefix)
		}
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" && home != "/" {
		cleanHome := filepath.Clean(home)
		if realHome, rErr := filepath.EvalSymlinks(cleanHome); rErr == nil {
			cleanHome = realHome
		}
		if cleaned == cleanHome || strings.HasPrefix(cleaned, cleanHome+"/") {
			return errors.Wrapf(ErrHostRootForbidden, "%s %q resolves inside host user directory", label, resolved)
		}
	}
	return nil
}
