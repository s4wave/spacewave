//go:build !js

package storage_native

import (
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// volumeFile returns the file of the Volume id with extension ext, always a
// direct child of rootDir. Slashes in the id become underscores. It refuses a
// backslash and a colon on every platform, since Windows reads them as a path.
func volumeFile(rootDir, id, ext string) (string, error) {
	filename := strings.ReplaceAll(id, "/", "_") + ext
	if strings.ContainsAny(filename, "\\:") || filepath.Clean(filename) != filename {
		return "", errors.Errorf("invalid storage id: %s", filename)
	}
	return filepath.Join(rootDir, filename), nil
}
