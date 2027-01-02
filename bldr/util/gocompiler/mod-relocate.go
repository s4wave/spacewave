package gocompiler

import (
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/mod/modfile"
)

// dotSlash is "." followed by the OS path separator, such as ./ on Unix.
var dotSlash = string([]rune{'.', os.PathSeparator})

// RelocateGoModFile transforms all references to a new path.
//
// expects the modfile to have been parsed with an absolute path.
func RelocateGoModFile(
	modf *modfile.File,
	nextModPath string,
) error {
	// Identify the original module path for relative replacements.
	prevGoModPath := modf.Syntax.Name

	// has no effect if the path is already absolute.
	modPathAbs, err := filepath.Abs(filepath.Dir(prevGoModPath))
	if err != nil {
		return err
	}

	// Resolve the destination directory for the relocated module.
	nextGoModDir := filepath.Dir(nextModPath)
	codegenModDir, err := filepath.Abs(nextGoModDir)
	if err != nil {
		return err
	}

	// Collect relative replacements using the destination module directory.
	var adjOps [](func() error)
	for _, srcReplace := range modf.Replace {
		newPath := srcReplace.New.Path
		// if the path replacement has a ./ or ../ prefix, update the relative path
		if strings.HasPrefix(newPath, "./") || strings.HasPrefix(newPath, "../") {
			// join the absolute path to the module with the relative replacement
			// prevNewPathAbs is the absolute path to the replacement module.
			prevNewPathAbs := filepath.Join(modPathAbs, newPath)
			// newPathRelative is the relative path from the new module to the replacement.
			newPathRelative, err := filepath.Rel(codegenModDir, prevNewPathAbs)
			if err != nil {
				return err
			}
			// Ensure the relative replacement path starts with ./.
			newPathRelative = ensureStartsWithDotSlash(newPathRelative)
			// Add a new replacement to override the old replacement.
			oldSrcReplacePath := srcReplace.Old.Path
			oldSrcReplaceVersion := srcReplace.Old.Version
			oldSrcReplaceNewVersion := srcReplace.New.Version
			adjOps = append(adjOps, func() error {
				return modf.AddReplace(
					oldSrcReplacePath,
					oldSrcReplaceVersion,
					newPathRelative,
					oldSrcReplaceNewVersion,
				)
			})
		}
	}

	// Apply the replacement paths after inspecting the original module.
	for _, op := range adjOps {
		if err := op(); err != nil {
			return err
		}
	}

	// Remove obsolete module syntax after replacing the paths.
	modf.Cleanup()
	return nil
}

// ensureStartsWithDotSlash returns the string with a ./ or ../ prefix.
func ensureStartsWithDotSlash(p string) string {
	// Require an explicit relative segment (".", "..", "./...", "../...") so
	// dot-prefixed directory names such as ".bldr/foo" are not misread as
	// Go module paths.
	if p == "." || p == ".." ||
		strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") ||
		strings.HasPrefix(p, dotSlash) || strings.HasPrefix(p, ".."+string(os.PathSeparator)) {
		return p
	}
	return dotSlash + p
}
