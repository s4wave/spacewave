//go:build !js

package callpath

// Result is the outcome of a search.
type Result struct {
	// Modules are the module paths of the loaded packages.
	Modules []string
	// Roots is the number of functions From matched.
	Roots int
	// Paths are the shortest path from each root to each target it reaches,
	// sorted.
	Paths []Path
}
