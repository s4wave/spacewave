package os_build_showinfo

import (
	"strings"

	"github.com/pkg/errors"
)

var (
	// ErrEmptyGraph is returned when show-info input or a subgraph has no packages.
	ErrEmptyGraph = errors.New("showinfo: empty package graph")
	// ErrUnresolvedDependency is returned when a package depends on a missing package.
	ErrUnresolvedDependency = errors.New("showinfo: unresolved dependency")
	// ErrDependencyCycle is returned when the package dependency graph contains a cycle.
	ErrDependencyCycle = errors.New("showinfo: dependency cycle")
	// ErrUnknownPackage is returned when a requested package does not exist in the graph.
	ErrUnknownPackage = errors.New("showinfo: unknown package")
	// ErrInvalidPins is returned when required build pins are missing or empty.
	ErrInvalidPins = errors.New("showinfo: invalid build pins")
	// ErrExecutionMismatch is returned when actual execution diverges from the preview plan.
	ErrExecutionMismatch = errors.New("showinfo: execution mismatch")
)

// DependencyCycleError reports the exact package cycle path detected in a graph.
type DependencyCycleError struct {
	// Path lists the package names forming the cycle from the repeated node back to itself.
	Path []string
}

// Error returns a human-readable description of the dependency cycle.
func (e *DependencyCycleError) Error() string {
	return "showinfo: dependency cycle: " + strings.Join(e.Path, " -> ")
}

// Unwrap returns ErrDependencyCycle so callers can match with errors.Is.
func (e *DependencyCycleError) Unwrap() error {
	return ErrDependencyCycle
}

// _ is a type assertion.
var _ error = (*DependencyCycleError)(nil)
