//go:build !js || !wasm

package opfs

import "io/fs"

// SyncAccessHandle is a stub for non-WASM platforms.
type SyncAccessHandle struct {
	name   string
	cursor int64
}

// Read is a stub.
func (h *SyncAccessHandle) Read(buf []byte) (int, error) {
	return 0, errNotAvailable
}

// ReadAt is a stub.
func (h *SyncAccessHandle) ReadAt(buf []byte, off int64) (int, error) {
	return 0, errNotAvailable
}

// Write is a stub.
func (h *SyncAccessHandle) Write(buf []byte) (int, error) {
	return 0, errNotAvailable
}

// WriteAt is a stub.
func (h *SyncAccessHandle) WriteAt(buf []byte, off int64) (int, error) {
	return 0, errNotAvailable
}

// Seek is a stub.
func (h *SyncAccessHandle) Seek(offset int64, whence int) (int64, error) {
	return 0, errNotAvailable
}

// Stat is a stub.
func (h *SyncAccessHandle) Stat() (fs.FileInfo, error) {
	return nil, errNotAvailable
}

// Truncate is a stub.
func (h *SyncAccessHandle) Truncate(size int64) error {
	return errNotAvailable
}

// Flush is a stub.
func (h *SyncAccessHandle) Flush() error {
	return errNotAvailable
}

// Close is a stub.
func (h *SyncAccessHandle) Close() error {
	return errNotAvailable
}
