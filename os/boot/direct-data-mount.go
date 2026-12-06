package boot

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// DataMountMode selects how /data or an application runtime mount is backed.
type DataMountMode uint8

const (
	// DataMountVolume backs runtime storage with a Space/UnixFS Volume
	// (data.s4wave) for versioned and peer-replicated state.
	DataMountVolume DataMountMode = 0
	// DataMountDirect backs runtime storage with a direct local filesystem
	// (ext4/xfs) directory for latency-sensitive local state while preserving
	// crash durability via synced atomic writes.
	DataMountDirect DataMountMode = 1
)

// DirectDataMount manages a crash-durable direct local filesystem directory
// (ext4/xfs) used as an alternative to a Space/UnixFS Volume for /data.
type DirectDataMount struct {
	// dir is the root directory on the local filesystem.
	dir string
}

// OpenDirectDataMount ensures dir exists on the local filesystem and returns a
// DirectDataMount rooted at dir.
func OpenDirectDataMount(dir string) (*DirectDataMount, error) {
	// Create the root directory if absent and sync its parent.
	if dir == "" {
		return nil, errors.New("direct-data: directory path is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // operator-configured /data directory
		return nil, err
	}
	if err := syncDir(dir); err != nil {
		return nil, err
	}
	return &DirectDataMount{dir: dir}, nil
}

// Dir returns the local root directory path.
func (m *DirectDataMount) Dir() string {
	return m.dir
}

// WriteFileDurable writes data to relPath using a synced temporary file,
// atomic rename, and parent-directory Sync so acknowledged writes survive a
// power cut.
func (m *DirectDataMount) WriteFileDurable(relPath string, data []byte) error {
	// Reject absolute or escaping paths.
	target, err := m.resolve(relPath)
	if err != nil {
		return err
	}
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0o700); err != nil { //nolint:gosec // subdir under /data
		return err
	}

	// Write and sync a temporary file in parent, then atomically rename and sync parent.
	tmp, err := os.CreateTemp(parent, ".durable-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	return syncDir(parent)
}

// ReadFile reads the contents of relPath from the direct data directory.
func (m *DirectDataMount) ReadFile(relPath string) ([]byte, error) {
	target, err := m.resolve(relPath)
	if err != nil {
		return nil, err
	}
	return os.ReadFile(target) //nolint:gosec // target validated inside m.dir
}

// resolve validates relPath stays inside m.dir.
func (m *DirectDataMount) resolve(relPath string) (string, error) {
	// Clean and reject any path that escapes m.dir.
	clean := filepath.Clean(relPath)
	if clean == "." || clean == "" || filepath.IsAbs(clean) || strings.HasPrefix(clean, "..") {
		return "", errors.New("direct-data: relative path escapes mount root")
	}
	return filepath.Join(m.dir, clean), nil
}
