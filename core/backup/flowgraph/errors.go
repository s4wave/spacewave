// Package backup_flowgraph wires automatic Mac backup passes onto a standing
// Spacewave Flowgraph run driven by the Flowgraph timer EventSourceService.
package backup_flowgraph

import "github.com/pkg/errors"

var (
	// ErrEngineRequired is returned when a World engine dependency is nil.
	ErrEngineRequired = errors.New("backup flowgraph: world engine is required")
	// ErrRunnerRequired is returned when a BackupRunner or backup callback is nil.
	ErrRunnerRequired = errors.New("backup flowgraph: backup runner is required")
	// ErrClusterKeyRequired is returned when EnsureStandingBackupRun omits the cluster key.
	ErrClusterKeyRequired = errors.New("backup flowgraph: cluster key is required")
	// ErrWorldStateRequired is returned when a WorldState handle is nil.
	ErrWorldStateRequired = errors.New("backup flowgraph: world state is required")
	// ErrInvalidStatus is returned when a stored ScheduleStatus payload cannot be parsed.
	ErrInvalidStatus = errors.New("backup flowgraph: invalid schedule status")
)
