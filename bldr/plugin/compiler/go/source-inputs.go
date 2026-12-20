package bldr_plugin_compiler_go

import (
	"os"
	"path/filepath"

	"github.com/pkg/errors"
)

// resolvePgoProfile returns the absolute path of the project relative CPU
// profile pgoProfile under sourcePath, or empty when none is configured. A
// configured profile that is missing fails the build rather than silently
// producing a plain build.
func resolvePgoProfile(sourcePath, pgoProfile string) (string, error) {
	// Build without a profile unless one is configured.
	if pgoProfile == "" {
		return "", nil
	}
	if err := ValidatePgoProfile(pgoProfile); err != nil {
		return "", errors.Wrap(err, "pgo_profile")
	}

	// Resolve the profile under the source path and require a regular file.
	profilePath := filepath.Join(sourcePath, filepath.FromSlash(pgoProfile))
	fileInfo, err := os.Stat(profilePath)
	if err != nil {
		return "", errors.Wrap(err, "pgo_profile")
	}
	if fileInfo.IsDir() {
		return "", errors.Errorf("pgo_profile: %s is a directory", pgoProfile)
	}
	return profilePath, nil
}

// existingSourceFiles resolves existing source-relative inputs to full paths.
// The Go input filter requires paths rooted in the builder's source directory.
func existingSourceFiles(sourcePath string, relPaths ...string) []string {
	var existing []string
	for _, relPath := range relPaths {
		if relPath == "" {
			continue
		}
		absPath := filepath.Join(sourcePath, relPath)
		fileInfo, err := os.Stat(absPath)
		if err != nil || fileInfo.IsDir() {
			continue
		}
		existing = append(existing, absPath)
	}
	return existing
}

// existingSourceDirs filters source-relative directory paths to absolute paths that exist.
func existingSourceDirs(sourcePath string, relPaths ...string) ([]string, []string) {
	var existingAbs []string
	var existingRel []string
	for _, relPath := range relPaths {
		if relPath == "" {
			continue
		}
		absPath := filepath.Join(sourcePath, relPath)
		fileInfo, err := os.Stat(absPath)
		if err != nil || !fileInfo.IsDir() {
			continue
		}
		existingAbs = append(existingAbs, absPath)
		existingRel = append(existingRel, relPath)
	}
	return existingAbs, existingRel
}
