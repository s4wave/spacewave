package s4wave_sql_world

import "errors"

// ErrCommitPersisted reports that SQL committed before the world root update failed.
var ErrCommitPersisted = errors.New("sql/db: commit persisted before world root update failed")

// ErrClosed reports a transaction opened on a database its owner closed.
var ErrClosed = errors.New("sql/db: database is closed")

// ErrLoadConflict reports that another transaction advanced the database while a
// transaction loaded a table in bulk. The caller repeats the load.
var ErrLoadConflict = errors.New("sql/db: database changed during a bulk load")

// CommitPersistedError wraps an error after the inner SQL root already committed.
type CommitPersistedError struct {
	// Err is the World publication failure after the inner root committed.
	Err error
}

// Error returns the commit persistence error message.
func (e *CommitPersistedError) Error() string {
	if e == nil || e.Err == nil {
		return ErrCommitPersisted.Error()
	}
	return ErrCommitPersisted.Error() + ": " + e.Err.Error()
}

// Unwrap returns the wrapped root update error.
func (e *CommitPersistedError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

// Is matches ErrCommitPersisted.
func (e *CommitPersistedError) Is(target error) bool {
	return target == ErrCommitPersisted
}
