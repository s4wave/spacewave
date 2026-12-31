package duetmail

import (
	stderrors "errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/pkg/errors"
)

// WriteFileAtomic replaces the file at path with data, readable only by its
// owner. A crash leaves the old or the new content.
func WriteFileAtomic(path string, data []byte) error {
	// Create a sibling temporary file, which CreateTemp opens with mode 0600.
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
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
		return err
	}

	// Publish the content and make the rename survive a power loss.
	if err := os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return syncDir(dir)
}

// ReadPrivateFile reads a file that only its owner may open.
func ReadPrivateFile(path string) ([]byte, error) {
	// Refuse a file that the machine's other users can read or change.
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return nil, errors.Errorf("%s has mode %04o and must have mode 0600", path, perm)
	}
	return os.ReadFile(path)
}

// ReadSecretFile reads the one-line secret in a private file.
func ReadSecretFile(path string) (string, error) {
	// Trim the newline an editor adds and refuse anything but one line.
	data, err := ReadPrivateFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" || strings.ContainsAny(secret, "\r\n") {
		return "", errors.Errorf("%s must hold one line", path)
	}
	return secret, nil
}

// syncDir makes the entries of dir survive a power loss. It accepts a
// filesystem that cannot flush a directory, as many network ones cannot.
func syncDir(dir string) error {
	// Flush the directory itself, since a rename changes only its entries.
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	err = f.Sync()
	if errors.Is(err, stderrors.ErrUnsupported) || errors.Is(err, syscall.EINVAL) {
		err = nil
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	return err
}
