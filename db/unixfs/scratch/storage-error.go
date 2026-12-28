package unixfs_scratch

import "errors"

// StorageError wraps a local backing-storage failure of the scratch filesystem
// (such as ENOSPC or a temp-directory I/O error). Because it depends on this
// device's local disk rather than the operation itself, replay treats it as a
// transient gap and retries instead of recording a deterministic refusal.
type StorageError struct {
	// Err holds the underlying storage failure.
	Err error
}

// Error returns the wrapped error message.
func (e *StorageError) Error() string {
	return e.Err.Error()
}

// Unwrap returns the underlying local storage error.
func (e *StorageError) Unwrap() error {
	return e.Err
}

// wrapStorageError wraps err in a *StorageError unless err is nil or already wrapped.
func wrapStorageError(err error) error {
	if err == nil || IsStorageError(err) {
		return err
	}
	return &StorageError{Err: err}
}

// IsStorageError reports whether err is or wraps a *StorageError.
func IsStorageError(err error) bool {
	var se *StorageError
	return errors.As(err, &se)
}
