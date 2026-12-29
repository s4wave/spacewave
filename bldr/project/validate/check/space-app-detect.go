package bldr_project_validate_check

import (
	"io/fs"

	"github.com/pkg/errors"
)

// IsSpaceAppFolder reports whether fsys should be admitted on the two-file
// Space app path rather than as a bldr.star or bldr.yaml project.
func IsSpaceAppFolder(fsys fs.FS) (bool, error) {
	// Folders with a project file always build on their existing path.
	for _, projectName := range []string{"bldr.star", "bldr.yaml"} {
		if exists, err := fileExists(fsys, projectName); err != nil {
			return false, err
		} else if exists {
			return false, nil
		}
	}

	// Admit folders that contain app.ts or view.tsx at the root.
	hasApp, err := fileExists(fsys, "app.ts")
	if err != nil {
		return false, err
	}
	hasView, err := fileExists(fsys, "view.tsx")
	if err != nil {
		return false, err
	}
	return hasApp || hasView, nil
}

// fileExists checks whether a regular file exists at name inside fsys.
func fileExists(fsys fs.FS, name string) (bool, error) {
	info, err := fs.Stat(fsys, name)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, errors.Wrap(err, "stat "+name)
	}
	return !info.IsDir(), nil
}
