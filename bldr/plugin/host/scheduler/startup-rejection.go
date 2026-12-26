package plugin_host_scheduler

import (
	"github.com/pkg/errors"
	plugin_host "github.com/s4wave/spacewave/bldr/plugin/host"
)

// startupMemoryLimitError reports a worker that reached its host's memory limit
// before it finished startup. Another start of the same manifest on this host
// needs the same memory.
type startupMemoryLimitError struct {
	// cause is the execution error that carries the MemoryLimitError.
	cause error
}

// Error states that the manifest is not started again.
func (e *startupMemoryLimitError) Error() string {
	return "plugin cannot start on this host; stopped until the manifest changes: " + e.cause.Error()
}

// Unwrap returns the execution error.
func (e *startupMemoryLimitError) Unwrap() error {
	return e.cause
}

// startupFailure classifies the error of an execution that ended before it
// completed initial capability registration.
func startupFailure(err error) error {
	var limitErr *plugin_host.MemoryLimitError
	if errors.As(err, &limitErr) {
		return &startupMemoryLimitError{cause: err}
	}
	return err
}

// startupRejectsManifest reports whether a startup error proves that the
// manifest cannot start on this host: a protocol mismatch, or the memory limit
// reached during startup. A bare MemoryLimitError does not, since the plugin
// may have run before it.
func startupRejectsManifest(err error) bool {
	var protocolErr *plugin_host.StartupProtocolError
	var memoryErr *startupMemoryLimitError
	return errors.As(err, &protocolErr) || errors.As(err, &memoryErr)
}
