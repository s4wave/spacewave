//go:build !js || !wasm

package opfs

// FileHandle is a stub for non-WASM platforms.
type FileHandle struct {
	name string
}

// CreateSyncAccessHandle is a stub.
func (fh *FileHandle) CreateSyncAccessHandle() (*SyncAccessHandle, error) {
	return nil, errNotAvailable
}

// ReadFile is a stub. Returns an error on non-WASM platforms.
func (fh *FileHandle) ReadFile() ([]byte, error) {
	return nil, errNotAvailable
}
