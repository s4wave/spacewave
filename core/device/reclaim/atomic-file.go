package device_reclaim

import (
	"os"
	"path/filepath"

	"github.com/pkg/errors"
)

// writeFileAtomic replaces the file at path with data, readable only by its
// owner. A crash leaves the old or the new content. An error after the rename
// means the new content is visible but may not survive a power loss.
func writeFileAtomic(path string, data []byte) error {
	// Create the directory, and make its own entry durable when it is new.
	dir := filepath.Dir(path)
	if _, err := os.Stat(dir); os.IsNotExist(err) {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return errors.Wrap(err, "create directory")
		}
		if err := syncDir(filepath.Dir(dir)); err != nil {
			return errors.Wrap(err, "sync parent directory")
		}
	}

	// Create a sibling temporary file, which CreateTemp opens with mode 0600.
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return errors.Wrap(err, "create temporary file")
	}
	defer os.Remove(tmp.Name())

	// Write and flush the content before the rename publishes it.
	_, err = tmp.Write(data)
	if err == nil {
		err = tmp.Sync()
	}
	if closeErr := tmp.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return errors.Wrap(err, "write temporary file")
	}

	// Publish the content and make the rename survive a power loss.
	if err := os.Rename(tmp.Name(), path); err != nil {
		return errors.Wrap(err, "rename into place")
	}
	return errors.Wrap(syncDir(dir), "sync directory")
}
