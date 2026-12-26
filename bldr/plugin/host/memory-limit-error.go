package plugin_host

import "strconv"

// MemoryLimitError reports a plugin execution that its host ended because the
// plugin reached the host's memory limit. The plugin may have been starting or
// running.
type MemoryLimitError struct {
	// limitBytes is the memory limit the host enforces for each plugin.
	limitBytes uint64
	// cause is the runtime's own error.
	cause error
}

// NewMemoryLimitError reports an execution that reached limitBytes with cause.
func NewMemoryLimitError(limitBytes uint64, cause error) *MemoryLimitError {
	return &MemoryLimitError{limitBytes: limitBytes, cause: cause}
}

// Error states the limit and the runtime's error.
func (e *MemoryLimitError) Error() string {
	return "plugin reached its memory limit of " + strconv.FormatUint(e.limitBytes>>20, 10) + " MiB: " + e.cause.Error()
}

// Unwrap returns the runtime's error.
func (e *MemoryLimitError) Unwrap() error {
	return e.cause
}
