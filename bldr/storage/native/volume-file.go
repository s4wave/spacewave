//go:build !js

package storage_native

import (
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
)

// volumeFile returns the file of the Volume id with extension ext, always a
// direct child of rootDir. Slashes in the id become underscores. It refuses
// empty ids, NUL bytes, backslashes, and colons on every platform.
func volumeFile(rootDir, id, ext string) (string, error) {
	if id == "" || strings.ContainsRune(id, '\x00') {
		return "", errors.Errorf("invalid storage id: %q", id)
	}
	filename := strings.ReplaceAll(id, "/", "_") + ext
	if strings.ContainsAny(filename, "\\:") || filepath.Clean(filename) != filename {
		return "", errors.Errorf("invalid storage id: %s", filename)
	}
	return filepath.Join(rootDir, filename), nil
}
