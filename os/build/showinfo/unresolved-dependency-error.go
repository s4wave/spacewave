package os_build_showinfo

// UnresolvedDependencyError reports a package edge pointing to a missing package.
type UnresolvedDependencyError struct {
	// Package is the name of the package declaring the broken edge.
	Package string
	// Dependency is the missing dependency name referenced by Package.
	Dependency string
}

// Error returns a human-readable description of the missing dependency edge.
func (e *UnresolvedDependencyError) Error() string {
	return "showinfo: package " + e.Package + " depends on unresolved package " + e.Dependency
}

// Unwrap returns ErrUnresolvedDependency so callers can match with errors.Is.
func (e *UnresolvedDependencyError) Unwrap() error {
	return ErrUnresolvedDependency
}

// _ is a type assertion.
var _ error = (*UnresolvedDependencyError)(nil)
